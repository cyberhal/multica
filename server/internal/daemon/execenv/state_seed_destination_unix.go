//go:build darwin || linux

package execenv

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type stateSeedDestination struct {
	rootFD int
}

func openStateSeedDestination(root string, expected os.FileInfo) (*stateSeedDestination, error) {
	fd, err := openStateSeedAbsoluteDirectory(root, "destination root")
	if err != nil {
		return nil, err
	}
	duplicate, err := unix.Dup(fd)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("duplicate state seed destination root for identity check: %w", err)
	}
	file := os.NewFile(uintptr(duplicate), "state-seed-destination-root")
	opened, statErr := file.Stat()
	closeErr := file.Close()
	if statErr != nil || closeErr != nil || !os.SameFile(expected, opened) {
		_ = unix.Close(fd)
		if statErr != nil {
			return nil, fmt.Errorf("inspect pinned state seed destination root: %w", statErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close state seed destination identity descriptor: %w", closeErr)
		}
		return nil, errors.New("state seed destination root changed while opening")
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("secure state seed destination root: %w", err)
	}
	return &stateSeedDestination{rootFD: fd}, nil
}

func (destination *stateSeedDestination) Close() error {
	if destination == nil || destination.rootFD < 0 {
		return nil
	}
	err := unix.Close(destination.rootFD)
	destination.rootFD = -1
	return err
}

func (destination *stateSeedDestination) seed(sourceRoot string, entry stateSeedEntry, sourceBudget, destinationBudget *stateSeedBudget) error {
	parentFD, leaf, err := destination.resolveParent(entry.destinationRelative)
	if err != nil {
		return err
	}
	defer unix.Close(parentFD)

	existing, err := inspectStateSeedDestinationAt(parentFD, leaf, entry.kind, 0, destinationBudget, entry.behavior == stateSeedWritableIfMissing)
	if err != nil {
		return err
	}
	if existing != nil && entry.behavior == stateSeedWritableIfMissing {
		return nil
	}

	stageName, stageFD, stageRootStat, err := createStateSeedStage(destination.rootFD)
	if err != nil {
		return err
	}
	defer unix.Close(stageFD)
	defer func() { _ = removeStateSeedNodeAt(destination.rootFD, stageName, &stageRootStat) }()
	const stageEntry = "entry"
	if err := copyStateSeedSourceAt(sourceRoot, entry.sourceRelative, stageFD, stageEntry, entry.kind, sourceBudget); err != nil {
		return err
	}
	stageStat, exists, err := stateSeedStatAt(stageFD, stageEntry)
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("state seed staging node disappeared after copy")
	}
	if entry.behavior == stateSeedReadOnlyReplace {
		if err := chmodStateSeedNodeAt(stageFD, stageEntry, true, 0); err != nil {
			return err
		}
		// Darwin refuses to rename a directory whose own mode is 0500. Keep
		// the pinned staging root searchable/writable through publication;
		// descendants are already read-only, and the identical root inode is
		// tightened immediately after the no-replace rename below.
		if stageStat.Mode&unix.S_IFMT == unix.S_IFDIR {
			if err := chmodStateSeedRootAt(stageFD, stageEntry, stageStat, 0o700); err != nil {
				return err
			}
		}
	}
	if existing != nil {
		if err := removeStateSeedNodeAt(parentFD, leaf, existing); err != nil {
			return fmt.Errorf("replace state seed destination: %w", err)
		}
	}
	if err := renameStateSeedNoReplace(stageFD, stageEntry, parentFD, leaf); err != nil {
		if errors.Is(err, unix.EEXIST) && entry.behavior == stateSeedWritableIfMissing {
			_, inspectErr := inspectStateSeedDestinationAt(parentFD, leaf, entry.kind, 0, destinationBudget, true)
			return inspectErr
		}
		return fmt.Errorf("publish state seed destination: %w", err)
	}
	if entry.behavior == stateSeedReadOnlyReplace && stageStat.Mode&unix.S_IFMT == unix.S_IFDIR {
		if err := chmodStateSeedRootAt(parentFD, leaf, stageStat, 0o500); err != nil {
			_ = removeStateSeedNodeAt(parentFD, leaf, &stageStat)
			return fmt.Errorf("secure published state seed destination: %w", err)
		}
	}
	return nil
}

func (destination *stateSeedDestination) resolveParent(relative string) (int, string, error) {
	components := strings.Split(filepath.Clean(relative), string(filepath.Separator))
	currentFD, err := unix.Dup(destination.rootFD)
	if err != nil {
		return -1, "", fmt.Errorf("duplicate state seed destination root: %w", err)
	}
	for _, component := range components[:len(components)-1] {
		for {
			childFD, _, openErr := openStateSeedChild(currentFD, component, true, true, "destination parent")
			if openErr == nil {
				if err := unix.Fchmod(childFD, 0o700); err != nil {
					_ = unix.Close(childFD)
					_ = unix.Close(currentFD)
					return -1, "", fmt.Errorf("secure state seed destination parent %q: %w", component, err)
				}
				_ = unix.Close(currentFD)
				currentFD = childFD
				break
			}
			if !errors.Is(openErr, unix.ENOENT) {
				_ = unix.Close(currentFD)
				return -1, "", openErr
			}
			if err := unix.Mkdirat(currentFD, component, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(currentFD)
				return -1, "", fmt.Errorf("create state seed destination parent %q: %w", component, err)
			}
		}
	}
	return currentFD, components[len(components)-1], nil
}

