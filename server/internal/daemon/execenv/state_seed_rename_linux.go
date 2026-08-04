//go:build linux

package execenv

import "golang.org/x/sys/unix"

func renameStateSeedNoReplace(fromFD int, from string, toFD int, to string) error {
	return unix.Renameat2(fromFD, from, toFD, to, unix.RENAME_NOREPLACE)
}
