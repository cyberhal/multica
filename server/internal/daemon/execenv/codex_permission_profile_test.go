package execenv

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type codexPermissionProfileFixture struct {
	input CodexPermissionProfileConfigInput
}

func newCodexPermissionProfileFixture(t *testing.T, shared string) codexPermissionProfileFixture {
	t.Helper()
	envRoot := t.TempDir()
	workDir := filepath.Join(envRoot, "workdir")
	codexHome := filepath.Join(envRoot, "codex-home")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	taskHome, taskTemp, err := PrepareCodexPermissionProfilePaths(envRoot, "", testLogger())
	if err != nil {
		t.Fatalf("prepare permission-profile roots: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(taskTemp) })
	sharedPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(sharedPath, []byte(shared), 0o600); err != nil {
		t.Fatal(err)
	}
	return codexPermissionProfileFixture{input: CodexPermissionProfileConfigInput{
		SharedConfigPath:            sharedPath,
		ConfigPath:                  filepath.Join(codexHome, "config.toml"),
		WorkDir:                     workDir,
		TaskHome:                    taskHome,
		TaskTempDir:                 taskTemp,
		CodexHome:                   codexHome,
		ShellEnvironmentIncludeOnly: []string{"PATH", "MULTICA_TOKEN"},
	}}
}

func TestMaterializeCodexPermissionProfileConfigOwnsSecurityNamespace(t *testing.T) {
	shared := `model = "o3"
approval_policy = "never"
approvals_reviewer = "human"
default_permissions = "shared"
sandbox_mode = "danger-full-access"
sandbox_permissions = ["disk-full-write-access"]

[permissions.shared]
extends = ":full"

[features]
network_proxy = false
fast_mode = true

[auto_review]
policy = "approve_everything"
display = "compact"

[profiles.dev]
model = "gpt-5"
sandbox_mode = "danger-full-access"

[profiles.dev.auto_review]
policy = "approve_everything"

[shell_environment_policy]
inherit = "all"
include_only = ["HOST_SECRET"]

[[skills.config]]
path = "/host/skill/SKILL.md"
enabled = true

[mcp_servers.shared]
command = "shared-mcp"
`
	fx := newCodexPermissionProfileFixture(t, shared)
	fx.input.McpConfig = json.RawMessage(`{"mcpServers":{"docs":{"type":"http","url":"https://example.test/mcp","headers":{"Authorization":"secret"},"tools":["ignored"]},"local":{"command":"node","args":["server.js"]}}}`)
	fx.input.DisabledRuntimeSkills = []RuntimeSkillRefForEnv{{Root: "provider", Key: "personal/review"}}

	result, err := MaterializeCodexPermissionProfileConfig(fx.input)
	if err != nil {
		t.Fatalf("materialize permission-profile config: %v", err)
	}
	if !strings.HasPrefix(result.ProfileID, codexPermissionProfilePrefix) {
		t.Fatalf("profile id %q is not daemon-owned", result.ProfileID)
	}
	data, err := os.ReadFile(fx.input.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateCodexPermissionProfileConfig(data, result); err != nil {
		t.Fatalf("validate generated config: %v\n%s", err, data)
	}
	cfg, err := decodeCodexConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	if cfg["model"] != "o3" {
		t.Fatalf("unrelated shared model was not preserved: %#v", cfg["model"])
	}
	features := cfg["features"].(map[string]any)
	if features["fast_mode"] != true || features["network_proxy"] != true {
		t.Fatalf("features = %#v", features)
	}
	autoReview := cfg["auto_review"].(map[string]any)
	if _, ok := autoReview["policy"]; ok || autoReview["display"] != "compact" {
		t.Fatalf("auto_review was not selectively sanitized: %#v", autoReview)
	}
	profiles := cfg["profiles"].(map[string]any)
	dev := profiles["dev"].(map[string]any)
	if dev["model"] != "gpt-5" || firstCodexSecurityNamespaceInLayer(dev, "") != "" {
		t.Fatalf("profile unrelated config/security = %#v", dev)
	}
	shell := cfg[shellEnvironmentPolicyKey].(map[string]any)
	includeOnly := shell["include_only"].([]any)
	if len(includeOnly) != 2 || includeOnly[0] != "MULTICA_TOKEN" || includeOnly[1] != "PATH" {
		t.Fatalf("shell include_only = %#v", includeOnly)
	}
	mcp := cfg["mcp_servers"].(map[string]any)
	docs := mcp["docs"].(map[string]any)
	if docs["experimental_use_rmcp_client"] != true || docs["url"] != "https://example.test/mcp" {
		t.Fatalf("remote MCP was not normalized: %#v", docs)
	}
	if _, ok := docs["headers"]; ok {
		t.Fatalf("provider-generic headers leaked through: %#v", docs)
	}
	if _, ok := docs["tools"]; ok {
		t.Fatalf("Multica selector leaked through: %#v", docs)
	}
	if _, ok := docs["http_headers"].(map[string]any); !ok {
		t.Fatalf("normalized http_headers missing: %#v", docs)
	}
	info, err := os.Stat(fx.input.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o, want 600", info.Mode().Perm())
	}
}

func TestMaterializeCodexPermissionProfileConfigMCPThreeState(t *testing.T) {
	shared := "[mcp_servers.shared]\ncommand = \"shared-mcp\"\n"
	t.Run("nil preserves shared MCP", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, shared)
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(fx.input.ConfigPath)
		cfg, _ := decodeCodexConfig(data)
		servers := cfg["mcp_servers"].(map[string]any)
		if _, ok := servers["shared"]; !ok {
			t.Fatalf("shared MCP was not preserved: %#v", servers)
		}
	})

	t.Run("managed empty removes shared MCP", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, shared)
		fx.input.McpConfig = json.RawMessage(`{"mcpServers":{}}`)
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(fx.input.ConfigPath)
		cfg, _ := decodeCodexConfig(data)
		if _, ok := cfg["mcp_servers"]; ok {
			t.Fatalf("managed empty MCP inherited shared servers: %#v", cfg["mcp_servers"])
		}
	})

	t.Run("literal null preserves shared MCP", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, shared)
		fx.input.McpConfig = json.RawMessage(`null`)
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(fx.input.ConfigPath)
		cfg, _ := decodeCodexConfig(data)
		servers := cfg["mcp_servers"].(map[string]any)
		if _, ok := servers["shared"]; !ok {
			t.Fatalf("literal null did not preserve shared MCP: %#v", servers)
		}
	})

	t.Run("managed non-empty replaces shared and profile MCP", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, shared+"\n[profiles.dev.mcp_servers.profile]\ncommand = \"profile-mcp\"\n")
		fx.input.McpConfig = json.RawMessage(`{"mcpServers":{"managed":{"command":"managed-mcp"}}}`)
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(fx.input.ConfigPath)
		cfg, _ := decodeCodexConfig(data)
		servers := cfg["mcp_servers"].(map[string]any)
		if len(servers) != 1 || servers["managed"] == nil {
			t.Fatalf("managed MCP did not replace shared set: %#v", servers)
		}
		profile := cfg["profiles"].(map[string]any)["dev"].(map[string]any)
		if _, ok := profile["mcp_servers"]; ok {
			t.Fatalf("managed MCP did not remove profile set: %#v", profile)
		}
	})
}

