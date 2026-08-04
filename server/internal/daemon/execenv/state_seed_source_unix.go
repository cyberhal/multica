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

func copyStateSeedSource(sourceRoot, relative, destination string, kind stateSeedKind, budget *stateSeedBudget) error {
	rootFD, err := openStateSeedAbsoluteDirectory(sourceRoot)
	if err != nil {
		return err
	}
	defer unix.Close(rootFD)

	currentFD := rootFD
	components := strings.Split(filepath.Clean(relative), string(filepath.Separator))
	for index, component := range components {
		wantDirectory := index < len(components)-1
		childFD, err := openStateSeedChild(currentFD, component, wantDirectory, true)
		if err != nil {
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
	return copyStateSeedFD(currentFD, destination, kind, 0, budget)
}

func openStateSeedAbsoluteDirectory(path string) (int, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return -1, errors.New("state seed source root must be absolute")
	}
	fd, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open filesystem root for state seed: %w", err)
	}
	components := strings.Split(strings.TrimPrefix(clean, string(filepath.Separator)), string(filepath.Separator))
	for _, component := range components {
		if component == "" {
			continue
		}
		next, err := openStateSeedChild(fd, component, true, false)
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
		return -1, fmt.Errorf("inspect opened state seed source root: %w", err)
	}
	if rootStat.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("state seed source root owner uid %d does not match daemon uid %d", rootStat.Uid, os.Geteuid())
	}
	return fd, nil
}

func openStateSeedChild(parentFD int, name string, requireDirectory, requireOwner bool) (int, error) {
	var before unix.Stat_t
	if err := unix.Fstatat(parentFD, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, fmt.Errorf("inspect state seed source child %q: %w", name, err)
	}
	if before.Mode&unix.S_IFMT == unix.S_IFLNK {
		return -1, fmt.Errorf("state seed source child %q is a symlink", name)
	}
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if requireDirectory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(parentFD, name, flags, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return -1, fmt.Errorf("state seed source child %q is a symlink", name)
		}
		return -1, fmt.Errorf("open state seed source child %q: %w", name, err)
	}
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("inspect opened state seed source child %q: %w", name, err)
	}
	if before.Dev != opened.Dev || before.Ino != opened.Ino {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("state seed source child %q changed while opening", name)
	}
	if requireOwner && opened.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("state seed source child %q owner uid %d does not match daemon uid %d", name, opened.Uid, os.Geteuid())
	}
	return fd, nil
}

func copyStateSeedFD(fd int, destination string, kind stateSeedKind, depth int, budget *stateSeedBudget) error {
	file := os.NewFile(uintptr(fd), "state-seed-source")
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("wrap state seed source descriptor")
	}
	defer file.Close()

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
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
		if depth > maxStateSeedDepth {
			return fmt.Errorf("state seed tree depth exceeds %d", maxStateSeedDepth)
		}
		if err := os.Mkdir(destination, 0o700); err != nil {
			return fmt.Errorf("create state seed directory: %w", err)
		}
		entries, err := file.ReadDir(-1)
		if err != nil {
			return fmt.Errorf("read state seed directory: %w", err)
		}
		for _, entry := range entries {
			childFD, err := openStateSeedChild(fd, entry.Name(), false, true)
			if err != nil {
				return err
			}
			if err := copyStateSeedFD(childFD, filepath.Join(destination, entry.Name()), 0, depth+1, budget); err != nil {
				return err
			}
		}
		return nil
	case unix.S_IFREG:
		if stat.Size > maxStateSeedFileBytes {
			return fmt.Errorf("state seed source exceeds file byte limit %d", maxStateSeedFileBytes)
		}
		budget.bytes += stat.Size
		if budget.bytes > maxStateSeedTotalBytes {
			return fmt.Errorf("state seed sources exceed total byte limit %d", maxStateSeedTotalBytes)
		}
		destinationFile, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("create state seed file: %w", err)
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
