//go:build darwin || linux

package execenv

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// copyStateSeedSourceAt copies a manifest-selected source into a name beneath
// an already-pinned destination directory. Both sides are traversed without
// following symlinks; no destination mutation is addressed by an absolute
// pathname.
func copyStateSeedSourceAt(sourceRoot, relative string, destinationParentFD int, destinationName string, kind stateSeedKind, budget *stateSeedBudget) error {
	rootFD, err := openStateSeedAbsoluteDirectory(sourceRoot, "source root")
	if err != nil {
		return err
	}
	defer unix.Close(rootFD)

	currentFD := rootFD
	components := strings.Split(filepath.Clean(relative), string(filepath.Separator))
	for index, component := range components {
		wantDirectory := index < len(components)-1
		childFD, _, err := openStateSeedChild(currentFD, component, wantDirectory, true, "source")
		if err != nil {
			if currentFD != rootFD {
				_ = unix.Close(currentFD)
			}
			return err
		}
		if currentFD != rootFD {
			_ = unix.Close(currentFD)
		}
		currentFD = childFD
	}
	if currentFD == rootFD {
		return errors.New("state seed source relative path resolves to its root")
	}
	return copyStateSeedFDAt(currentFD, destinationParentFD, destinationName, kind, 0, budget)
}

func openStateSeedAbsoluteDirectory(path, label string) (int, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return -1, fmt.Errorf("state seed %s must be absolute", label)
	}
	fd, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open filesystem root for state seed %s: %w", label, err)
	}
	components := strings.Split(strings.TrimPrefix(clean, string(filepath.Separator)), string(filepath.Separator))
	for _, component := range components {
		if component == "" {
			continue
		}
		next, _, err := openStateSeedChild(fd, component, true, false, label)
		if err != nil {
			_ = unix.Close(fd)
			return -1, err
		}
		_ = unix.Close(fd)
		fd = next
	}
	var rootStat unix.Stat_t
	if err := unix.Fstat(fd, &rootStat); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("inspect opened state seed %s: %w", label, err)
	}
	if rootStat.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("state seed %s owner uid %d does not match daemon uid %d", label, rootStat.Uid, os.Geteuid())
	}
	return fd, nil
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

func copyStateSeedFDAt(sourceFD, destinationParentFD int, destinationName string, kind stateSeedKind, depth int, budget *stateSeedBudget) error {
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
			if err := copyStateSeedFDAt(childFD, destinationFD, entry.Name(), 0, depth+1, budget); err != nil {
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
