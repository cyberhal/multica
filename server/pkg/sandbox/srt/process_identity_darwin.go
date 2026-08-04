//go:build darwin

package srt

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

func currentProcessIdentity(pid int) (processIdentity, bool, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil {
		return processIdentity{}, false, fmt.Errorf("inspect process start time: %w", err)
	}
	for _, process := range processes {
		if int(process.Proc.P_pid) != pid {
			continue
		}
		started := process.Proc.P_starttime
		return processIdentity{
			PID:     pid,
			Started: fmt.Sprintf("%d:%d", started.Sec, started.Usec),
		}, true, nil
	}
	return processIdentity{}, false, nil
}

func signalVerifiedProcessIdentity(process processIdentity, signal syscall.Signal) error {
	matches, err := verifyProcessIdentity(process)
	if err != nil || !matches {
		return err
	}
	if err := syscall.Kill(process.PID, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal snapshotted pid %d: %w", process.PID, err)
	}
	return nil
}
