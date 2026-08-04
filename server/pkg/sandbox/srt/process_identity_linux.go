//go:build linux

package srt

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func currentProcessIdentity(pid int) (processIdentity, bool, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return processIdentity{}, false, nil
	}
	if err != nil {
		return processIdentity{}, false, err
	}
	// comm is parenthesized and may contain spaces or closing parentheses. The
	// final ')' is followed by fields 3..; starttime is field 22 (index 19).
	endCommand := strings.LastIndexByte(string(data), ')')
	if endCommand < 0 {
		return processIdentity{}, false, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	fields := strings.Fields(string(data[endCommand+1:]))
	if len(fields) <= 19 {
		return processIdentity{}, false, fmt.Errorf("short /proc/%d/stat", pid)
	}
	return processIdentity{PID: pid, Started: fields[19]}, true, nil
}

func signalVerifiedProcessIdentity(process processIdentity, signal syscall.Signal) error {
	pidfd, err := unix.PidfdOpen(process.PID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open pidfd for snapshotted pid %d: %w", process.PID, err)
	}
	defer unix.Close(pidfd)
	matches, err := verifyProcessIdentity(process)
	if err != nil || !matches {
		return err
	}
	if err := unix.PidfdSendSignal(pidfd, unix.Signal(signal), nil, 0); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal snapshotted pid %d: %w", process.PID, err)
	}
	return nil
}
