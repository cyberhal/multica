//go:build darwin || linux

package execenv

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// copyStateSeedSourceAt copies a manifest-selected source into a name beneath
// an already-pinned destination directory. Both sides are traversed without
// following symlinks; no destination mutation is addressed by an absolute
// pathname.
type stateSeedSource struct {
	ancestry        []stateSeedPathNode
	node            stateSeedBoundNode
	sourceRootMount uint64
	bound           bool
}

func (source stateSeedSource) present() bool { return source.bound }

func (source stateSeedSource) rejectMappedDestinationAliasAt(parentFD int, name string) error {
	destination, exists, err := stateSeedStatAt(parentFD, name)
	if err != nil || !exists {
		return err
	}
	if source.bound && uint64(destination.Dev) == source.node.device && uint64(destination.Ino) == source.node.inode {
		return errors.New("state seed source aliases its mapped destination")
	}
	return nil
}

func validateStateSeedRootRelation(sourceRoot string, expectedSource os.FileInfo, destinationRoot string, expectedDestination os.FileInfo) error {
	sourceFD, sourceAncestry, err := openStateSeedAbsoluteDirectoryWithAncestry(sourceRoot, "source root")
	if err != nil {
		return err
	}
	defer unix.Close(sourceFD)
	destinationFD, destinationAncestry, err := openStateSeedAbsoluteDirectoryWithAncestry(destinationRoot, "destination root")
	if err != nil {
		return err
	}
	defer unix.Close(destinationFD)
	if !stateSeedFileInfoMatchesPathNode(expectedSource, sourceAncestry[len(sourceAncestry)-1]) {
		return errors.New("state seed source root changed before preflight")
	}
	if !stateSeedFileInfoMatchesPathNode(expectedDestination, destinationAncestry[len(destinationAncestry)-1]) {
		return errors.New("state seed destination root changed before preflight")
	}
	if stateSeedAncestryContains(sourceAncestry, destinationAncestry[len(destinationAncestry)-1]) {
		return errors.New("state seed destination root contains source root")
	}
	return nil
}

