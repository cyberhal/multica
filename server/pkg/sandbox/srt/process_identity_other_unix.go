//go:build !darwin && !linux && !windows

package srt

import (
	"errors"
	"syscall"
)

func currentProcessIdentity(_ int) (processIdentity, bool, error) {
	return processIdentity{}, false, errors.New("anthropic-srt process identity is unsupported on this platform")
}

func signalVerifiedProcessIdentity(_ processIdentity, _ syscall.Signal) error {
	return errors.New("anthropic-srt process signaling is unsupported on this platform")
}
