//go:build !unix

package repocache

import (
	"fmt"
	"runtime"
)

func openStableDirectory(path string) (*stableDirectory, error) {
	return nil, fmt.Errorf("stable checkout directories are unsupported on %s", runtime.GOOS)
}
