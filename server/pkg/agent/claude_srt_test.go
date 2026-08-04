package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestClaudeSRTLaunchOwnsArgsEnvironmentAndImmutableMCP(t *testing.T) {
	fake := writeClaudeSRTProbeExecutable(t, claudeSRTFakeHelp)
	policy, err := ProbeClaudeSRTCapability(context.Background(), fake, ClaudeSRTVerifiedVersion)
	if err != nil {
		t.Fatal(err)
	}
	process := &captureRuntimeProcess{startErr: errors.New("capture selected SRT launch")}
	launcher := &captureRuntimeProcessLauncher{process: process}
	selection, err := SelectExternalSandboxRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	managedEnv := claudeSRTTestEnvironment(t)
	backend, err := New("claude", Config{
		ExecutablePath:         fake,
		CLIVersion:             ClaudeSRTVerifiedVersion,
		Env:                    managedEnv,
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		ClaudeSRTPolicy:        policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	controlDir := t.TempDir()
	settingsPath := filepath.Join(controlDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(controlDir, "mcp.json")
	opts := ExecOptions{
		Cwd:                 t.TempDir(),
		Timeout:             time.Second,
		McpConfig:           json.RawMessage(`{"mcpServers":{}}`),
		ClaudeSettingsPath:  settingsPath,
		ClaudeMCPConfigPath: mcpPath,
	}
	_, err = backend.Execute(context.Background(), "prompt-must-not-be-submitted", opts)
	if err == nil || !strings.Contains(err.Error(), "capture selected SRT launch") {
		t.Fatalf("Execute() error = %v", err)
	}
	specs := launcher.specsSnapshot()
	if len(specs) != 1 {
		t.Fatalf("launcher captured %d specs, want 1", len(specs))
	}
	spec := specs[0]
	if spec.Executable != policy.executablePath {
		t.Fatalf("Executable = %q, want probed %q", spec.Executable, policy.executablePath)
	}
	if countArgPair(spec.Args, "--permission-mode", "bypassPermissions") != 1 {
		t.Fatalf("argv does not contain exactly one daemon bypass mode: %#v", spec.Args)
	}
	if countArgPair(spec.Args, "--settings", settingsPath) != 1 || countArgPair(spec.Args, "--setting-sources", "") != 1 {
		t.Fatalf("argv does not pin immutable settings ownership: %#v", spec.Args)
	}
	if countArgPair(spec.Args, "--mcp-config", mcpPath) != 1 || countArg(spec.Args, "--strict-mcp-config") != 1 {
		t.Fatalf("argv does not pin managed MCP ownership: %#v", spec.Args)
	}
	for key, value := range managedEnv {
		if !envHasExact(spec.Env, key, value) {
			t.Fatalf("selected launch env omitted %s=%q", key, value)
		}
	}
	mcpData, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(mcpData) != string(opts.McpConfig) {
		t.Fatalf("managed MCP snapshot = %s, want %s", mcpData, opts.McpConfig)
	}
	mcpInfo, err := os.Stat(mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := mcpInfo.Mode().Perm(); got != 0o400 {
		t.Fatalf("managed MCP mode = %#o, want 0400", got)
	}
	if !process.finished {
		t.Fatal("selected process was not finished after Start failure")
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
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "native sandbox") {
			t.Fatalf("Execute() error = %v", err)
		}
		if len(launcher.specsSnapshot()) != 0 {
			t.Fatal("native-sandbox settings reached launcher")
		}
	})

	t.Run("MCP destination already exists", func(t *testing.T) {
		backend, launcher, opts := newClaudeSRTValidationFixture(t)
		opts.McpConfig = json.RawMessage(`{"mcpServers":{}}`)
		opts.ClaudeMCPConfigPath = filepath.Join(filepath.Dir(opts.ClaudeSettingsPath), "mcp.json")
		if err := os.WriteFile(opts.ClaudeMCPConfigPath, []byte(`{"tampered":true}`), 0o400); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Execute(context.Background(), "prompt", opts); err == nil || !strings.Contains(err.Error(), "create managed Claude MCP config") {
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
		selection, err := SelectExternalSandboxRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
		if err == nil || !strings.Contains(err.Error(), "cannot be selected") {
			t.Fatalf("direct external selection error = %v", err)
		}
		selection, err = SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
		if err != nil {
			t.Fatal(err)
		}
		settingsPath := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(settingsPath, []byte(`{}`), 0o400); err != nil {
			t.Fatal(err)
		}
		backend, err := New("claude", Config{
			ExecutablePath: fake, CLIVersion: ClaudeSRTVerifiedVersion,
			Env: claudeSRTTestEnvironment(t), Logger: slog.Default(),
			RuntimeProcessLauncher: selection, ClaudeSRTPolicy: policy,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = backend.Execute(context.Background(), "prompt", ExecOptions{ClaudeSettingsPath: settingsPath})
		if err == nil || !strings.Contains(err.Error(), "non-direct") {
			t.Fatalf("Execute() error = %v", err)
		}
	})
}

func newClaudeSRTValidationFixture(t *testing.T) (Backend, *captureRuntimeProcessLauncher, ExecOptions) {
	t.Helper()
	fake := writeClaudeSRTProbeExecutable(t, claudeSRTFakeHelp)
	policy, err := ProbeClaudeSRTCapability(context.Background(), fake, ClaudeSRTVerifiedVersion)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{startErr: errors.New("stop")}}
	selection, err := SelectExternalSandboxRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("claude", Config{
		ExecutablePath: fake, CLIVersion: ClaudeSRTVerifiedVersion,
		Env: claudeSRTTestEnvironment(t), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection, ClaudeSRTPolicy: policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
		t.Fatal(err)
	}
	return backend, launcher, ExecOptions{Cwd: t.TempDir(), Timeout: time.Second, ClaudeSettingsPath: settingsPath}
}

func claudeSRTTestEnvironment(t *testing.T) map[string]string {
	t.Helper()
	root := t.TempDir()
	return map[string]string{
		"HOME":                      filepath.Join(root, "home"),
		"XDG_CACHE_HOME":            filepath.Join(root, "home", ".cache"),
		"XDG_CONFIG_HOME":           filepath.Join(root, "home", ".config"),
		"XDG_DATA_HOME":             filepath.Join(root, "home", ".local", "share"),
		"XDG_STATE_HOME":            filepath.Join(root, "home", ".local", "state"),
		"XDG_RUNTIME_DIR":           filepath.Join(root, "tmp"),
		"TMPDIR":                    filepath.Join(root, "tmp"),
		"TMP":                       filepath.Join(root, "tmp"),
		"TEMP":                      filepath.Join(root, "tmp"),
		"CLAUDE_CODE_TMPDIR":        filepath.Join(root, "tmp"),
		"CLAUDE_CONFIG_DIR":         filepath.Join(root, "state"),
		"IS_SANDBOX":                "1",
		"CLAUDE_CODE_FORCE_SANDBOX": "0",
	}
}

func writeClaudeSRTProbeExecutable(t *testing.T, help string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\nif [ \"$1\" = \"--help\" ]; then\ncat <<'EOF'\n" + help + "EOF\nexit 0\nfi\nexit 0\n"
	writeTestExecutable(t, path, []byte(script))
	return path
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
