package daemon

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/pkg/sandbox/srt"
)

type staticSRTInstallationResolver struct {
	installation srt.Installation
	err          error
	calls        int
	onResolve    func()
}

func (resolver *staticSRTInstallationResolver) Resolve(context.Context, string) (srt.Installation, error) {
	resolver.calls++
	if resolver.onResolve != nil {
		resolver.onResolve()
	}
	return resolver.installation, resolver.err
}

func TestProbeAnthropicSRTAtStartupIsAdvisoryAndRedacted(t *testing.T) {
	policies, err := NewSandboxPolicySet(cli.AgentSandboxConfig{
		Providers: map[string]cli.SandboxPolicy{"claude": cli.SandboxAnthropicSRT},
	})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	resolver := &staticSRTInstallationResolver{
		err: errors.New("anthropic-srt requires executable bwrap at /secret/operator/bin/bwrap"),
	}
	d := &Daemon{
		cfg:                     Config{SandboxPolicies: policies},
		logger:                  slog.New(slog.NewTextHandler(&output, nil)),
		srtInstallationResolver: resolver,
	}
	d.probeAnthropicSRTAtStartup(context.Background())
	if resolver.calls != 1 {
		t.Fatalf("resolver calls = %d, want 1", resolver.calls)
	}
	logged := output.String()
	if !strings.Contains(logged, "bwrap_unavailable") {
		t.Fatalf("startup log = %q, want stable reason", logged)
	}
	if strings.Contains(logged, "/secret/operator") {
		t.Fatalf("startup log exposed installation path: %q", logged)
	}
}

func TestProbeAnthropicSRTAtStartupSkipsUnselectedPolicy(t *testing.T) {
	policies, err := NewSandboxPolicySet(cli.AgentSandboxConfig{})
	if err != nil {
		t.Fatal(err)
	}
	resolver := &staticSRTInstallationResolver{}
	d := &Daemon{
		cfg:                     Config{SandboxPolicies: policies},
		logger:                  slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		srtInstallationResolver: resolver,
	}
	d.probeAnthropicSRTAtStartup(context.Background())
	if resolver.calls != 0 {
		t.Fatalf("resolver calls = %d, want 0", resolver.calls)
	}
}

func TestProbeAnthropicSRTAtStartupLogsBoundedIdentity(t *testing.T) {
	policies, err := NewSandboxPolicySet(cli.AgentSandboxConfig{Default: cli.SandboxAnthropicSRT})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	resolver := &staticSRTInstallationResolver{installation: srt.Installation{
		Version:       srt.SupportedVersion,
		PackageSHA256: "0123456789abcdef",
		Dependencies: map[string]srt.ExecutableIdentity{
			"bwrap": {Path: "/secret/bwrap", SHA256: "digest"},
		},
	}}
	d := &Daemon{
		cfg:                     Config{SandboxPolicies: policies},
		logger:                  slog.New(slog.NewTextHandler(&output, nil)),
		srtInstallationResolver: resolver,
	}
	d.probeAnthropicSRTAtStartup(context.Background())
	logged := output.String()
	for _, want := range []string{srt.SupportedVersion, "0123456789ab", "platform_dependencies=1"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("startup log = %q, want %q", logged, want)
		}
	}
	if strings.Contains(logged, "/secret/bwrap") || strings.Contains(logged, "0123456789abcdef") {
		t.Fatalf("startup log exposed full identity: %q", logged)
	}
}
