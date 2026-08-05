//go:build darwin

package execenv

import "golang.org/x/sys/unix"

func stateSeedMountID(_ int, stat unix.Stat_t) (uint64, error) {
	return uint64(stat.Dev), nil
}
