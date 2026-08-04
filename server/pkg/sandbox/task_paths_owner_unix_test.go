//go:build darwin || linux

package sandbox

import (
	"os"
	"syscall"
	"testing"
)

func TestTaskPathOwnerCheckRejectsOwnershipDrift(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid = uint32(os.Geteuid()) + 1
	drifted := fileInfoWithSystem{FileInfo: info, system: &stat}
	if err := requireCurrentUserOwner(drifted); err == nil {
		t.Fatal("ownership drift was accepted")
	}
}

type fileInfoWithSystem struct {
	os.FileInfo
	system any
}

func (i fileInfoWithSystem) Sys() any { return i.system }
