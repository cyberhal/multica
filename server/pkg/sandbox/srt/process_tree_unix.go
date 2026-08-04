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
	"time"
)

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
	pids, err := descendantPIDs(rootPID)
	if err != nil {
		signalErrors = append(signalErrors, err)
	} else {
		for _, pid := range pids {
			if err := syscall.Kill(pid, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
				signalErrors = append(signalErrors, fmt.Errorf("signal pid %d: %w", pid, err))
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

func cleanupBridgeProcessGroup(rootPID int, timeout time.Duration) error {
	if err := syscall.Kill(-rootPID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill anthropic-srt bridge process group %d: %w", rootPID, err)
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Kill(-rootPID, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("verify anthropic-srt bridge process group %d: %w", rootPID, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out cleaning anthropic-srt bridge process group %d", rootPID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func descendantPIDs(rootPID int) ([]int, error) {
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
	return pids, nil
}
