package repocache

import (
	"fmt"
	"os"
)

type stableDirectory struct {
	canonicalPath string
	file          *os.File
}

func (d *stableDirectory) Close() error {
	if d == nil || d.file == nil {
		return nil
	}
	return d.file.Close()
}

func (d *stableDirectory) verify() error {
	openedInfo, err := d.file.Stat()
	if err != nil {
		return err
	}
	pathInfo, err := os.Lstat(d.canonicalPath)
	if err != nil {
		return err
	}
	if pathInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(openedInfo, pathInfo) {
		return fmt.Errorf("checkout directory changed during materialization")
	}
	return nil
}