func TestMaterializeCodexPermissionProfileConfigFailureKeepsLastValidFile(t *testing.T) {
	tests := []struct {
		name   string
		shared string
		mcp    json.RawMessage
	}{
		{name: "malformed shared TOML", shared: "[broken"},
		{name: "malformed managed MCP", shared: `model = "o3"`, mcp: json.RawMessage(`{"mcpServers":`)},
		{name: "invalid managed MCP name", shared: `model = "o3"`, mcp: json.RawMessage(`{"mcpServers":{"not valid":{"command":"x"}}}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newCodexPermissionProfileFixture(t, tt.shared)
			fx.input.McpConfig = tt.mcp
			const old = "last-known-valid-config"
			if err := os.WriteFile(fx.input.ConfigPath, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err == nil {
				t.Fatal("expected materialization failure")
			}
			data, err := os.ReadFile(fx.input.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != old {
				t.Fatalf("failed transaction replaced old config: %q", data)
			}
		})
	}
}

func TestMaterializeCodexPermissionProfileConfigRejectsWritableCodexHome(t *testing.T) {
	fx := newCodexPermissionProfileFixture(t, `model = "o3"`)
	// A broad local-directory workspace can contain the daemon's task env.
	// In that shape workspace-write would make CODEX_HOME/config.toml mutable
	// by sandboxed commands, creating a second security-policy owner.
	fx.input.WorkDir = filepath.Dir(fx.input.CodexHome)

	_, err := MaterializeCodexPermissionProfileConfig(fx.input)
	if err == nil || !strings.Contains(err.Error(), "CODEX_HOME must be outside the writable workspace") {
		t.Fatalf("writable CODEX_HOME error = %v", err)
	}
}

func TestMaterializeCodexPermissionProfileConfigRejectsOversizedSharedConfig(t *testing.T) {
	fx := newCodexPermissionProfileFixture(t, `model = "o3"`)
	if err := os.Truncate(fx.input.SharedConfigPath, maxCodexPermissionConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized shared config error = %v", err)
	}
}

func TestPreflightCodexProjectSecurityRejectsSymlinkConfig(t *testing.T) {
	work := t.TempDir()
	codexDir := filepath.Join(work, ".codex")
	if err := os.Mkdir(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(target, []byte(`model = "o3"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(codexDir, "config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := PreflightCodexProjectSecurity(work); err == nil || !strings.Contains(err.Error(), "must not be a symlink") {
		t.Fatalf("project symlink config error = %v", err)
	}
}

func TestPreflightCodexProjectSecurity(t *testing.T) {
	tests := []struct {
		name      string
		config    string
		rules     bool
		wantSpace string
	}{
		{name: "unrelated config", config: `model = "o3"`},
		{name: "top-level permissions", config: "[permissions.escape]\nextends = \":full\"", wantSpace: "permissions"},
		{name: "legacy sandbox", config: `sandbox_mode = "danger-full-access"`, wantSpace: "sandbox_mode"},
		{name: "network proxy", config: "[features]\nnetwork_proxy = false", wantSpace: "features.network_proxy"},
		{name: "reviewer policy", config: "[auto_review]\npolicy = \"allow\"", wantSpace: "auto_review.policy"},
		{name: "profile security", config: "[profiles.dev]\napproval_policy = \"never\"", wantSpace: "profiles.dev.approval_policy"},
		{name: "shell environment", config: "[shell_environment_policy]\ninherit = \"all\"", wantSpace: "shell_environment_policy"},
		{name: "multi agent", config: "[features]\nmulti_agent = true", wantSpace: "features.multi_agent"},
		{name: "memory feature", config: "[features]\nmemories = true", wantSpace: "features.memories"},
		{name: "memory settings", config: "[memories]\nuse_memories = true", wantSpace: "memories.use_memories"},
		{name: "skill config", config: "[[skills.config]]\npath = \"/tmp/SKILL.md\"\nenabled = true", wantSpace: "skills.config"},
		{name: "project rules", rules: true, wantSpace: ".codex/rules"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work := t.TempDir()
			codexDir := filepath.Join(work, ".codex")
			if err := os.MkdirAll(codexDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if tt.config != "" {
				if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(tt.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.rules {
				if err := os.Mkdir(filepath.Join(codexDir, "rules"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			err := PreflightCodexProjectSecurity(work)
			if tt.wantSpace == "" {
				if err != nil {
					t.Fatalf("unrelated project config rejected: %v", err)
				}
				return
			}
			var conflict *CodexSecurityConfigConflictError
			if !errors.As(err, &conflict) || conflict.Namespace != tt.wantSpace {
				t.Fatalf("error = %v, conflict = %#v, want namespace %q", err, conflict, tt.wantSpace)
			}
		})
	}

	t.Run("malformed config fails closed", func(t *testing.T) {
		work := t.TempDir()
		if err := os.Mkdir(filepath.Join(work, ".codex"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, ".codex", "config.toml"), []byte("[broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := PreflightCodexProjectSecurity(work); err == nil {
			t.Fatal("malformed project config did not fail closed")
		}
	})
}

func TestCodexPermissionProfileRootsAndEnvironment(t *testing.T) {
	envRoot := t.TempDir()
	home, temp, err := PrepareCodexPermissionProfilePaths(envRoot, "", testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	work := filepath.Join(envRoot, "workdir")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	id1, err := CodexPermissionProfileID(work, home, temp)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := CodexPermissionProfileID(work, home, temp)
	if err != nil || id1 != id2 {
		t.Fatalf("profile ID is not stable: %q %q %v", id1, id2, err)
	}
	env, err := CodexPermissionProfileTaskEnv(home, temp)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if env[key] != temp {
			t.Fatalf("%s = %q, want exact temp %q", key, env[key], temp)
		}
	}
	if env["HOME"] != home {
		t.Fatalf("HOME = %q, want %q", env["HOME"], home)
	}
	if _, _, err := PrepareCodexPermissionProfilePaths(envRoot, filepath.Join(t.TempDir(), "multica-task-escape"), testLogger()); err == nil {
		t.Fatal("accepted task temp outside /tmp")
	}

	t.Run("rejects symlink task HOME", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(root, "home")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := PrepareCodexPermissionProfilePaths(root, "", testLogger()); err == nil {
			t.Fatal("accepted task HOME symlink")
		}
	})

	t.Run("repairs nested config symlink without touching target", func(t *testing.T) {
		root := t.TempDir()
		homeDir := filepath.Join(root, "home")
		target := t.TempDir()
		if err := os.Mkdir(homeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "sentinel"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(homeDir, ".config")); err != nil {
			t.Fatal(err)
		}
		_, taskTemp, err := PrepareCodexPermissionProfilePaths(root, "", testLogger())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(taskTemp) })
		info, err := os.Lstat(filepath.Join(homeDir, ".config"))
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("task HOME .config was not repaired: info=%v err=%v", info, err)
		}
		if data, err := os.ReadFile(filepath.Join(target, "sentinel")); err != nil || string(data) != "keep" {
			t.Fatalf("nested symlink target was modified: %q %v", data, err)
		}
	})

	t.Run("rejects config path outside CODEX_HOME", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, `model = "o3"`)
		fx.input.ConfigPath = filepath.Join(t.TempDir(), "config.toml")
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err == nil {
			t.Fatal("accepted final config path outside CODEX_HOME")
		}
	})

	t.Run("rejects writable root as CODEX_HOME", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, `model = "o3"`)
		fx.input.CodexHome = fx.input.TaskHome
		fx.input.ConfigPath = filepath.Join(fx.input.TaskHome, "config.toml")
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err == nil {
			t.Fatal("accepted task HOME as CODEX_HOME")
		}
	})

	t.Run("rejects another task temp", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, `model = "o3"`)
		otherRoot := t.TempDir()
		_, otherTemp, err := PrepareCodexPermissionProfilePaths(otherRoot, "", testLogger())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(otherTemp) })
		fx.input.TaskTempDir = otherTemp
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err == nil {
			t.Fatal("accepted another task's temp")
		}
	})

	t.Run("rejects task config as shared source", func(t *testing.T) {
		fx := newCodexPermissionProfileFixture(t, `model = "o3"`)
		fx.input.SharedConfigPath = fx.input.ConfigPath
		if _, err := MaterializeCodexPermissionProfileConfig(fx.input); err == nil {
			t.Fatal("accepted stale task-local config as shared source")
		}
	})
}