func bindStateSeedSource(sourceRoot string, expectedRoot os.FileInfo, destinationRoot string, expectedDestination os.FileInfo, entry stateSeedEntry, budget *stateSeedBudget) (stateSeedSource, error) {
	sourceFD, sourceAncestry, sourceStat, sourceRootMount, err := openStateSeedRelative(sourceRoot, entry.sourceRelative, "source")
	if err != nil {
		return stateSeedSource{}, err
	}
	if !stateSeedFileInfoMatchesPathNode(expectedRoot, stateSeedRelativeRootNode(sourceAncestry, entry.sourceRelative)) {
		_ = unix.Close(sourceFD)
		return stateSeedSource{}, errors.New("state seed source root changed before preflight")
	}
	destinationFD, destinationRootAncestry, err := openStateSeedAbsoluteDirectoryWithAncestry(destinationRoot, "destination root")
	if err != nil {
		_ = unix.Close(sourceFD)
		return stateSeedSource{}, err
	}
	_ = unix.Close(destinationFD)
	if !stateSeedFileInfoMatchesPathNode(expectedDestination, destinationRootAncestry[len(destinationRootAncestry)-1]) {
		_ = unix.Close(sourceFD)
		return stateSeedSource{}, errors.New("state seed destination root changed before preflight")
	}
	destinationNode := destinationRootAncestry[len(destinationRootAncestry)-1]
	if err := inspectStateSeedSourceFD(sourceFD, entry.kind, destinationNode, sourceRootMount, 0, budget); err != nil {
		return stateSeedSource{}, err
	}

	destinationFD, destinationAncestry, destinationStat, _, err := openStateSeedRelative(destinationRoot, entry.destinationRelative, "mapped destination")
	if err == nil {
		defer unix.Close(destinationFD)
		if !stateSeedFileInfoMatchesPathNode(expectedDestination, stateSeedRelativeRootNode(destinationAncestry, entry.destinationRelative)) {
			return stateSeedSource{}, errors.New("state seed destination root changed before preflight")
		}
		if sameStateSeedNode(sourceStat, destinationStat) {
			return stateSeedSource{}, errors.New("state seed source aliases its mapped destination")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return stateSeedSource{}, err
	}
	if stateSeedAncestryContains(sourceAncestry, destinationNode) ||
		(entry.kind == stateSeedDirectory && stateSeedAncestryContains(destinationRootAncestry, bindStateSeedPathNode(sourceStat))) {
		return stateSeedSource{}, errors.New("state seed selected source overlaps destination root")
	}
	return stateSeedSource{
		ancestry: sourceAncestry, node: bindStateSeedNode(sourceStat),
		sourceRootMount: sourceRootMount, bound: true,
	}, nil
}

func stateSeedRelativeRootNode(ancestry []stateSeedPathNode, relative string) stateSeedPathNode {
	components := strings.Split(filepath.Clean(relative), string(filepath.Separator))
	return ancestry[len(ancestry)-len(components)-1]
}

func copyStateSeedSourceAt(sourceRoot, relative string, destinationParentFD int, destinationName string, kind stateSeedKind, selected stateSeedSource, budget *stateSeedBudget) error {
	currentFD, ancestry, opened, sourceRootMount, err := openStateSeedRelative(sourceRoot, relative, "source")
	if err != nil {
		return err
	}
	if !selected.bound || sourceRootMount != selected.sourceRootMount || !equalStateSeedAncestry(ancestry, selected.ancestry) || bindStateSeedNode(opened) != selected.node {
		_ = unix.Close(currentFD)
		return errors.New("state seed source changed after preflight")
	}
	return copyStateSeedFDAt(currentFD, destinationParentFD, destinationName, kind, selected.sourceRootMount, 0, budget)
}

func openStateSeedRelative(root, relative, label string) (int, []stateSeedPathNode, unix.Stat_t, uint64, error) {
	rootFD, ancestry, err := openStateSeedAbsoluteDirectoryWithAncestry(root, label+" root")
	if err != nil {
		return -1, nil, unix.Stat_t{}, 0, err
	}
	var rootStat unix.Stat_t
	if err := unix.Fstat(rootFD, &rootStat); err != nil {
		_ = unix.Close(rootFD)
		return -1, nil, unix.Stat_t{}, 0, fmt.Errorf("inspect state seed %s root mount: %w", label, err)
	}
	rootMount, err := stateSeedMountID(rootFD, rootStat)
	if err != nil {
		_ = unix.Close(rootFD)
		return -1, nil, unix.Stat_t{}, 0, fmt.Errorf("inspect state seed %s root mount: %w", label, err)
	}

	currentFD := rootFD
	components := strings.Split(filepath.Clean(relative), string(filepath.Separator))
	for index, component := range components {
		wantDirectory := index < len(components)-1
		childFD, opened, err := openStateSeedChild(currentFD, component, wantDirectory, true, label)
		if err != nil {
			_ = unix.Close(currentFD)
			return -1, nil, unix.Stat_t{}, 0, err
		}
		_ = unix.Close(currentFD)
		currentFD = childFD
		ancestry = append(ancestry, bindStateSeedPathNode(opened))
		if index == len(components)-1 {
			return currentFD, ancestry, opened, rootMount, nil
		}
	}
	if currentFD == rootFD {
		_ = unix.Close(rootFD)
		return -1, nil, unix.Stat_t{}, 0, errors.New("state seed relative path resolves to its root")
	}
	_ = unix.Close(currentFD)
	return -1, nil, unix.Stat_t{}, 0, errors.New("state seed relative path is empty")
}

func stateSeedAncestryContains(ancestry []stateSeedPathNode, node stateSeedPathNode) bool {
	for _, ancestor := range ancestry {
		if ancestor.device == node.device && ancestor.inode == node.inode {
			return true
		}
	}
	return false
}

func equalStateSeedAncestry(left, right []stateSeedPathNode) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func stateSeedFileInfoMatchesPathNode(info os.FileInfo, node stateSeedPathNode) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && uint64(stat.Dev) == node.device && uint64(stat.Ino) == node.inode
}

func validateStateSeedSourceKind(stat unix.Stat_t, kind stateSeedKind) error {
	mode := stat.Mode & unix.S_IFMT
	if kind == stateSeedFile && mode != unix.S_IFREG {
		return errors.New("state seed source is not a regular file")
	}
	if kind == stateSeedDirectory && mode != unix.S_IFDIR {
		return errors.New("state seed source is not a directory")
	}
	return nil
}

