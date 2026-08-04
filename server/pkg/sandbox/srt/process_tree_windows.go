//go:build windows

package srt

import (
	"errors"
	"os/exec"
	"syscall"
)

type processIdentity struct {
	PID     int
	Started string
}

func configureBridgeProcess(_ *exec.Cmd) {}

func signalBridgeTree(_ int, _ syscall.Signal) error {
	return errors.New("anthropic-srt is unsupported on Windows")
}

func snapshotBridgeTree(_ int) ([]processIdentity, error) {
	return nil, errors.New("anthropic-srt is unsupported on Windows")
}

func signalProcessSnapshot(_ []processIdentity, _ syscall.Signal) error {
	return errors.New("anthropic-srt is unsupported on Windows")
}
