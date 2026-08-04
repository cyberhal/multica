//go:build darwin

package srt

import (
	"bytes"
	"errors"
	"fmt"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func cleanupMarkedProcesses(boundaryID string, timeout time.Duration) error {
	if boundaryID == "" {
		return errors.New("anthropic-srt process boundary identity is empty")
	}
	deadline := time.Now().Add(timeout)
	for {
		processes, err := markedProcessIdentities(boundaryID)
		if err != nil {
			return err
		}
		if len(processes) == 0 {
			return nil
		}
		var signalErrors []error
		for _, process := range processes {
			if err := signalProcessIdentity(process, syscall.SIGKILL); err != nil {
				signalErrors = append(signalErrors, err)
			}
		}
		if err := errors.Join(signalErrors...); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out cleaning anthropic-srt processes for boundary %s", boundaryID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func markedProcessPIDs(boundaryID string) ([]int, error) {
	processes, err := markedProcessIdentities(boundaryID)
	if err != nil {
		return nil, err
	}
	pids := make([]int, len(processes))
	for index, process := range processes {
		pids[index] = process.PID
	}
	return pids, nil
}

func markedProcessIdentities(boundaryID string) ([]processIdentity, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("enumerate anthropic-srt process boundary: %w", err)
	}
	needle := []byte(processBoundaryEnvironment + "=" + boundaryID + "\x00")
	var identities []processIdentity
	for _, process := range processes {
		pid := int(process.Proc.P_pid)
		if pid <= 0 {
			continue
		}
		arguments, err := unix.SysctlRaw("kern.procargs2", pid)
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EINVAL) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect anthropic-srt process %d boundary: %w", pid, err)
		}
		if bytes.Contains(arguments, needle) {
			started := process.Proc.P_starttime
			identities = append(identities, processIdentity{
				PID:     pid,
				Started: fmt.Sprintf("%d:%d", started.Sec, started.Usec),
			})
		}
	}
	return identities, nil
}