// inspectStateSeedDestinationAt validates and optionally tightens one existing
// destination tree. It returns the root identity so replacement can refuse to
// remove a node swapped in after validation.
func inspectStateSeedDestinationAt(parentFD int, name string, kind stateSeedKind, depth int, budget *stateSeedBudget, writable bool) (*unix.Stat_t, error) {
	stat, exists, err := stateSeedStatAt(parentFD, name)
	if err != nil || !exists {
		return nil, err
	}
	if err := inspectStateSeedNodeAt(parentFD, name, kind, depth, budget, writable); err != nil {
		return nil, err
	}
	return &stat, nil
}

func inspectStateSeedNodeAt(parentFD int, name string, kind stateSeedKind, depth int, budget *stateSeedBudget, writable bool) error {
	if depth > maxStateSeedDepth {
		return fmt.Errorf("state seed destination depth exceeds %d", maxStateSeedDepth)
	}
	stat, exists, err := stateSeedStatAt(parentFD, name)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("state seed destination child %q disappeared during inspection", name)
	}
	modeType := stat.Mode & unix.S_IFMT
	if modeType == unix.S_IFLNK {
		return fmt.Errorf("state seed destination %q is a symlink", name)
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("state seed destination %q owner uid %d does not match daemon uid %d", name, stat.Uid, os.Geteuid())
	}
	if kind == stateSeedFile && modeType != unix.S_IFREG {
		return fmt.Errorf("state seed destination %q is not a regular file", name)
	}
	if kind == stateSeedDirectory && modeType != unix.S_IFDIR {
		return fmt.Errorf("state seed destination %q is not a directory", name)
	}
	if modeType != unix.S_IFREG && modeType != unix.S_IFDIR {
		return fmt.Errorf("state seed destination %q is neither a file nor directory", name)
	}
	budget.files++
	if budget.files > maxStateSeedFiles {
		return fmt.Errorf("state seed destination file count exceeds %d", maxStateSeedFiles)
	}
	if modeType == unix.S_IFREG {
		if stat.Size > maxStateSeedFileBytes {
			return fmt.Errorf("state seed destination exceeds file byte limit %d", maxStateSeedFileBytes)
		}
		budget.bytes += stat.Size
		if budget.bytes > maxStateSeedTotalBytes {
			return fmt.Errorf("state seed destinations exceed total byte limit %d", maxStateSeedTotalBytes)
		}
		fd, _, err := openStateSeedChild(parentFD, name, false, true, "destination")
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		if writable {
			if stat.Nlink != 1 {
				return fmt.Errorf("state seed destination file %q has %d hard links", name, stat.Nlink)
			}
			if err := unix.Fchmod(fd, 0o600); err != nil {
				return fmt.Errorf("make state seed destination file writable: %w", err)
			}
		}
		return nil
	}

	fd, _, err := openStateSeedChild(parentFD, name, true, true, "destination")
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), "state-seed-destination")
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("wrap state seed destination descriptor")
	}
	defer file.Close()
	if writable {
		if err := unix.Fchmod(fd, 0o700); err != nil {
			return fmt.Errorf("make state seed destination directory writable: %w", err)
		}
	}
	entries, err := file.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("read state seed destination: %w", err)
	}
	for _, entry := range entries {
		if err := inspectStateSeedNodeAt(fd, entry.Name(), 0, depth+1, budget, writable); err != nil {
			return err
		}
	}
	return nil
}

func chmodStateSeedNodeAt(parentFD int, name string, readOnly bool, depth int) error {
	if depth > maxStateSeedDepth {
		return fmt.Errorf("state seed staging depth exceeds %d", maxStateSeedDepth)
	}
	stat, exists, err := stateSeedStatAt(parentFD, name)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("state seed staging node %q disappeared", name)
	}
	modeType := stat.Mode & unix.S_IFMT
	if modeType == unix.S_IFLNK {
		return fmt.Errorf("state seed staging node %q is a symlink", name)
	}
	if modeType == unix.S_IFREG {
		fd, _, err := openStateSeedChild(parentFD, name, false, true, "staging destination")
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		mode := uint32(0o600)
		if readOnly {
			mode = 0o400
		}
		return unix.Fchmod(fd, mode)
	}
	if modeType != unix.S_IFDIR {
		return fmt.Errorf("state seed staging node %q is neither a file nor directory", name)
	}
	fd, _, err := openStateSeedChild(parentFD, name, true, true, "staging destination")
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), "state-seed-staging")
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("wrap state seed staging descriptor")
	}
	defer file.Close()
	entries, err := file.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := chmodStateSeedNodeAt(fd, entry.Name(), readOnly, depth+1); err != nil {
			return err
		}
	}
	mode := uint32(0o700)
	if readOnly {
		mode = 0o500
	}
	return unix.Fchmod(fd, mode)
}

