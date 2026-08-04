package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

const claudeSRTFakeHelp = `Usage: claude [options]
  --permission-mode <mode> choices: bypassPermissions
  --settings <file-or-json>
  --setting-sources <sources>
  --mcp-config <configs...>
  --strict-mcp-config
  --bg, --background
`

func TestProbeClaudeSRTCapabilityPinsSupportedGenerationAndCommandSurface(t *testing.T) {
	fake := writeClaudeSRTProbeExecutable(t, claudeSRTFakeHelp)
	policy, err := ProbeClaudeSRTCapability(context.Background(), fake, "2.1.212 (Claude Code)")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(fake)
	if err != nil {
		t.Fatal(err)
	}
	if policy.executablePath != resolved || policy.cliVersion != "2.1.212 (Claude Code)" {
		t.Fatalf("policy = %#v, want resolved executable and exact observed version", policy)
	}

	for _, version := range []string{"2.1.211", "2.1.213", "3.0.0", "unknown"} {
		if _, err := ProbeClaudeSRTCapability(context.Background(), fake, version); err == nil {
			t.Fatalf("ProbeClaudeSRTCapability(%q) unexpectedly succeeded", version)
		}
	}
	missing := writeClaudeSRTProbeExecutable(t, strings.ReplaceAll(claudeSRTFakeHelp, "--setting-sources <sources>\n", ""))
	if _, err := ProbeClaudeSRTCapability(context.Background(), missing, ClaudeSRTVerifiedVersion); err == nil || !strings.Contains(err.Error(), "--setting-sources") {
		t.Fatalf("missing capability error = %v", err)
	}
}

