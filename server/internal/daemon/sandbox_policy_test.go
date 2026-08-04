package daemon

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func TestSandboxPolicySetResolution(t *testing.T) {
	tests := []struct {
		name     string
		config   cli.AgentSandboxConfig
		provider string
		goos     string
		want     SandboxPolicy
		wantErr  string
	}{
		{name: "absent object", provider: "codex", goos: "darwin", want: SandboxLegacy},
		{name: "empty object", config: cli.AgentSandboxConfig{Providers: map[string]cli.SandboxPolicy{}}, provider: "claude", goos: "linux", want: SandboxLegacy},
		{name: "default", config: cli.AgentSandboxConfig{Default: cli.SandboxAnthropicSRT}, provider: "kimi", goos: "linux", want: SandboxAnthropicSRT},
		{name: "provider override", config: cli.AgentSandboxConfig{Default: cli.SandboxAnthropicSRT, Providers: map[string]cli.SandboxPolicy{"claude": cli.SandboxLegacy}}, provider: "claude", goos: "linux", want: SandboxLegacy},
		{name: "override wins", config: cli.AgentSandboxConfig{Default: cli.SandboxLegacy, Providers: map[string]cli.SandboxPolicy{"codex": cli.SandboxCodexPermissionProfile}}, provider: "codex", goos: "darwin", want: SandboxCodexPermissionProfile},
		{name: "empty override clears", config: cli.AgentSandboxConfig{Default: cli.SandboxAnthropicSRT, Providers: map[string]cli.SandboxPolicy{"grok": ""}}, provider: "grok", goos: "darwin", want: SandboxAnthropicSRT},
		{name: "default invalid provider", config: cli.AgentSandboxConfig{Default: cli.SandboxAnthropicSRT}, provider: "opencode", goos: "linux", wantErr: "unsupported for provider"},
		{name: "default named profile invalid provider", config: cli.AgentSandboxConfig{Default: cli.SandboxCodexPermissionProfile}, provider: "claude", goos: "darwin", wantErr: "only valid for provider"},
		{name: "srt windows", config: cli.AgentSandboxConfig{Default: cli.SandboxAnthropicSRT}, provider: "codex", goos: "windows", wantErr: "supported platforms: darwin, linux"},
		{name: "named profile linux", config: cli.AgentSandboxConfig{Default: cli.SandboxCodexPermissionProfile}, provider: "codex", goos: "linux", wantErr: "only supported"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set, err := NewSandboxPolicySet(tt.config)
			if err != nil {
				t.Fatalf("NewSandboxPolicySet: %v", err)
			}
			got, err := set.Resolve(tt.provider, tt.goos)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Resolve error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got != tt.want {
				t.Fatalf("Resolve = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewSandboxPolicySetRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  cli.AgentSandboxConfig
		wantErr string
	}{
		{name: "invalid default", config: cli.AgentSandboxConfig{Default: "full-access"}, wantErr: "invalid agent sandbox policy"},
		{name: "invalid override", config: cli.AgentSandboxConfig{Providers: map[string]cli.SandboxPolicy{"codex": "full-access"}}, wantErr: "invalid agent sandbox policy"},
		{name: "unknown provider", config: cli.AgentSandboxConfig{Providers: map[string]cli.SandboxPolicy{"opencode": cli.SandboxLegacy}}, wantErr: "provider override \"opencode\" is unsupported"},
		{name: "named profile for non-codex", config: cli.AgentSandboxConfig{Providers: map[string]cli.SandboxPolicy{"claude": cli.SandboxCodexPermissionProfile}}, wantErr: "only valid for provider"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewSandboxPolicySet(tt.config)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("NewSandboxPolicySet error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestSandboxPolicySetCopiesProviderOverrides(t *testing.T) {
	config := cli.AgentSandboxConfig{Providers: map[string]cli.SandboxPolicy{"codex": cli.SandboxCodexPermissionProfile}}
	set, err := NewSandboxPolicySet(config)
	if err != nil {
		t.Fatal(err)
	}
	config.Providers["codex"] = cli.SandboxLegacy

	got, err := set.Resolve("codex", "darwin")
	if err != nil {
		t.Fatal(err)
	}
	if got != SandboxCodexPermissionProfile {
		t.Fatalf("Resolve after source mutation = %q, want immutable %q", got, SandboxCodexPermissionProfile)
	}
}

func TestSandboxPolicySelectionReportsSource(t *testing.T) {
	set, err := NewSandboxPolicySet(cli.AgentSandboxConfig{
		Default: cli.SandboxAnthropicSRT,
		Providers: map[string]cli.SandboxPolicy{
			"codex": cli.SandboxLegacy,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	override, err := set.resolve("codex", "darwin")
	if err != nil {
		t.Fatal(err)
	}
	if override.Policy != SandboxLegacy || override.Source != "override" {
		t.Fatalf("codex selection = %#v, want legacy override", override)
	}
	fromDefault, err := set.resolve("claude", "darwin")
	if err != nil {
		t.Fatal(err)
	}
	if fromDefault.Policy != SandboxAnthropicSRT || fromDefault.Source != "default" {
		t.Fatalf("claude selection = %#v, want anthropic-srt default", fromDefault)
	}
	implicit, err := (SandboxPolicySet{}).resolve("opencode", "windows")
	if err != nil {
		t.Fatal(err)
	}
	if implicit.Policy != SandboxLegacy || implicit.Source != "implicit" {
		t.Fatalf("implicit selection = %#v, want legacy implicit", implicit)
	}
}

func TestSandboxPolicySetUsesAnthropicSRTOnlyWhenEffective(t *testing.T) {
	t.Parallel()

	legacy, err := NewSandboxPolicySet(cli.AgentSandboxConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.usesAnthropicSRT() {
		t.Fatal("implicit legacy config unexpectedly requires an SRT startup probe")
	}

	selected, err := NewSandboxPolicySet(cli.AgentSandboxConfig{
		Providers: map[string]cli.SandboxPolicy{"kimi": cli.SandboxAnthropicSRT},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !selected.usesAnthropicSRT() {
		t.Fatal("provider SRT override did not require a startup probe")
	}

	overridden, err := NewSandboxPolicySet(cli.AgentSandboxConfig{
		Default: cli.SandboxAnthropicSRT,
		Providers: map[string]cli.SandboxPolicy{
			"codex":  cli.SandboxLegacy,
			"claude": cli.SandboxLegacy,
			"kimi":   cli.SandboxLegacy,
			"grok":   cli.SandboxLegacy,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if overridden.usesAnthropicSRT() {
		t.Fatal("fully overridden SRT default unexpectedly required a startup probe")
	}
}

func TestRunTaskSelectedAnthropicSRTNeverLaunchesDirect(t *testing.T) {
	set, err := NewSandboxPolicySet(cli.AgentSandboxConfig{Default: cli.SandboxAnthropicSRT})
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{cfg: Config{SandboxPolicies: set}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err = d.runTask(context.Background(), Task{ID: "task-srt-selection", WorkspaceID: "workspace-srt-selection"}, "codex", 0, logger)
	if err == nil || !strings.Contains(err.Error(), "agent sandbox policy") {
		t.Fatalf("runTask error = %v, want selected SRT failure", err)
	}
	if strings.Contains(err.Error(), "no agent configured") {
		t.Fatalf("runTask reached agent launch setup instead of failing selected SRT: %v", err)
	}
}