func chmodStateSeedRootAt(parentFD int, name string, expected unix.Stat_t, mode uint32) error {
	current, exists, err := stateSeedStatAt(parentFD, name)
	if err != nil {
		return err
	}
	if !exists || !sameStateSeedNode(expected, current) {
		return fmt.Errorf("state seed staging node %q changed before chmod", name)
	}
	fd, opened, err := openStateSeedChild(parentFD, name, current.Mode&unix.S_IFMT == unix.S_IFDIR, true, "staging destination")
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if !sameStateSeedNode(expected, opened) {
		return fmt.Errorf("state seed staging node %q changed while opening for chmod", name)
	}
	return unix.Fchmod(fd, mode)
}

func removeStateSeedNodeAt(parentFD int, name string, expected *unix.Stat_t) error {
	stat, exists, err := stateSeedStatAt(parentFD, name)
	if err != nil || !exists {
		return err
	}
	if expected != nil && !sameStateSeedNode(*expected, stat) {
		return fmt.Errorf("state seed destination %q changed before removal", name)
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("state seed destination %q owner uid %d does not match daemon uid %d", name, stat.Uid, os.Geteuid())
	}
	modeType := stat.Mode & unix.S_IFMT
	if modeType == unix.S_IFLNK {
		return fmt.Errorf("state seed destination %q changed to a symlink before removal", name)
	}
	if modeType == unix.S_IFREG {
		fd, opened, err := openStateSeedChild(parentFD, name, false, true, "destination removal")
		if err != nil {
			return err
		}
		_ = unix.Close(fd)
		return unlinkStateSeedNodeAt(parentFD, name, opened, 0)
	}
	if modeType != unix.S_IFDIR {
		return fmt.Errorf("state seed destination %q is neither a file nor directory", name)
	}
	fd, opened, err := openStateSeedChild(parentFD, name, true, true, "destination removal")
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), "state-seed-removal")
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("wrap state seed removal descriptor")
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
		_ = file.Close()
		return err
	}
	entries, err := file.ReadDir(-1)
	if err != nil {
		_ = file.Close()
		return err
	}
	for _, entry := range entries {
		if err := removeStateSeedNodeAt(fd, entry.Name(), nil); err != nil {
			_ = file.Close()
			return err
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	return unlinkStateSeedNodeAt(parentFD, name, opened, unix.AT_REMOVEDIR)
}

func unlinkStateSeedNodeAt(parentFD int, name string, expected unix.Stat_t, flags int) error {
	current, exists, err := stateSeedStatAt(parentFD, name)
	if err != nil {
		return err
	}
	if !exists || !sameStateSeedNode(expected, current) {
		return fmt.Errorf("state seed destination %q changed before unlink", name)
	}
	if err := unix.Unlinkat(parentFD, name, flags); err != nil {
		return fmt.Errorf("unlink state seed destination %q: %w", name, err)
	}
	return nil
}

func stateSeedStatAt(parentFD int, name string) (unix.Stat_t, bool, error) {
	var stat unix.Stat_t
	err := unix.Fstatat(parentFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return unix.Stat_t{}, false, nil
	}
	if err != nil {
		return unix.Stat_t{}, false, fmt.Errorf("inspect state seed destination %q: %w", name, err)
	}
	return stat, true, nil
}

func createStateSeedStage(rootFD int) (string, int, unix.Stat_t, error) {
	for attempt := 0; attempt < 8; attempt++ {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", -1, unix.Stat_t{}, fmt.Errorf("generate state seed staging name: %w", err)
		}
		name := ".multica-state-seed-" + hex.EncodeToString(random[:])
		if err := unix.Mkdirat(rootFD, name, 0o700); err != nil {
			if errors.Is(err, unix.EEXIST) {
				continue
			}
			return "", -1, unix.Stat_t{}, fmt.Errorf("create state seed staging directory: %w", err)
		}
		stat, exists, err := stateSeedStatAt(rootFD, name)
		if err != nil {
			return "", -1, unix.Stat_t{}, fmt.Errorf("inspect new state seed staging directory: %w", err)
		}
		if !exists {
			return "", -1, unix.Stat_t{}, errors.New("new state seed staging directory disappeared")
		}
		fd, opened, err := openStateSeedChild(rootFD, name, true, true, "staging root")
		if err != nil {
			_ = removeStateSeedNodeAt(rootFD, name, &stat)
			return "", -1, unix.Stat_t{}, err
		}
		if !sameStateSeedNode(stat, opened) {
			_ = unix.Close(fd)
			return "", -1, unix.Stat_t{}, errors.New("state seed staging directory changed while opening")
		}
		return name, fd, stat, nil
	}
	return "", -1, unix.Stat_t{}, errors.New("allocate unique state seed staging directory")
}
