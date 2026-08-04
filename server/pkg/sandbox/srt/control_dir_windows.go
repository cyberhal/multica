//go:build windows

package srt

import "errors"

func lockControlDirectory(string) (func() error, error) {
	return nil, errors.New("anthropic-srt control directories are unsupported on Windows")
}
