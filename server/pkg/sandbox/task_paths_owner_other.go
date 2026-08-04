//go:build !(aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris)

package sandbox

import "os"

func requireCurrentUserOwner(os.FileInfo) error { return nil }
