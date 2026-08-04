//go:build !windows

package srt

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func lockControlDirectory(path string) (func() error, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := dir.Stat()
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		_ = dir.Close()
		return nil, errors.New("control directory ownership is unavailable")
	}
	if stat.Uid != uint32(os.Geteuid()) {
		_ = dir.Close()
		return nil, fmt.Errorf("control directory uid %d is not daemon uid %d", stat.Uid, os.Geteuid())
	}
	originalMode := info.Mode().Perm()
	if err := dir.Chmod(0o500); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return func() error {
		chmodErr := dir.Chmod(originalMode)
		closeErr := dir.Close()
		return errors.Join(chmodErr, closeErr)
	}, nil
}