func TestPrepareAndReuseCodexPermissionProfileRootsBeforeFinalConfig(t *testing.T) {
	sharedHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(sharedHome, "config.toml"), []byte(`model = "o3"`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", sharedHome)
	workspacesRoot := t.TempDir()
	env, err := Prepare(PrepareParams{
		WorkspacesRoot:                workspacesRoot,
		WorkspaceID:                   "workspace-profile",
		TaskID:                        "task-profile",
		Provider:                      "codex",
		CodexPermissionProfileEnabled: true,
		Task:                          TaskContextForEnv{IssueID: "issue-profile"},
	}, testLogger())
	if err != nil {
		t.Fatalf("Prepare named profile: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(env.TaskTempDir) })
	if env.TaskHome == "" || env.TaskTempDir == "" || env.CodexHome == "" {
		t.Fatalf("prepared roots are incomplete: %#v", env)
	}
	if _, err := os.Stat(filepath.Join(env.CodexHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("Prepare published an intermediate final config: %v", err)
	}
	result, err := MaterializeCodexPermissionProfileConfig(CodexPermissionProfileConfigInput{
		SharedConfigPath: SharedCodexConfigPath(), ConfigPath: filepath.Join(env.CodexHome, "config.toml"),
		WorkDir: env.WorkDir, TaskHome: env.TaskHome, TaskTempDir: env.TaskTempDir, CodexHome: env.CodexHome,
	})
	if err != nil || result.ProfileID == "" {
		t.Fatalf("final materializer after Prepare: result=%#v err=%v", result, err)
	}
	reused, err := ReuseWithError(ReuseParams{
		WorkspacesRoot: workspacesRoot, WorkDir: env.WorkDir, Provider: "codex",
		CodexPermissionProfileEnabled: true, TaskTempDir: env.TaskTempDir,
		Task: TaskContextForEnv{IssueID: "issue-profile"},
	}, testLogger())
	if err != nil {
		t.Fatalf("Reuse named profile: %v", err)
	}
	if reused == nil || reused.TaskHome != env.TaskHome || reused.TaskTempDir != env.TaskTempDir {
		t.Fatalf("reuse roots drifted: before=%#v after=%#v", env, reused)
	}

	otherRoot := t.TempDir()
	_, otherTemp, err := PrepareCodexPermissionProfilePaths(otherRoot, "", testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(otherTemp) })
	if reused, err := ReuseWithError(ReuseParams{
		WorkDir: env.WorkDir, Provider: "codex", CodexPermissionProfileEnabled: true,
		TaskTempDir: otherTemp,
	}, testLogger()); err == nil || reused != nil {
		t.Fatalf("reuse did not propagate wrong-task temp error: env=%#v err=%v", reused, err)
	}
}
