//go:build !darwin && !linux

package srt

import "time"

func cleanupMarkedProcesses(_ string, _ time.Duration) error {
	return nil
}
