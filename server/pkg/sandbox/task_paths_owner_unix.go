//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package sandbox

import (
	"fmt"
	"os"
	"syscall"
)

func requireCurrentUserOwner(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine directory owner")
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("directory owner uid %d does not match daemon uid %d", stat.Uid, os.Geteuid())
	}
	return nil
}
