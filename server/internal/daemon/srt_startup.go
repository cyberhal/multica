package daemon

import (
	"context"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/sandbox/srt"
)

const srtStartupProbeTimeout = 30 * time.Second

func (d *Daemon) anthropicSRTResolver() srt.InstallationResolver {
	if d.srtInstallationResolver != nil {
		return d.srtInstallationResolver
	}
	return srt.NewInstallationResolver()
}

func (d *Daemon) newAnthropicSRTLauncher(installation srt.Installation, policy srt.Policy) (agent.RuntimeProcessLauncher, error) {
	if d.srtLauncherFactory != nil {
		return d.srtLauncherFactory(installation, policy)
	}
	return srt.NewLauncher(installation, policy)
}

func (d *Daemon) probeAnthropicSRTAtStartup(ctx context.Context) {
	if !d.cfg.SandboxPolicies.usesAnthropicSRT() {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, srtStartupProbeTimeout)
	defer cancel()
	installation, err := d.anthropicSRTResolver().Resolve(probeCtx, daemonPATH())
	if err != nil {
		d.logger.Warn("anthropic SRT startup capability unavailable",
			"policy", SandboxAnthropicSRT,
			"platform", runtimePlatform(),
			"reason", classifySRTAvailabilityError(err),
		)
		return
	}
	digest := installation.PackageSHA256
	if len(digest) > 12 {
		digest = digest[:12]
	}
	d.logger.Info("anthropic SRT startup capability available",
		"policy", SandboxAnthropicSRT,
		"platform", runtimePlatform(),
		"package_version", installation.Version,
		"package_identity_prefix", digest,
		"platform_dependencies", len(installation.Dependencies),
	)
}

func classifySRTAvailabilityError(err error) string {
	message := strings.ToLower(err.Error())
	for _, item := range []struct {
		match  string
		reason string
	}{
		{match: "node.js", reason: "node_unavailable"},
		{match: "sandbox-runtime", reason: "srt_unavailable"},
		{match: "bubblewrap", reason: "bwrap_unavailable"},
		{match: "bwrap", reason: "bwrap_unavailable"},
		{match: "socat", reason: "socat_unavailable"},
		{match: "executable rg", reason: "rg_unavailable"},
		{match: "executable which", reason: "which_unavailable"},
		{match: "unsupported", reason: "unsupported_platform"},
	} {
		if strings.Contains(message, item.match) {
			return item.reason
		}
	}
	return "capability_probe_failed"
}