// inspectStateSeedSourceFD proves the complete selected tree is bounded and
// owned before any destination handle can change modes or publish an entry.
// The function owns sourceFD and closes it on every return path.
func inspectStateSeedSourceFD(sourceFD int, kind stateSeedKind, forbiddenDestination stateSeedPathNode, sourceRootMount uint64, depth int, budget *stateSeedBudget) error {
	file := os.NewFile(uintptr(sourceFD), "state-seed-source-preflight")
	if file == nil {
		_ = unix.Close(sourceFD)
		return errors.New("wrap state seed source preflight descriptor")
	}
	defer file.Close()
	if depth > maxStateSeedDepth {
		return fmt.Errorf("state seed tree depth exceeds %d", maxStateSeedDepth)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(sourceFD, &stat); err != nil {
		return fmt.Errorf("inspect state seed source preflight descriptor: %w", err)
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("state seed source owner uid %d does not match daemon uid %d", stat.Uid, os.Geteuid())
	}
	mountID, err := stateSeedMountID(sourceFD, stat)
	if err != nil {
		return fmt.Errorf("inspect state seed source mount: %w", err)
	}
	if mountID != sourceRootMount {
		return errors.New("state seed selected source crosses a filesystem mount")
	}
	if uint64(stat.Dev) == forbiddenDestination.device && uint64(stat.Ino) == forbiddenDestination.inode {
		return errors.New("state seed selected source overlaps destination root")
	}
	if err := validateStateSeedSourceKind(stat, kind); err != nil {
		return err
	}
	budget.files++
	if budget.files > maxStateSeedFiles {
		return fmt.Errorf("state seed file count exceeds %d", maxStateSeedFiles)
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		if stat.Size > maxStateSeedFileBytes {
			return fmt.Errorf("state seed source exceeds file byte limit %d", maxStateSeedFileBytes)
		}
		budget.bytes += stat.Size
		if budget.bytes > maxStateSeedTotalBytes {
			return fmt.Errorf("state seed sources exceed total byte limit %d", maxStateSeedTotalBytes)
		}
		return nil
	case unix.S_IFDIR:
		entries, err := file.ReadDir(-1)
		if err != nil {
			return fmt.Errorf("read state seed source during preflight: %w", err)
		}
		for _, entry := range entries {
			childFD, _, err := openStateSeedChild(sourceFD, entry.Name(), false, true, "source preflight")
			if err != nil {
				return err
			}
			if err := inspectStateSeedSourceFD(childFD, 0, forbiddenDestination, sourceRootMount, depth+1, budget); err != nil {
				return err
			}
		}
		return nil
	default:
		return errors.New("state seed source is neither a regular file nor directory")
	}
}

func openStateSeedAbsoluteDirectory(path, label string) (int, error) {
	fd, _, err := openStateSeedAbsoluteDirectoryWithAncestry(path, label)
	return fd, err
}

func openStateSeedAbsoluteDirectoryWithAncestry(path, label string) (int, []stateSeedPathNode, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return -1, nil, fmt.Errorf("state seed %s must be absolute", label)
	}
	fd, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil, fmt.Errorf("open filesystem root for state seed %s: %w", label, err)
	}
	var rootStat unix.Stat_t
	if err := unix.Fstat(fd, &rootStat); err != nil {
		_ = unix.Close(fd)
		return -1, nil, fmt.Errorf("inspect filesystem root for state seed %s: %w", label, err)
	}
	ancestry := []stateSeedPathNode{bindStateSeedPathNode(rootStat)}
	components := strings.Split(strings.TrimPrefix(clean, string(filepath.Separator)), string(filepath.Separator))
	for _, component := range components {
		if component == "" {
			continue
		}
		next, nextStat, err := openStateSeedChild(fd, component, true, false, label)
		if err != nil {
			_ = unix.Close(fd)
			return -1, nil, err
		}
		_ = unix.Close(fd)
		fd = next
		ancestry = append(ancestry, bindStateSeedPathNode(nextStat))
	}
	var finalStat unix.Stat_t
	if err := unix.Fstat(fd, &finalStat); err != nil {
		_ = unix.Close(fd)
		return -1, nil, fmt.Errorf("inspect opened state seed %s: %w", label, err)
	}
	if finalStat.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(fd)
		return -1, nil, fmt.Errorf("state seed %s owner uid %d does not match daemon uid %d", label, finalStat.Uid, os.Geteuid())
	}
	return fd, ancestry, nil
}

