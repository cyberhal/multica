//go:build !darwin && !linux

package execenv

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// SRT is unsupported on these platforms. Keep the primitive buildable and
// fail closed on directory manifests where fd-relative no-follow traversal is
// unavailable; regular files still receive an opened-file identity check.
func copyStateSeedSource(sourceRoot, relative, destination string, kind stateSeedKind, budget *stateSeedBudget) error {
	if kind == stateSeedDirectory {
		return errors.New("secure state directory seeding is unsupported on this platform")
	}
	path := filepath.Join(sourceRoot, relative)
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return errors.New("state seed source must be a real regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return errors.New("state seed source changed while opening")
	}
	if opened.Size() > maxStateSeedFileBytes {
		return fmt.Errorf("state seed source exceeds file byte limit %d", maxStateSeedFileBytes)
	}
	budget.files++
	budget.bytes += opened.Size()
	if budget.files > maxStateSeedFiles || budget.bytes > maxStateSeedTotalBytes {
		return errors.New("state seed source exceeds copy bounds")
	}
	destinationFile, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(destinationFile, io.LimitReader(file, maxStateSeedFileBytes+1))
	closeErr := destinationFile.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written != opened.Size() {
		return errors.New("state seed source changed size during copy")
	}
	return nil
}
