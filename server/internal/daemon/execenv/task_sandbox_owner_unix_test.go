//go:build darwin || linux

package execenv

import (
	"os"
	"syscall"
	"testing"
)

func TestTaskSandboxOwnerCheckRejectsOwnershipDrift(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid = uint32(os.Geteuid()) + 1
	drifted := taskSandboxFileInfoWithSystem{FileInfo: info, system: &stat}
	if err := requireCurrentProcessOwner(drifted); err == nil {
		t.Fatal("ownership drift was accepted")
	}
}

type taskSandboxFileInfoWithSystem struct {
	os.FileInfo
	system any
}

func (i taskSandboxFileInfoWithSystem) Sys() any { return i.system }
