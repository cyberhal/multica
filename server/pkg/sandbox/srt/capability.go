package srt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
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
	command.Env = trustedBridgeEnvironment(os.Environ(), installation.DaemonPath, nil, "capability-probe")
	output, err := command.CombinedOutput()
	if err == nil {
		return nil
	}
	detail := strings.TrimSpace(string(output))
	if len(detail) > 1024 {
		detail = detail[:1024]
	}
	if detail != "" {
		detail = ": " + detail
	}
	return fmt.Errorf("anthropic-srt unavailable: bubblewrap cannot create required user/PID/network namespaces; enable unprivileged user namespaces and permit bwrap in AppArmor%s", detail)
}
