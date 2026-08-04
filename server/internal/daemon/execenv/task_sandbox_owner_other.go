//go:build !(aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris)

package execenv

import "os"

func requireCurrentProcessOwner(os.FileInfo) error { return nil }
