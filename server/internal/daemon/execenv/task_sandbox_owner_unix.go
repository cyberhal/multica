//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package execenv

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func requireCurrentProcessOwner(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot determine directory owner")
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("directory owner uid %d does not match daemon uid %d", stat.Uid, os.Geteuid())
	}
	return nil
}
