//go:build windows

package repocache

import "os/exec"

// CommandContext's default cancellation terminates Git on Windows. Process
// group setup is platform-specific and only needed on Unix hosts where Git
// commonly launches ssh or credential-helper descendants.
func configureGitCommandCancellation(_ *exec.Cmd) {}
