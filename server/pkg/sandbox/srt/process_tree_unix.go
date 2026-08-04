//go:build !windows

package srt

import (
	"bufio"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

type processIdentity struct {
	PID     int
	Started string
}

func configureBridgeProcess(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func signalBridgeTree(rootPID int, signal syscall.Signal) error {
	if rootPID <= 0 {
		return nil
	}
	var signalErrors []error
	processes, err := descendantProcesses(rootPID)
	if err != nil {
		signalErrors = append(signalErrors, err)
	} else {
		for _, process := range processes {
			if err := signalProcessIdentity(process, signal); err != nil {
				signalErrors = append(signalErrors, err)
			}
		}
	}
	// Both the bridge and the inner target are process-group leaders. Always
	// signal the group as a fail-closed fallback for a failed/racy ps snapshot.
	if err := syscall.Kill(-rootPID, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		signalErrors = append(signalErrors, fmt.Errorf("signal process group %d: %w", rootPID, err))
	}
	return errors.Join(signalErrors...)
}

func snapshotBridgeTree(rootPID int) ([]processIdentity, error) {
	if rootPID <= 0 {
		return nil, nil
	}
	return descendantProcesses(rootPID)
}

func signalProcessSnapshot(processes []processIdentity, signal syscall.Signal) error {
	var signalErrors []error
	for _, process := range processes {
		if err := signalProcessIdentity(process, signal); err != nil {
			signalErrors = append(signalErrors, err)
		}
	}
	return errors.Join(signalErrors...)
}

func signalProcessIdentity(process processIdentity, signal syscall.Signal) error {
	return signalVerifiedProcessIdentity(process, signal)
}

func verifyProcessIdentity(process processIdentity) (bool, error) {
	current, exists, err := currentProcessIdentity(process.PID)
	if err != nil {
		return false, fmt.Errorf("verify snapshotted pid %d identity: %w", process.PID, err)
	}
	if !exists {
		return false, nil
	}
	if current.Started != process.Started {
		return false, fmt.Errorf("refuse to signal reused pid %d: process identity changed", process.PID)
	}
	return true, nil
}

func descendantProcesses(rootPID int) ([]processIdentity, error) {
	output, err := exec.Command("/bin/ps", "-axo", "pid=,ppid=").Output()
	if err != nil {
		return nil, fmt.Errorf("enumerate anthropic-srt process tree: %w", err)
	}
	children := make(map[int][]int)
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		ppid, ppidErr := strconv.Atoi(fields[1])
		if pidErr == nil && ppidErr == nil {
			children[ppid] = append(children[ppid], pid)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	depth := map[int]int{rootPID: 0}
	queue := []int{rootPID}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for _, child := range children[parent] {
			if _, seen := depth[child]; seen {
				continue
			}
			depth[child] = depth[parent] + 1
			queue = append(queue, child)
		}
	}
	pids := make([]int, 0, len(depth))
	for pid := range depth {
		pids = append(pids, pid)
	}
	sort.Slice(pids, func(i, j int) bool {
		if depth[pids[i]] == depth[pids[j]] {
			return pids[i] > pids[j]
		}
		return depth[pids[i]] > depth[pids[j]]
	})
	processes := make([]processIdentity, 0, len(pids))
	for _, pid := range pids {
		identity, exists, err := currentProcessIdentity(pid)
		if err != nil {
			return nil, fmt.Errorf("capture anthropic-srt pid %d identity: %w", pid, err)
		}
		if exists {
			processes = append(processes, identity)
		}
	}
	return processes, nil
}
