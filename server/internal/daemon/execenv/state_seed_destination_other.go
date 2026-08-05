//go:build !darwin && !linux

package execenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SRT is unsupported on these platforms. This fallback keeps the internal
// primitive buildable for regular-file manifests; Unix uses descriptor-relative
// destination traversal and publication.
type stateSeedDestination struct {
	root string
}

func openStateSeedDestination(root string, _ os.FileInfo) (*stateSeedDestination, error) {
	return &stateSeedDestination{root: root}, nil
}

func (destination *stateSeedDestination) Close() error { return nil }

func (destination *stateSeedDestination) seed(sourceRoot string, entry stateSeedEntry, selected stateSeedSource, sourceBudget, destinationBudget *stateSeedBudget) error {
	if entry.kind == stateSeedDirectory {
		return errors.New("secure state directory seeding is unsupported on this platform")
	}
	destinationPath := filepath.Join(destination.root, entry.destinationRelative)
	if err := ensureStateSeedDestinationParents(destination.root, entry.destinationRelative); err != nil {
		return err
	}
	if err := selected.rejectMappedDestinationAlias(destinationPath); err != nil {
		return err
	}
	if destinationInfo, statErr := os.Lstat(destinationPath); statErr == nil {
		if err := validateStateSeedDestinationNode(destinationPath, destinationInfo, 0, destinationBudget); err != nil {
			return err
		}
		if entry.kind == stateSeedFile && !destinationInfo.Mode().IsRegular() {
			return fmt.Errorf("state seed destination %q is not a regular file", destinationPath)
		}
		if entry.kind == stateSeedDirectory && !destinationInfo.IsDir() {
			return fmt.Errorf("state seed destination %q is not a directory", destinationPath)
		}
		if entry.behavior == stateSeedWritableIfMissing {
			return makeStateSeedTreeWritable(destinationPath)
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("stat destination: %w", statErr)
	}

	stageRoot, err := os.MkdirTemp(destination.root, ".multica-state-seed-")
	if err != nil {
		return fmt.Errorf("create state seed staging directory: %w", err)
	}
	defer os.RemoveAll(stageRoot)
	staged := filepath.Join(stageRoot, "entry")
	if err := copyStateSeedSource(sourceRoot, entry.sourceRelative, staged, entry.kind, selected, sourceBudget); err != nil {
		return err
	}
	if _, err := os.Lstat(destinationPath); err == nil {
		if err := makeStateSeedTreeWritable(destinationPath); err != nil {
			return err
		}
		if err := os.RemoveAll(destinationPath); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(staged, destinationPath); err != nil {
		return err
	}
	if entry.behavior == stateSeedReadOnlyReplace {
		return setStateSeedTreeReadOnly(destinationPath)
	}
	return nil
}
