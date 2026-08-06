//go:build !unix

package repocache

import "fmt"

func filesystemIdentity(path string) (string, error) {
	return "", fmt.Errorf("filesystem identity is unsupported for %s", path)
}
