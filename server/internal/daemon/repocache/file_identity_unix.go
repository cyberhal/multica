//go:build unix

package repocache

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func filesystemIdentity(path string) (string, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), nil
}