func TestClaudeSRTEffectivePolicyEvidenceRejectsManagedOverrides(t *testing.T) {
	accepted := []byte(`{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}` + "\n")
	cleanDebug := []byte("2026-08-04T00:00:00Z [DEBUG] MDM settings load completed in 0ms\n")
	if err := validateClaudeSRTEffectivePolicyEvidence(accepted, cleanDebug); err != nil {
		t.Fatalf("clean effective evidence rejected: %v", err)
	}

	tests := []struct {
		name   string
		output []byte
		debug  []byte
		want   string
	}{
		{
			name:   "bypass blocked",
			output: []byte(`{"type":"control_response","response":{"subtype":"error","request_id":"multica-srt-policy","error":"Cannot set permission mode to bypassPermissions because it is disabled by settings or configuration"}}` + "\n"),
			debug:  cleanDebug,
			want:   "bypassPermissions",
		},
		{name: "MDM", output: accepted, debug: append(append([]byte(nil), cleanDebug...), []byte("MDM settings found: sandbox\n")...), want: "MDM"},
		{name: "remote", output: accepted, debug: append(append([]byte(nil), cleanDebug...), []byte("Remote settings: Applied new settings successfully\n")...), want: "remote managed"},
		{name: "policy helper", output: accepted, debug: append(append([]byte(nil), cleanDebug...), []byte("policyHelper applied (keys: sandbox)\n")...), want: "policyHelper"},
		{name: "missing MDM census", output: accepted, debug: nil, want: "MDM census"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateClaudeSRTEffectivePolicyEvidence(test.output, test.debug)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("evidence error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestClaudeSRTEffectivePolicyFailureDoesNotDiscloseRuntimeResponse(t *testing.T) {
	t.Parallel()

	const canary = "prompt=do-not-disclose token=tok_canary https://example.test/api?secret=query_canary /arbitrary/private/canary.txt"
	output := []byte(`{"type":"control_response","response":{"subtype":"error","request_id":"multica-srt-policy","error":` + strconv.Quote(canary) + `}}` + "\n")
	err := validateClaudeSRTEffectivePolicyEvidence(output, nil)
	if err == nil || !strings.Contains(err.Error(), "details suppressed") {
		t.Fatalf("evidence error = %v, want stable suppressed failure", err)
	}
	for _, disclosed := range []string{"do-not-disclose", "tok_canary", "query_canary", "/arbitrary/private/canary.txt"} {
		if strings.Contains(err.Error(), disclosed) {
			t.Errorf("evidence error disclosed %q: %q", disclosed, err)
		}
	}
}

func TestVerifyClaudeSRTEffectivePolicyUsesRuntimeControlProtocol(t *testing.T) {
	fake := writeClaudeSRTEffectiveProbeExecutable(t)
	tempDir := t.TempDir()
	args := []string{"-p", "--permission-mode", "bypassPermissions"}
	env := append(os.Environ(), "MULTICA_CLAUDE_SRT_TEST_POLICY=clean")
	if err := verifyClaudeSRTEffectivePolicy(context.Background(), NewDirectRuntimeProcessLauncher(), fake, nil, t.TempDir(), env, args, tempDir); err != nil {
		t.Fatalf("effective policy probe rejected clean runtime: %v", err)
	}

	env = append(os.Environ(), "MULTICA_CLAUDE_SRT_TEST_POLICY=managed")
	err := verifyClaudeSRTEffectivePolicy(context.Background(), NewDirectRuntimeProcessLauncher(), fake, nil, t.TempDir(), env, args, tempDir)
	if err == nil || !strings.Contains(err.Error(), "MDM settings") {
		t.Fatalf("managed effective policy error = %v", err)
	}
}

func TestVerifyClaudeSRTEffectivePolicyTimeoutTerminatesAndFinishesProbe(t *testing.T) {
	for _, test := range []struct {
		name   string
		output string
	}{
		{name: "holds stdout open"},
		{name: "responds then refuses to exit", output: `{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}` + "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			process := newHangingClaudeSRTProbeProcess(test.output)
			launcher := &captureRuntimeProcessLauncher{process: process}
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			started := time.Now()
			err := verifyClaudeSRTEffectivePolicy(
				ctx,
				launcher,
				"claude",
				nil,
				t.TempDir(),
				nil,
				nil,
				t.TempDir(),
			)
			if err == nil || !strings.Contains(err.Error(), "timed out") {
				t.Fatalf("timeout error = %v", err)
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("probe returned after %s, want bounded timeout", elapsed)
			}
			waits, terminates, finishes := process.calls()
			if waits != 1 || terminates != 1 || finishes != 1 {
				t.Fatalf("lifecycle calls = wait:%d terminate:%d finish:%d, want 1/1/1", waits, terminates, finishes)
			}
		})
	}
}

func TestClaudeSRTManagedSettingsFileCensusFailsClosed(t *testing.T) {
	root := t.TempDir()
	managedFile := filepath.Join(root, "managed-settings.json")
	managedFragments := filepath.Join(root, "managed-settings.d")
	if err := validateClaudeSRTManagedSettingsFiles([]string{managedFile, managedFragments}); err != nil {
		t.Fatalf("absent managed settings rejected: %v", err)
	}
	if err := os.WriteFile(managedFile, []byte(`{"sandbox":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateClaudeSRTManagedSettingsFiles([]string{managedFile, managedFragments}); err == nil || !strings.Contains(err.Error(), "managed settings") {
		t.Fatalf("managed file error = %v", err)
	}
	if err := os.Remove(managedFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(managedFragments, 0o700); err != nil {
		t.Fatal(err)
	}
	fragment := filepath.Join(managedFragments, "policy.json")
	if err := os.WriteFile(fragment, []byte(`{"permissions":{"disableBypassPermissionsMode":"disable"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateClaudeSRTManagedSettingsFiles([]string{managedFile, managedFragments}); err == nil || !strings.Contains(err.Error(), "managed settings") {
		t.Fatalf("managed fragment error = %v", err)
	}
}

func TestClaudeSRTTaskStateBindsMaterializedPathsAndFileIdentity(t *testing.T) {
	paths := newClaudeSRTTestTaskPaths(t)
	settingsPath := filepath.Join(paths.ControlDir(), "claude-srt-settings.json")
	mcpPath := filepath.Join(paths.ControlDir(), "claude-srt-mcp.json")
	if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
		t.Fatal(err)
	}
	state, err := NewClaudeSRTTaskState(paths, paths.TaskStateDir(), settingsPath, mcpPath)
	if err != nil {
		t.Fatalf("NewClaudeSRTTaskState() error = %v", err)
	}
	if err := state.validate(paths.WorkDir(), claudeSRTEnvironmentForPaths(paths, paths.TaskStateDir()), settingsPath, mcpPath); err != nil {
		t.Fatalf("valid task state rejected: %v", err)
	}

	t.Run("mismatched control path", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(other, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
			t.Fatal(err)
		}
		if _, err := NewClaudeSRTTaskState(paths, paths.TaskStateDir(), other, mcpPath); err == nil {
			t.Fatalf("mismatched path error = %v", err)
		}
	})

	t.Run("writable settings", func(t *testing.T) {
		writablePaths := newClaudeSRTTestTaskPaths(t)
		writableSettings := filepath.Join(writablePaths.ControlDir(), ClaudeSRTSettingsFilename)
		if err := os.WriteFile(writableSettings, []byte(`{"sandbox":{"enabled":false}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := NewClaudeSRTTaskState(
			writablePaths,
			writablePaths.TaskStateDir(),
			writableSettings,
			filepath.Join(writablePaths.ControlDir(), ClaudeSRTMCPFilename),
		)
		if err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("writable settings error = %v", err)
		}
	})

	t.Run("environment outside TaskPaths", func(t *testing.T) {
		env := claudeSRTEnvironmentForPaths(paths, paths.TaskStateDir())
		env["HOME"] = t.TempDir()
		if err := state.validate(paths.WorkDir(), env, settingsPath, mcpPath); err == nil || !strings.Contains(err.Error(), "task-state snapshot") {
			t.Fatalf("mismatched environment error = %v", err)
		}
	})

	t.Run("symlink parent", func(t *testing.T) {
		link := filepath.Join(filepath.Dir(paths.ControlDir()), "control-link")
		if err := os.Symlink(paths.ControlDir(), link); err != nil {
			t.Fatal(err)
		}
		linkedSettings := filepath.Join(link, filepath.Base(settingsPath))
		if _, err := NewClaudeSRTTaskState(paths, paths.TaskStateDir(), linkedSettings, mcpPath); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink-parent error = %v", err)
		}
	})

	t.Run("replaced settings identity", func(t *testing.T) {
		if err := os.Chmod(settingsPath, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(settingsPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
			t.Fatal(err)
		}
		err := state.validate(paths.WorkDir(), claudeSRTEnvironmentForPaths(paths, paths.TaskStateDir()), settingsPath, mcpPath)
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("replaced settings error = %v", err)
		}
	})
}

func newClaudeSRTTestTaskPaths(t *testing.T) sandbox.TaskPaths {
	t.Helper()
	root := t.TempDir()
	input := sandbox.TaskPathInput{
		WorkDir:      filepath.Join(root, "work"),
		TaskHome:     filepath.Join(root, "home"),
		TaskTemp:     filepath.Join(root, "temp"),
		ControlDir:   filepath.Join(root, "control"),
		TaskStateDir: filepath.Join(root, "state"),
	}
	for _, path := range []string{input.WorkDir, input.TaskHome, input.TaskTemp, input.ControlDir, input.TaskStateDir} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := sandbox.NewTaskPaths(input)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func claudeSRTEnvironmentForPaths(paths sandbox.TaskPaths, configDir string) map[string]string {
	home := paths.TaskHome()
	return map[string]string{
		"HOME":                      home,
		"XDG_CACHE_HOME":            filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME":           filepath.Join(home, ".config"),
		"XDG_DATA_HOME":             filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":            filepath.Join(home, ".local", "state"),
		"XDG_RUNTIME_DIR":           paths.TaskTemp(),
		"TMPDIR":                    paths.TaskTemp(),
		"TMP":                       paths.TaskTemp(),
		"TEMP":                      paths.TaskTemp(),
		"CLAUDE_CODE_TMPDIR":        paths.TaskTemp(),
		"CLAUDE_CONFIG_DIR":         configDir,
		"IS_SANDBOX":                "1",
		"CLAUDE_CODE_FORCE_SANDBOX": "0",
	}
}

func writeClaudeSRTEffectiveProbeExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
debug_file=""
previous=""
for argument in "$@"; do
  if [ "$previous" = "--debug-file" ]; then debug_file="$argument"; fi
  previous="$argument"
done
IFS= read -r request
if [ "$MULTICA_CLAUDE_SRT_TEST_POLICY" = "managed" ]; then
  printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}'
  printf '%s\n' 'MDM settings load completed in 0ms' 'MDM settings found: sandbox' > "$debug_file"
else
  printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}'
  printf '%s\n' 'MDM settings load completed in 0ms' > "$debug_file"
fi
`
	writeTestExecutable(t, path, []byte(script))
	return path
}

func TestClaudeSRTLaunchOwnsArgsEnvironmentAndImmutableMCP(t *testing.T) {
	t.Setenv("CLAUDE_CODE_MANAGED_SETTINGS_PATH", filepath.Join(t.TempDir(), "ambient-managed-settings.json"))
	backend, launcher, opts := newClaudeSRTValidationFixture(t)
	opts.McpConfig = json.RawMessage(`{"mcpServers":{}}`)
	_, err := backend.Execute(context.Background(), "prompt-must-not-be-submitted", opts)
	if err == nil || !strings.Contains(err.Error(), "capture selected SRT launch") {
		t.Fatalf("Execute() error = %v", err)
	}
	specs := launcher.specsSnapshot()
	if len(specs) != 1 {
		t.Fatalf("launcher captured %d specs, want 1", len(specs))
	}
	spec := specs[0]
	policy := backend.(*claudeBackend).cfg.ClaudeSRTPolicy
	if spec.Executable != policy.executablePath || spec.ExecutableIdentity == nil {
		t.Fatalf("Executable identity = %q / %#v, want probed target", spec.Executable, spec.ExecutableIdentity)
	}
	if countArgPair(spec.Args, "--permission-mode", "bypassPermissions") != 1 {
		t.Fatalf("argv does not contain exactly one daemon bypass mode: %#v", spec.Args)
	}
	if countArgPair(spec.Args, "--settings", opts.ClaudeSettingsPath) != 1 || countArgPair(spec.Args, "--setting-sources", "") != 1 {
		t.Fatalf("argv does not pin immutable settings ownership: %#v", spec.Args)
	}
	if countArgPair(spec.Args, "--mcp-config", opts.ClaudeMCPConfigPath) != 1 || countArg(spec.Args, "--strict-mcp-config") != 1 {
		t.Fatalf("argv does not pin managed MCP ownership: %#v", spec.Args)
	}
	for key, value := range backend.(*claudeBackend).cfg.Env {
		if !envHasExact(spec.Env, key, value) {
			t.Fatalf("selected launch env omitted %s=%q", key, value)
		}
	}
	if envHasName(spec.Env, "CLAUDE_CODE_MANAGED_SETTINGS_PATH") {
		t.Fatal("selected launch retained ambient managed-settings override")
	}
	mcpData, err := os.ReadFile(opts.ClaudeMCPConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(mcpData) != string(opts.McpConfig) {
		t.Fatalf("managed MCP snapshot = %s, want %s", mcpData, opts.McpConfig)
	}
	mcpInfo, err := os.Stat(opts.ClaudeMCPConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := mcpInfo.Mode().Perm(); got != 0o400 {
		t.Fatalf("managed MCP mode = %#o, want 0400", got)
	}
	if !launcher.process.(*captureRuntimeProcess).finished {
		t.Fatal("selected process was not finished after Start failure")
	}
	launcher.probeMu.Lock()
	probeRun := launcher.probeRun
	launcher.probeMu.Unlock()
	if probeRun != 1 {
		t.Fatalf("effective-policy probe launcher calls = %d, want 1", probeRun)
	}
}

func TestClaudeSRTRejectsCompetingArgsBeforeLauncher(t *testing.T) {
	for _, flag := range []string{
		"--permission-mode", "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions",
		"--settings", "--setting-sources", "--mcp-config", "--strict-mcp-config",
		"--bg", "--background", "--bare", "--safe-mode", "--sandbox", "--no-sandbox",
		"--remote-control", "--tmux", "--worktree",
	} {
		t.Run(strings.TrimPrefix(flag, "--"), func(t *testing.T) {
			backend, launcher, opts := newClaudeSRTValidationFixture(t)
			opts.CustomArgs = []string{flag + "=attacker"}
			if flag == "--bg" || flag == "--background" || flag == "--bare" || flag == "--safe-mode" || flag == "--no-sandbox" {
				opts.CustomArgs = []string{flag}
			}
			if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), flag) {
				t.Fatalf("Execute() error = %v, want rejection for %s", err, flag)
			}
			if got := len(launcher.specsSnapshot()); got != 0 {
				t.Fatalf("launcher prepared %d processes after rejected argument", got)
			}
		})
	}

	backend, launcher, opts := newClaudeSRTValidationFixture(t)
	opts.ExtraArgs = []string{"--background"}
	if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "fixed argument") {
		t.Fatalf("fixed argument error = %v", err)
	}
	if len(launcher.specsSnapshot()) != 0 {
		t.Fatal("fixed background argument reached launcher")
	}
}

func TestClaudeSRTFailsClosedBeforePrompt(t *testing.T) {
	t.Run("effective managed permission override", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		backend.(*claudeBackend).cfg.Env["MULTICA_CLAUDE_SRT_TEST_POLICY"] = "blocked"
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "bypassPermissions") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("managed permission override reached task launcher")
		}
		launcher.probeMu.Lock()
		probeRun := launcher.probeRun
		launcher.probeMu.Unlock()
		if probeRun != 1 {
			t.Fatalf("effective-policy probe launcher calls = %d, want 1", probeRun)
		}
	})

	t.Run("task policy binding mismatch", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		launcher.binding.ControlDir = t.TempDir()
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("mismatched task policy reached launcher")
		}
	})

	t.Run("managed environment", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		delete(backend.(*claudeBackend).cfg.Env, "CLAUDE_CONFIG_DIR")
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("invalid managed environment reached launcher")
		}
	})

	t.Run("managed policy environment override", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		backend.(*claudeBackend).cfg.Env["CLAUDE_CODE_REMOTE_SETTINGS_PATH"] = filepath.Join(t.TempDir(), "remote-settings.json")
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "CLAUDE_CODE_REMOTE_SETTINGS_PATH") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("managed-policy environment override reached launcher")
		}
	})

	t.Run("executable drift", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		path := backend.(*claudeBackend).cfg.ClaudeSRTPolicy.executablePath
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "changed after capability probe") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("drifted executable reached launcher")
		}
	})

	t.Run("native sandbox settings", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		if err := os.Chmod(opts.ClaudeSettingsPath, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(opts.ClaudeSettingsPath, []byte(`{"sandbox":{"enabled":true}}`), 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(opts.ClaudeSettingsPath, 0o400); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "settings content changed") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("native-sandbox settings reached launcher")
		}
	})

	t.Run("MCP destination already exists", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		opts.McpConfig = json.RawMessage(`{"mcpServers":{}}`)
		if err := os.WriteFile(opts.ClaudeMCPConfigPath, []byte(`{"tampered":true}`), 0o400); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("pre-existing MCP destination reached launcher")
		}
	})

	t.Run("direct launcher", func(t *testing.T) {
		fake := writeClaudeSRTProbeExecutable(t, claudeSRTFakeHelp)
		policy, err := ProbeClaudeSRTCapability(context.Background(), fake, ClaudeSRTVerifiedVersion)
		if err != nil {
			t.Fatal(err)
		}
		selection, err := SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
		if err != nil {
			t.Fatal(err)
		}
		paths := newClaudeSRTTestTaskPaths(t)
		settingsPath := filepath.Join(paths.ControlDir(), ClaudeSRTSettingsFilename)
		if err := os.WriteFile(settingsPath, []byte(`{}`), 0o400); err != nil {
			t.Fatal(err)
		}
		mcpPath := filepath.Join(paths.ControlDir(), ClaudeSRTMCPFilename)
		state, stateErr := NewClaudeSRTTaskState(paths, paths.TaskStateDir(), settingsPath, mcpPath)
		if stateErr == nil {
			t.Fatal("invalid native-sandbox settings unexpectedly produced task state")
		}
		if err := os.Chmod(settingsPath, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(settingsPath, 0o400); err != nil {
			t.Fatal(err)
		}
		state, err = NewClaudeSRTTaskState(paths, paths.TaskStateDir(), settingsPath, mcpPath)
		if err != nil {
			t.Fatal(err)
		}
		backend, err := New("claude", Config{
			ExecutablePath: fake, CLIVersion: ClaudeSRTVerifiedVersion,
			Env: claudeSRTEnvironmentForPaths(paths, paths.TaskStateDir()), Logger: slog.Default(),
			RuntimeProcessLauncher: selection, ClaudeSRTPolicy: policy,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = backend.Execute(context.Background(), "prompt", ExecOptions{
			Cwd: paths.WorkDir(), ClaudeSettingsPath: settingsPath,
			ClaudeMCPConfigPath: mcpPath, ClaudeSRTTaskState: state,
		})
		if err == nil || !strings.Contains(err.Error(), "ExternalSandboxRuntimeProcessLauncher") {
			t.Fatalf("Execute() error = %v", err)
		}
	})
}

func newClaudeSRTValidationFixture(t *testing.T) (Backend, *claudeSRTCaptureLauncher, ExecOptions) {
	t.Helper()
	fake := writeClaudeSRTProbeExecutable(t, claudeSRTFakeHelp)
	policy, err := ProbeClaudeSRTCapability(context.Background(), fake, ClaudeSRTVerifiedVersion)
	if err != nil {
		t.Fatal(err)
	}
	paths := newClaudeSRTTestTaskPaths(t)
	launcher := &claudeSRTCaptureLauncher{
		captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{startErr: errors.New("capture selected SRT launch")}},
		binding:                       ExternalSandboxRuntimeBinding{WorkDir: paths.WorkDir(), ControlDir: paths.ControlDir()},
	}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("claude", Config{
		ExecutablePath: fake, CLIVersion: ClaudeSRTVerifiedVersion,
		Env: claudeSRTEnvironmentForPaths(paths, paths.TaskStateDir()), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection, ClaudeSRTPolicy: policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(paths.ControlDir(), ClaudeSRTSettingsFilename)
	if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(paths.ControlDir(), ClaudeSRTMCPFilename)
	state, err := NewClaudeSRTTaskState(paths, paths.TaskStateDir(), settingsPath, mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	return backend, launcher, ExecOptions{
		Cwd: paths.WorkDir(), Timeout: time.Second,
		ClaudeSettingsPath: settingsPath, ClaudeMCPConfigPath: mcpPath,
		ClaudeSRTTaskState: state,
	}
}

func writeClaudeSRTProbeExecutable(t *testing.T, help string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\nif [ \"$1\" = \"--help\" ]; then\ncat <<'EOF'\n" + help + `EOF
exit 0
fi
debug_file=""
previous=""
for argument in "$@"; do
  if [ "$previous" = "--debug-file" ]; then debug_file="$argument"; fi
  previous="$argument"
done
if [ -n "$debug_file" ]; then
  IFS= read -r request
  if [ "$MULTICA_CLAUDE_SRT_TEST_POLICY" = "blocked" ]; then
    printf '%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"multica-srt-policy","error":"Cannot set permission mode to bypassPermissions because it is disabled by settings or configuration"}}'
  else
    printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}'
  fi
  printf '%s\n' 'MDM settings load completed in 0ms' > "$debug_file"
  exit 0
fi
exit 0
`
	writeTestExecutable(t, path, []byte(script))
	return path
}

type claudeSRTCaptureLauncher struct {
	*captureRuntimeProcessLauncher
	binding  ExternalSandboxRuntimeBinding
	probeMu  sync.Mutex
	probeRun int
}

type hangingClaudeSRTProbeProcess struct {
	stdoutReader *io.PipeReader
	stdoutWriter *io.PipeWriter
	output       string
	done         chan struct{}
	stopOnce     sync.Once

	mu         sync.Mutex
	waits      int
	terminates int
	finishes   int
}

func newHangingClaudeSRTProbeProcess(output string) *hangingClaudeSRTProbeProcess {
	reader, writer := io.Pipe()
	return &hangingClaudeSRTProbeProcess{
		stdoutReader: reader,
		stdoutWriter: writer,
		output:       output,
		done:         make(chan struct{}),
	}
}

func (p *hangingClaudeSRTProbeProcess) StdinPipe() (io.WriteCloser, error) {
	return nopWriteCloser{Writer: io.Discard}, nil
}

func (p *hangingClaudeSRTProbeProcess) StdoutPipe() (io.ReadCloser, error) {
	return p.stdoutReader, nil
}

func (p *hangingClaudeSRTProbeProcess) StderrPipe() (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (p *hangingClaudeSRTProbeProcess) SetStderr(io.Writer) error { return nil }

func (p *hangingClaudeSRTProbeProcess) Start(context.Context) error {
	if p.output != "" {
		go func() {
			_, _ = io.WriteString(p.stdoutWriter, p.output)
		}()
	}
	return nil
}

func (p *hangingClaudeSRTProbeProcess) Wait() error {
	p.mu.Lock()
	p.waits++
	p.mu.Unlock()
	<-p.done
	return nil
}

func (*hangingClaudeSRTProbeProcess) PID() int { return 1 }

func (p *hangingClaudeSRTProbeProcess) Terminate(context.Context) error {
	p.mu.Lock()
	p.terminates++
	p.mu.Unlock()
	p.stop()
	return nil
}

func (p *hangingClaudeSRTProbeProcess) Finish() error {
	p.mu.Lock()
	p.finishes++
	p.mu.Unlock()
	p.stop()
	return nil
}

func (p *hangingClaudeSRTProbeProcess) stop() {
	p.stopOnce.Do(func() {
		_ = p.stdoutWriter.Close()
		close(p.done)
	})
}

func (p *hangingClaudeSRTProbeProcess) calls() (waits, terminates, finishes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waits, p.terminates, p.finishes
}

func (l *claudeSRTCaptureLauncher) Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error) {
	if countArg(spec.Args, "--debug-file") == 1 {
		l.probeMu.Lock()
		l.probeRun++
		l.probeMu.Unlock()
		return NewDirectRuntimeProcessLauncher().Prepare(ctx, spec)
	}
	return l.captureRuntimeProcessLauncher.Prepare(ctx, spec)
}

func (*claudeSRTCaptureLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
func (*claudeSRTCaptureLauncher) EnforcesRuntimeExecutableIdentity() bool       { return true }
func (l *claudeSRTCaptureLauncher) ExternalSandboxRuntimeBinding() ExternalSandboxRuntimeBinding {
	return l.binding
}

func countArg(args []string, want string) int {
	count := 0
	for _, arg := range args {
		if arg == want {
			count++
		}
	}
	return count
}

func countArgPair(args []string, flag, value string) int {
	count := 0
	for index := 0; index+1 < len(args); index++ {
		if args[index] == flag && args[index+1] == value {
			count++
		}
	}
	return count
}

func envHasExact(env []string, key, value string) bool {
	prefix := key + "="
	for index := len(env) - 1; index >= 0; index-- {
		if strings.HasPrefix(env[index], prefix) {
			return env[index][len(prefix):] == value
		}
	}
	return false
}

func envHasName(env []string, key string) bool {
	prefix := strings.ToUpper(key) + "="
	for _, entry := range env {
		if strings.HasPrefix(strings.ToUpper(entry), prefix) {
			return true
		}
	}
	return false
}
