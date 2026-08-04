//go:build linux

package srt

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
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
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("enumerate anthropic-srt process boundary: %w", err)
	}
	needle := []byte(processBoundaryEnvironment + "=" + boundaryID)
	var processes []processIdentity
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		before, exists, err := currentProcessIdentity(pid)
		if err != nil {
			return nil, fmt.Errorf("capture anthropic-srt process %d boundary identity: %w", pid, err)
		}
		if !exists {
			continue
		}
		environment, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect anthropic-srt process %d boundary: %w", pid, err)
		}
		for _, variable := range bytes.Split(environment, []byte{0}) {
			if bytes.Equal(variable, needle) {
				after, exists, err := currentProcessIdentity(pid)
				if err != nil {
					return nil, fmt.Errorf("revalidate anthropic-srt process %d boundary identity: %w", pid, err)
				}
				if exists && after.Started == before.Started {
					processes = append(processes, before)
				}
				break
			}
		}
	}
	return processes, nil
}
