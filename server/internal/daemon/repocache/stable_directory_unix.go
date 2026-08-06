//go:build unix

package repocache

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openStableDirectory(path string) (*stableDirectory, error) {
	canonical, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(canonical, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open stable checkout directory: %w", err)
	}
	file := os.NewFile(uintptr(fd), canonical)
	return &stableDirectory{
		canonicalPath: canonical,
		file:          file,
	}, nil
}
