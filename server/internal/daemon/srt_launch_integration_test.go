//go:build agentintegration

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/sandbox/srt"
)

// TestPrepareAnthropicSRTLaunchSnapshotKimiRealVariantsNoPrompt proves that
// both admitted Kimi distributions survive the real daemon snapshot boundary.
// It constructs the backend to exercise final policy revalidation, but never
// starts the runtime or sends a prompt.
func TestPrepareAnthropicSRTLaunchSnapshotKimiRealVariantsNoPrompt(t *testing.T) {
	if os.Getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" {
		t.Skip("set canonical MULTICA_RUN_REAL_AGENT_SMOKE=1 before enabling a real Kimi daemon snapshot probe")
	}
	if os.Getenv("MULTICA_RUN_REAL_KIMI_SRT_SMOKE") != "1" {
		t.Skip("set MULTICA_RUN_REAL_KIMI_SRT_SMOKE=1 with both explicit artifact paths")
	}

	nativeExecutable := os.Getenv("MULTICA_KIMI_SRT_NATIVE_EXECUTABLE")
	npmExecutable := os.Getenv("MULTICA_KIMI_SRT_NPM_EXECUTABLE")
	if nativeExecutable == "" || npmExecutable == "" {
		t.Fatal("both explicit Kimi native and npm executable paths are required")
	}
	nativeTarget, err := filepath.EvalSymlinks(nativeExecutable)
	if err != nil {
		t.Fatalf("resolve explicit Kimi native artifact: %v", err)
	}
	npmTarget, err := filepath.EvalSymlinks(npmExecutable)
	if err != nil {
		t.Fatalf("resolve explicit Kimi npm artifact: %v", err)
	}
	if nativeTarget == npmTarget {
		t.Fatal("Kimi daemon snapshot probe requires two distinct admitted artifacts")
	}

	tests := []struct {
		name       string
		executable string
	}{
		{name: "native", executable: nativeExecutable},
		{name: "npm", executable: npmExecutable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sharedHome := t.TempDir()
			if err := os.WriteFile(filepath.Join(sharedHome, "config.toml"), []byte("default_model = 'integration-canary'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("KIMI_CODE_HOME", sharedHome)
			paths := testAnthropicSRTPaths(t, "kimi")
			issueState, ok := paths.IssueStateDir()
			if !ok {
				t.Fatal("Kimi integration paths omitted persistent issue state")
			}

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
				Provider: "kimi", ExecutablePath: test.executable, Paths: paths,
				BaseEnvironment: map[string]string{repoCheckoutTokenEnv: "checkout-capability-canary"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.kimiRuntimePolicy == nil || snapshot.backendCLIVersion != "0.32.0" {
				t.Fatalf("Kimi snapshot omitted exact runtime policy: version=%q", snapshot.backendCLIVersion)
			}
			if snapshot.backendExecutablePath != test.executable {
				t.Fatalf("Kimi snapshot lost configured executable alias: got %q, want %q", snapshot.backendExecutablePath, test.executable)
			}
			if snapshot.environment["KIMI_CODE_HOME"] != issueState {
				t.Fatalf("Kimi snapshot state home = %q, want %q", snapshot.environment["KIMI_CODE_HOME"], issueState)
			}
			assertSnapshotCheckoutEnvironment(t, snapshot.environment)
			seededConfig, err := os.ReadFile(filepath.Join(issueState, "config.toml"))
			if err != nil || string(seededConfig) != "default_model = 'integration-canary'\n" {
				t.Fatalf("Kimi snapshot seeded config = %q, %v", seededConfig, err)
			}
			if _, err := agent.New("kimi", agent.Config{
				ExecutablePath:         snapshot.backendExecutablePath,
				CLIVersion:             snapshot.backendCLIVersion,
				Env:                    snapshot.environment,
				RuntimeProcessLauncher: snapshot.runtimeProcessLauncher,
				KimiSRTRuntimePolicy:   snapshot.kimiRuntimePolicy,
			}); err != nil {
				t.Fatalf("construct Kimi backend from daemon snapshot: %v", err)
			}
			if resolver.calls != 1 || len(launcher.specs) != 0 {
				t.Fatalf("Kimi no-prompt snapshot calls = resolver:%d launches:%d, want 1/0", resolver.calls, len(launcher.specs))
			}
		})
	}
}

// TestPrepareAnthropicSRTLaunchSnapshotClaudeRealNestedHomeNoPrompt combines
// the installed Claude capability probe with the descendant issue-state
// topology that originally failed. The source credential is synthetic and the
// runtime is never started.
func TestPrepareAnthropicSRTLaunchSnapshotClaudeRealNestedHomeNoPrompt(t *testing.T) {
	if os.Getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" {
		t.Skip("set canonical MULTICA_RUN_REAL_AGENT_SMOKE=1 before enabling a real Claude daemon snapshot probe")
	}
	if os.Getenv("MULTICA_RUN_REAL_CLAUDE_SRT_SMOKE") != "1" {
		t.Skip("set MULTICA_RUN_REAL_CLAUDE_SRT_SMOKE=1 with an explicit executable and version")
	}
	executable := os.Getenv("MULTICA_CLAUDE_SRT_EXECUTABLE")
	version := os.Getenv("MULTICA_CLAUDE_SRT_VERSION")
	if executable == "" || version == "" {
		t.Fatal("explicit Claude executable and version are required")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(`{"oauth":"integration-canary"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := testAnthropicSRTPathsWithIssueStorage(t, "claude", filepath.Join(home, ".multica", "issue-state"))
	issueState, ok := paths.IssueStateDir()
	if !ok {
		t.Fatal("Claude integration paths omitted persistent issue state")
	}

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
		Provider: "claude", ExecutablePath: executable, CLIVersion: version, Paths: paths,
	})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.claudeRuntimePolicy == nil {
		t.Fatal("Claude snapshot omitted exact external-SRT policy")
	}
	seededCredential, err := os.ReadFile(filepath.Join(issueState, ".credentials.json"))
	if err != nil || string(seededCredential) != `{"oauth":"integration-canary"}` {
		t.Fatalf("Claude snapshot seeded credential = %q, %v", seededCredential, err)
	}
	if resolver.calls != 1 || len(launcher.specs) != 0 {
		t.Fatalf("Claude no-prompt snapshot calls = resolver:%d launches:%d, want 1/0", resolver.calls, len(launcher.specs))
	}
}