func openStateSeedChild(parentFD int, name string, requireDirectory, requireOwner bool, label string) (int, unix.Stat_t, error) {
	var before unix.Stat_t
	if err := unix.Fstatat(parentFD, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, unix.Stat_t{}, fmt.Errorf("inspect state seed %s child %q: %w", label, name, err)
	}
	if before.Mode&unix.S_IFMT == unix.S_IFLNK {
		return -1, unix.Stat_t{}, fmt.Errorf("state seed %s child %q is a symlink", label, name)
	}
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if requireDirectory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(parentFD, name, flags, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return -1, unix.Stat_t{}, fmt.Errorf("state seed %s child %q is a symlink", label, name)
		}
		return -1, unix.Stat_t{}, fmt.Errorf("open state seed %s child %q: %w", label, name, err)
	}
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, fmt.Errorf("inspect opened state seed %s child %q: %w", label, name, err)
	}
	if !sameStateSeedNode(before, opened) {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, fmt.Errorf("state seed %s child %q changed while opening", label, name)
	}
	if requireOwner && opened.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(fd)
		return -1, unix.Stat_t{}, fmt.Errorf("state seed %s child %q owner uid %d does not match daemon uid %d", label, name, opened.Uid, os.Geteuid())
	}
	return fd, opened, nil
}

func copyStateSeedFDAt(sourceFD, destinationParentFD int, destinationName string, kind stateSeedKind, sourceRootMount uint64, depth int, budget *stateSeedBudget) error {
	if depth > maxStateSeedDepth {
		_ = unix.Close(sourceFD)
		return fmt.Errorf("state seed tree depth exceeds %d", maxStateSeedDepth)
	}
	file := os.NewFile(uintptr(sourceFD), "state-seed-source")
	if file == nil {
		_ = unix.Close(sourceFD)
		return errors.New("wrap state seed source descriptor")
	}
	defer file.Close()

	var stat unix.Stat_t
	if err := unix.Fstat(sourceFD, &stat); err != nil {
		return fmt.Errorf("inspect state seed source descriptor: %w", err)
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("state seed source owner uid %d does not match daemon uid %d", stat.Uid, os.Geteuid())
	}
	mountID, err := stateSeedMountID(sourceFD, stat)
	if err != nil {
		return fmt.Errorf("inspect state seed source mount: %w", err)
	}
	if mountID != sourceRootMount {
		return errors.New("state seed selected source crosses a filesystem mount")
	}
	budget.files++
	if budget.files > maxStateSeedFiles {
		return fmt.Errorf("state seed file count exceeds %d", maxStateSeedFiles)
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		if kind == stateSeedFile {
			return errors.New("state seed source is not a regular file")
		}
		if err := unix.Mkdirat(destinationParentFD, destinationName, 0o700); err != nil {
			return fmt.Errorf("create state seed directory: %w", err)
		}
		destinationFD, _, err := openStateSeedChild(destinationParentFD, destinationName, true, true, "staging destination")
		if err != nil {
			return err
		}
		defer unix.Close(destinationFD)
		entries, err := file.ReadDir(-1)
		if err != nil {
			return fmt.Errorf("read state seed directory: %w", err)
		}
		for _, entry := range entries {
			childFD, _, err := openStateSeedChild(sourceFD, entry.Name(), false, true, "source")
			if err != nil {
				return err
			}
			if err := copyStateSeedFDAt(childFD, destinationFD, entry.Name(), 0, sourceRootMount, depth+1, budget); err != nil {
				return err
			}
		}
		return nil
	case unix.S_IFREG:
		if kind == stateSeedDirectory {
			return errors.New("state seed source is not a directory")
		}
		if stat.Size > maxStateSeedFileBytes {
			return fmt.Errorf("state seed source exceeds file byte limit %d", maxStateSeedFileBytes)
		}
		budget.bytes += stat.Size
		if budget.bytes > maxStateSeedTotalBytes {
			return fmt.Errorf("state seed sources exceed total byte limit %d", maxStateSeedTotalBytes)
		}
		destinationFD, err := unix.Openat(destinationParentFD, destinationName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return fmt.Errorf("create state seed file: %w", err)
		}
		destinationFile := os.NewFile(uintptr(destinationFD), "state-seed-destination")
		if destinationFile == nil {
			_ = unix.Close(destinationFD)
			return errors.New("wrap state seed destination descriptor")
		}
		written, copyErr := io.Copy(destinationFile, io.LimitReader(file, maxStateSeedFileBytes+1))
		closeErr := destinationFile.Close()
		if copyErr != nil {
			return fmt.Errorf("copy state seed file: %w", copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close state seed file: %w", closeErr)
		}
		if written != stat.Size {
			return errors.New("state seed source changed size during copy")
		}
		return nil
	default:
		return errors.New("state seed source is neither a regular file nor directory")
	}
}

func sameStateSeedNode(left, right unix.Stat_t) bool {
	return left.Dev == right.Dev && left.Ino == right.Ino
}
