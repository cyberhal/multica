package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/agent"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
	"github.com/multica-ai/multica/server/pkg/sandbox/srt"
)

func TestPrepareAnthropicSRTLaunchSnapshotOwnsCodexStateEnvironmentAndLauncher(t *testing.T) {
	sharedCodexHome := t.TempDir()
	t.Setenv("CODEX_HOME", sharedCodexHome)
	paths := testAnthropicSRTPaths(t, "codex")

	resolver := &staticSRTInstallationResolver{installation: srt.Installation{
		Version:       srt.SupportedVersion,
		PackageSHA256: "0123456789abcdef",
	}}
	launcher := &daemonTestExternalLauncher{
		RuntimeProcessLauncher: agent.NewDirectRuntimeProcessLauncher(),
	}
	launcherCalls := 0
	providerStateRoot, _ := paths.IssueStateDir()
	d := &Daemon{
		cfg: Config{
			ServerBaseURL: "http://localhost:8080/api",
			HealthPort:    19514,
		},
		srtInstallationResolver: resolver,
		srtLauncherFactory: func(installation srt.Installation, _ srt.Policy) (agent.RuntimeProcessLauncher, error) {
			launcherCalls++
			if installation.PackageSHA256 != resolver.installation.PackageSHA256 {
				t.Fatal("launcher factory did not receive resolved installation snapshot")
			}
			if _, err := os.Stat(filepath.Join(providerStateRoot, "config.toml")); err != nil {
				t.Fatalf("provider state was not materialized before launcher construction: %v", err)
			}
			return launcher, nil
		},
	}
	base := map[string]string{
		"home":               "/custom/home",
		"CODEX_HOME":         "/custom/codex",
		"Multica_Server_URL": "http://attacker.invalid",
		"MULTICA_DAEMON_URL": "http://attacker.invalid",
		"NO_PROXY":           "localhost,::1",
		"UNRELATED":          "kept",
	}
	snapshot, err := d.prepareAnthropicSRTLaunchSnapshot(context.Background(), anthropicSRTLaunchInput{
		Provider:          "codex",
		ExecutablePath:    "/usr/bin/codex",
		CLIVersion:        "0.144.6",
		Paths:             paths,
		BaseEnvironment:   base,
		CustomEnvironment: map[string]string{"HOME": "/custom/home", "CODEX_HOME": "/custom/codex"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 1 || launcherCalls != 1 {
		t.Fatalf("snapshot resolution calls = resolver:%d launcher:%d, want 1/1", resolver.calls, launcherCalls)
	}
	if snapshot.installation.PackageSHA256 != resolver.installation.PackageSHA256 {
		t.Fatal("snapshot did not retain resolved SRT installation identity")
	}
	if snapshot.codexHome == "" || snapshot.codexHome != snapshot.environment["CODEX_HOME"] {
		t.Fatalf("CODEX_HOME snapshot = %q, env = %q", snapshot.codexHome, snapshot.environment["CODEX_HOME"])
	}
	if snapshot.environment["HOME"] != paths.TaskHome() || snapshot.environment["TMPDIR"] != paths.TaskTemp() {
		t.Fatalf("managed task environment = %#v", snapshot.environment)
	}
	if snapshot.environment["MULTICA_SERVER_URL"] != "http://127.1:8080/api" || snapshot.environment["MULTICA_DAEMON_URL"] != "http://127.1:19514" {
		t.Fatalf("managed daemon routes = %#v", snapshot.environment)
	}
	if snapshot.environment["NO_PROXY"] != "localhost,::1" || snapshot.environment["UNRELATED"] != "kept" {
		t.Fatal("snapshot changed an environment name it does not own")
	}
	for _, alias := range []string{"home", "Multica_Server_URL"} {
		if _, ok := snapshot.environment[alias]; ok {
			t.Fatalf("case-variant managed alias %q survived", alias)
		}
	}
	if base["home"] != "/custom/home" || base["CODEX_HOME"] != "/custom/codex" {
		t.Fatal("snapshot mutated its base environment input")
	}
}

func TestPrepareAnthropicSRTLaunchSnapshotNeverFallsBackWhenLauncherFails(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	paths := testAnthropicSRTPaths(t, "codex")
	resolver := &staticSRTInstallationResolver{installation: srt.Installation{Version: srt.SupportedVersion}}
	wantErr := errors.New("SRT launcher unavailable")
	d := &Daemon{
		cfg:                     Config{ServerBaseURL: "http://localhost:8080", HealthPort: 19514},
		srtInstallationResolver: resolver,
		srtLauncherFactory: func(srt.Installation, srt.Policy) (agent.RuntimeProcessLauncher, error) {
			return nil, wantErr
		},
	}
	_, err := d.prepareAnthropicSRTLaunchSnapshot(context.Background(), anthropicSRTLaunchInput{
		Provider: "codex", ExecutablePath: "/usr/bin/codex", Paths: paths,
	})
	if err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("snapshot error = %v, want launcher failure", err)
	}
	if resolver.calls != 1 {
		t.Fatalf("resolver calls = %d, want exactly one", resolver.calls)
	}
}

func TestPrepareAnthropicSRTLaunchSnapshotKimiRejectsUnprovedArtifactBeforeSRTResolution(t *testing.T) {
	kimiPath := filepath.Join(t.TempDir(), "provider-path-canary")
	if err := os.WriteFile(kimiPath, []byte("manifest-canary provider-output-canary"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KIMI_CODE_HOME", t.TempDir())
	resolver := &staticSRTInstallationResolver{installation: srt.Installation{Version: srt.SupportedVersion}}
	var logs bytes.Buffer
	d := &Daemon{
		cfg:                     Config{ServerBaseURL: "http://localhost:8080", HealthPort: 19514},
		logger:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		srtInstallationResolver: resolver,
		srtLauncherFactory: func(srt.Installation, srt.Policy) (agent.RuntimeProcessLauncher, error) {
			t.Fatal("SRT launcher must not be constructed for an unproved Kimi artifact")
			return nil, nil
		},
	}
	_, err := d.prepareAnthropicSRTLaunchSnapshot(context.Background(), anthropicSRTLaunchInput{
		Provider: "kimi", ExecutablePath: kimiPath, Paths: testAnthropicSRTPaths(t, "kimi"),
	})
	if err == nil || !strings.Contains(err.Error(), "stage=capability class=identity_rejected") {
		t.Fatalf("snapshot error = %v, want content-free Kimi capability classification", err)
	}
	diagnostics := err.Error() + "\n" + logs.String()
	for _, forbidden := range []string{"provider-path-canary", "manifest-canary", "provider-output-canary", kimiPath} {
		if strings.Contains(diagnostics, forbidden) {
			t.Fatalf("Kimi daemon setup diagnostic disclosed %q: %s", forbidden, diagnostics)
		}
	}
	if resolver.calls != 0 {
		t.Fatalf("SRT resolver calls = %d, want 0 before Kimi capability proof", resolver.calls)
	}
}

func TestPrepareAnthropicSRTLaunchSnapshotResolvesInstallationBeforeClaudePolicy(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture requires a POSIX host")
	}
	t.Setenv("HOME", t.TempDir())
	installationMarker := filepath.Join(t.TempDir(), "installation-resolved")
	claudePath := filepath.Join(t.TempDir(), "claude")
	script := fmt.Sprintf(`#!/bin/sh
if [ ! -f %q ]; then
  printf 'capability probe ran before SRT installation resolution\n' >&2
  exit 23
fi
printf '%%s\n' '--permission-mode bypassPermissions --settings --setting-sources --mcp-config --strict-mcp-config --bg --background'
`, installationMarker)
	if err := os.WriteFile(claudePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	resolver := &staticSRTInstallationResolver{
		installation: srt.Installation{Version: srt.SupportedVersion},
		onResolve: func() {
			if err := os.WriteFile(installationMarker, []byte("resolved"), 0o600); err != nil {
				t.Errorf("write installation marker: %v", err)
			}
		},
	}
	d := &Daemon{
		cfg:                     Config{ServerBaseURL: "http://localhost:8080", HealthPort: 19514},
		srtInstallationResolver: resolver,
		srtLauncherFactory: func(srt.Installation, srt.Policy) (agent.RuntimeProcessLauncher, error) {
			return &daemonTestExternalLauncher{RuntimeProcessLauncher: agent.NewDirectRuntimeProcessLauncher()}, nil
		},
	}
	_, err := d.prepareAnthropicSRTLaunchSnapshot(context.Background(), anthropicSRTLaunchInput{
		Provider:       "claude",
		ExecutablePath: claudePath,
		CLIVersion:     agent.ClaudeSRTVerifiedVersion,
		Paths:          testAnthropicSRTPaths(t, "claude"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 1 {
		t.Fatalf("resolver calls = %d, want 1", resolver.calls)
	}
}

func TestPrepareAnthropicSRTLaunchSnapshotSeedsClaudeFromAncestorHome(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture requires a POSIX host")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(`{"oauth":"shared"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	claudePath := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(claudePath, []byte("#!/bin/sh\nprintf '%s\\n' '--permission-mode bypassPermissions --settings --setting-sources --mcp-config --strict-mcp-config --bg --background'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	paths := testAnthropicSRTPathsWithIssueStorage(t, "claude", filepath.Join(home, ".multica", "issue-state"))
	resolver := &staticSRTInstallationResolver{installation: srt.Installation{Version: srt.SupportedVersion}}
	launcher := &daemonTestExternalLauncher{RuntimeProcessLauncher: agent.NewDirectRuntimeProcessLauncher()}
	d := &Daemon{
		cfg:                     Config{ServerBaseURL: "http://localhost:8080", HealthPort: 19514},
		srtInstallationResolver: resolver,
		srtLauncherFactory: func(srt.Installation, srt.Policy) (agent.RuntimeProcessLauncher, error) {
			return launcher, nil
		},
	}
	snapshot, err := d.prepareAnthropicSRTLaunchSnapshot(context.Background(), anthropicSRTLaunchInput{
		Provider: "claude", ExecutablePath: claudePath, CLIVersion: agent.ClaudeSRTVerifiedVersion, Paths: paths,
	})
	if err != nil {
		t.Fatal(err)
	}
	issueState, ok := paths.IssueStateDir()
	if !ok {
		t.Fatal("persistent Claude paths omitted issue state directory")
	}
	credentials, err := os.ReadFile(filepath.Join(issueState, ".credentials.json"))
	if err != nil || string(credentials) != `{"oauth":"shared"}` {
		t.Fatalf("seeded Claude credentials = %q, %v", credentials, err)
	}
	if snapshot.claudeRuntimePolicy == nil {
		t.Fatal("Claude snapshot omitted the verified external-SRT policy")
	}
	if len(launcher.specs) != 0 {
		t.Fatal("snapshot preparation launched Claude before task execution readiness")
	}
}

func TestPrepareAnthropicSRTLaunchSnapshotSanitizesGrokCapabilityFailure(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("shell fixture requires a POSIX host")
	}
	t.Setenv("GROK_HOME", filepath.Join(t.TempDir(), "missing-shared-grok-home"))
	grokPath := filepath.Join(t.TempDir(), "grok-probe-path-canary")
	if err := os.WriteFile(grokPath, []byte(`#!/bin/sh
if [ "$1" = "--version" ]; then
  printf '%s\n' 'grok probe-output-canary /private/provider/probe-path'
  exit 0
fi
printf '%s\n' 'Usage: grok agent stdio [OPTIONS]'
`), 0o755); err != nil {
		t.Fatal(err)
	}

	// The probe retains detailed diagnostics for its internal caller.
	_, rawErr := agent.ProbeGrokSRTCapability(context.Background(), grokPath, "0.2.118", filepath.Join(t.TempDir(), "internal-probe-home"))
	if rawErr == nil || !strings.Contains(rawErr.Error(), "probe-output-canary") {
		t.Fatalf("internal probe error = %v, want raw diagnostic retained", rawErr)
	}

	resolver := &staticSRTInstallationResolver{installation: srt.Installation{Version: srt.SupportedVersion}}
	d := &Daemon{
		cfg:                     Config{ServerBaseURL: "http://localhost:8080", HealthPort: 19514},
		srtInstallationResolver: resolver,
		srtLauncherFactory: func(srt.Installation, srt.Policy) (agent.RuntimeProcessLauncher, error) {
			return &daemonTestExternalLauncher{RuntimeProcessLauncher: agent.NewDirectRuntimeProcessLauncher()}, nil
		},
	}
	_, err := d.prepareAnthropicSRTLaunchSnapshot(context.Background(), anthropicSRTLaunchInput{
		Provider:       "grok",
		ExecutablePath: grokPath,
		CLIVersion:     "0.2.118",
		Paths:          testAnthropicSRTPaths(t, "grok"),
	})
	if err == nil || !strings.Contains(err.Error(), "grok external SRT "+agent.GrokExternalSRTStageCapabilityProbe+" failed") {
		t.Fatalf("snapshot error = %v, want content-free capability stage", err)
	}
	for _, forbidden := range []string{"probe-output-canary", "/private/provider/probe-path", "grok-probe-path-canary", grokPath} {
		if strings.Contains(err.Error(), forbidden) {
			t.Fatalf("snapshot error disclosed %q: %v", forbidden, err)
		}
	}
}

func testAnthropicSRTPaths(t *testing.T, provider string) tasksandbox.TaskPaths {
	t.Helper()
	return testAnthropicSRTPathsWithIssueStorage(t, provider, t.TempDir())
}

func testAnthropicSRTPathsWithIssueStorage(t *testing.T, provider, issueStorage string) tasksandbox.TaskPaths {
	t.Helper()
	root := t.TempDir()
	workDir := filepath.Join(root, "workdir")
	if err := os.Mkdir(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(issueStorage, 0o700); err != nil {
		t.Fatal(err)
	}
	paths, err := execenv.PrepareTaskSandboxPaths(execenv.TaskSandboxPathInput{
		RootDir: root, WorkDir: workDir, Provider: provider,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Profile: "default", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
		PersistIssueState: true, IssueStateStorageRoot: issueStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = execenv.CleanupTaskSandboxPaths(paths) })
	return paths
}

type daemonTestExternalLauncher struct {
	agent.RuntimeProcessLauncher

	mu    sync.Mutex
	specs []agent.RuntimeProcessSpec
}

func (l *daemonTestExternalLauncher) Prepare(ctx context.Context, spec agent.RuntimeProcessSpec) (agent.RuntimeProcess, error) {
	l.mu.Lock()
	l.specs = append(l.specs, spec)
	l.mu.Unlock()
	return l.RuntimeProcessLauncher.Prepare(ctx, spec)
}

func (*daemonTestExternalLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
func (*daemonTestExternalLauncher) EnforcesRuntimeExecutableIdentity() bool       { return true }
