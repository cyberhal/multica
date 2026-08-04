package srt

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"time"
)

func validateBoundaryCapability(installation Installation) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	bwrap, ok := installation.Dependencies["bwrap"]
	if !ok || bwrap.Path == "" {
		return fmt.Errorf("anthropic-srt unavailable: verified bubblewrap identity is missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, bwrap.Path,
		"--die-with-parent",
		"--unshare-user",
		"--unshare-pid",
		"--unshare-net",
		"--ro-bind", "/", "/",
		"--proc", "/proc",
		"--dev", "/dev",
		"--", "/bin/true",
	)
	command.Env = sanitizeProbeEnvironment(installation.DaemonPath)
	_, _, err := boundedOutput(command, probeOutputLimit)
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("anthropic-srt unavailable: bubblewrap capability probe timed out or was canceled: %w", ctxErr)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return errors.New("anthropic-srt unavailable: bubblewrap cannot create required user/PID/network namespaces; enable unprivileged user namespaces and permit bwrap in AppArmor; probe details suppressed")
	}
	return errors.New("anthropic-srt unavailable: bubblewrap capability probe could not start")
}
