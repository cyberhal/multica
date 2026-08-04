//go:build windows

package srt

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func configureBridgeProcess(_ *exec.Cmd) {}

func signalBridgeTree(_ int, _ syscall.Signal) error {
	return errors.New("anthropic-srt is unsupported on Windows")
}

func cleanupBridgeProcessGroup(_ int, _ time.Duration) error {
	return errors.New("anthropic-srt is unsupported on Windows")
}
