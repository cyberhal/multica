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
type stateSeedSource struct {
	root  os.FileInfo
	info  os.FileInfo
	bound bool
}

func (source stateSeedSource) present() bool { return source.bound }

func (source stateSeedSource) rejectMappedDestinationAlias(path string) error {
	destination, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if source.bound && os.SameFile(source.info, destination) {
		return errors.New("state seed source aliases its mapped destination")
	}
	return nil
}

func validateStateSeedRootRelation(sourceRoot string, _ os.FileInfo, destinationRoot string, _ os.FileInfo) error {
	contains, err := existingDirectoryContains(destinationRoot, sourceRoot)
	if err != nil {
		return fmt.Errorf("compare state seed roots: %w", err)
	}
	if contains {
		return errors.New("state seed destination root contains source root")
	}
	return nil
}

func bindStateSeedSource(sourceRoot string, expectedRoot os.FileInfo, destinationRoot string, _ os.FileInfo, entry stateSeedEntry, budget *stateSeedBudget) (stateSeedSource, error) {
	if entry.kind == stateSeedDirectory {
		return stateSeedSource{}, errors.New("secure state directory seeding is unsupported on this platform")
	}
	if err := validateStateSeedAncestors(sourceRoot, entry.sourceRelative, false); err != nil {
		return stateSeedSource{}, err
	}
	rootInfo, err := os.Stat(sourceRoot)
	if err != nil || !os.SameFile(expectedRoot, rootInfo) {
		return stateSeedSource{}, errors.New("state seed source root changed before preflight")
	}
	sourcePath := filepath.Join(sourceRoot, entry.sourceRelative)
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return stateSeedSource{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return stateSeedSource{}, errors.New("state seed source must be a real regular file")
	}
	if err := requireCurrentProcessOwner(info); err != nil {
		return stateSeedSource{}, fmt.Errorf("state seed source: %w", err)
	}
	budget.files++
	budget.bytes += info.Size()
	if info.Size() > maxStateSeedFileBytes {
		return stateSeedSource{}, fmt.Errorf("state seed source exceeds file byte limit %d", maxStateSeedFileBytes)
	}
	if budget.files > maxStateSeedFiles || budget.bytes > maxStateSeedTotalBytes {
		return stateSeedSource{}, errors.New("state seed source exceeds copy bounds")
	}
	destinationContainsSourcePath, err := existingDirectoryContains(destinationRoot, sourcePath)
	if err != nil {
		return stateSeedSource{}, fmt.Errorf("compare destination to selected source: %w", err)
	}
	if destinationContainsSourcePath {
		return stateSeedSource{}, errors.New("state seed selected source overlaps destination root")
	}
	if destinationInfo, err := os.Lstat(filepath.Join(destinationRoot, entry.destinationRelative)); err == nil {
		if destinationInfo.Mode()&os.ModeSymlink != 0 {
			return stateSeedSource{}, errors.New("state seed mapped destination is a symlink")
		}
		if os.SameFile(info, destinationInfo) {
			return stateSeedSource{}, errors.New("state seed source aliases its mapped destination")
		}
	} else if !os.IsNotExist(err) {
		return stateSeedSource{}, err
	}
	return stateSeedSource{root: rootInfo, info: info, bound: true}, nil
}

func copyStateSeedSource(sourceRoot, relative, destination string, kind stateSeedKind, selected stateSeedSource, budget *stateSeedBudget) error {
	if kind == stateSeedDirectory {
		return errors.New("secure state directory seeding is unsupported on this platform")
	}
	path := filepath.Join(sourceRoot, relative)
	rootInfo, err := os.Stat(sourceRoot)
	if err != nil || !selected.bound || !os.SameFile(selected.root, rootInfo) {
		return errors.New("state seed source root changed after preflight")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return errors.New("state seed source must be a real regular file")
	}
	if !selected.bound || !os.SameFile(selected.info, before) {
		return errors.New("state seed source changed after preflight")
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
