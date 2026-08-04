//go:build darwin

package execenv

import "golang.org/x/sys/unix"

func renameStateSeedNoReplace(fromFD int, from string, toFD int, to string) error {
	return unix.RenameatxNp(fromFD, from, toFD, to, unix.RENAME_EXCL)
}
