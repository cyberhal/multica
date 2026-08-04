package execenv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/pkg/sandbox"
	"github.com/pelletier/go-toml/v2"
)

func testCodexSRTPaths(t *testing.T, root, work, storage string) sandbox.TaskPaths {
	t.Helper()
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{
		RootDir: root, WorkDir: work, Provider: "codex",
		PersistIssueState: true, IssueStateStorageRoot: storage,
		Profile: "profile", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestPrepareCodexSRTStateUsesExactIssueRootAndSanitizesConfig(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "work")
	storage := filepath.Join(base, "issue-storage")
	shared := filepath.Join(base, "shared-codex")
	for _, dir := range []string{root, work, storage, shared, filepath.Join(shared, "skills", "demo")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sharedConfig := "model = \"gpt-test\"\n" +
		"approval_policy = \"on-request\"\n" +
		"sandbox_mode = \"workspace-write\"\n" +
		"[features]\nnetwork_proxy = true\n" +
		"[profiles.unsafe]\nsandbox_mode = \"danger-full-access\"\n"
	for name, data := range map[string]string{
		"auth.json":            `{"token":"shared"}`,
		"config.toml":          sharedConfig,
		"config.json":          `{"theme":"dark"}`,
		"skills/demo/SKILL.md": "shared skill",
	} {
		path := filepath.Join(shared, filepath.FromSlash(name))
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	paths := testCodexSRTPaths(t, root, work, storage)
	state, err := PrepareCodexSRTState(CodexSRTStateInput{
		Paths: paths, SharedCodexHome: shared,
		ShellEnvironmentIncludeOnly: []string{"PATH", "HOME"},
		McpConfig:                   json.RawMessage(`{"mcpServers":{"local":{"command":"tool"}}}`),
		WorkspaceSkills: []SkillContextForEnv{{
			Name: "demo", Content: "workspace skill",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	issueRoot, _ := paths.IssueStateDir()
	if state.CodexHome() != issueRoot {
		t.Fatalf("CODEX_HOME = %q, want exact issue root %q", state.CodexHome(), issueRoot)
	}
	if state.Environment()["CODEX_HOME"] != issueRoot {
		t.Fatalf("managed CODEX_HOME env = %#v", state.Environment())
	}
	if info, err := os.Lstat(filepath.Join(state.CodexHome(), "auth.json")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("auth seed is not a local regular copy: info=%v err=%v", info, err)
	}
	if err := os.WriteFile(filepath.Join(state.CodexHome(), "auth.json"), []byte(`{"token":"refreshed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sharedAuth, err := os.ReadFile(filepath.Join(shared, "auth.json"))
	if err != nil || string(sharedAuth) != `{"token":"shared"}` {
		t.Fatalf("shared auth mutated: %q err=%v", sharedAuth, err)
	}
	if _, err := os.Lstat(filepath.Join(state.CodexHome(), "config.json")); !os.IsNotExist(err) {
		t.Fatalf("unvalidated legacy config.json was seeded: %v", err)
	}
	workspaceSkill, err := os.ReadFile(filepath.Join(state.CodexHome(), "skills", "demo", "SKILL.md"))
	if err != nil || !strings.Contains(string(workspaceSkill), "workspace skill") {
		t.Fatalf("workspace skill did not replace shared skill: %q err=%v", workspaceSkill, err)
	}

	configData, err := os.ReadFile(filepath.Join(state.CodexHome(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := toml.Unmarshal(configData, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["model"] != "gpt-test" || firstCodexSecurityNamespace(cfg) != "" {
		t.Fatalf("external-SRT config did not preserve model/remove security: %s", configData)
	}
	if features, _ := cfg["features"].(map[string]any); features != nil {
		if _, exists := features["network_proxy"]; exists {
			t.Fatalf("native network proxy survived: %s", configData)
		}
	}
	if servers, _ := cfg["mcp_servers"].(map[string]any); servers == nil || servers["local"] == nil {
		t.Fatalf("managed MCP missing: %s", configData)
	}
}

func TestPrepareCodexSRTStatePreservesIssueAuthAcrossTaskRoots(t *testing.T) {
	base := t.TempDir()
	storage := filepath.Join(base, "issue-storage")
	shared := filepath.Join(base, "shared")
	if err := os.MkdirAll(storage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "auth.json"), []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, codexModelsCacheFile), []byte(`{"source":"shared-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "config.toml"), []byte("model = \"shared-old\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepare := func(task string) CodexSRTState {
		root := filepath.Join(base, task)
		work := filepath.Join(root, "work")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		state, err := PrepareCodexSRTState(CodexSRTStateInput{
			Paths: testCodexSRTPaths(t, root, work, storage), SharedCodexHome: shared,
		})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	first := prepare("task-one")
	if err := os.WriteFile(filepath.Join(first.CodexHome(), "auth.json"), []byte("refreshed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first.CodexHome(), codexModelsCacheFile), []byte(`{"source":"runtime-refreshed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "auth.json"), []byte("shared-new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, codexModelsCacheFile), []byte(`{"source":"shared-new"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "config.toml"), []byte("model = \"shared-new\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := prepare("task-two")
	if first.CodexHome() != second.CodexHome() {
		t.Fatalf("issue state drifted: first=%q second=%q", first.CodexHome(), second.CodexHome())
	}
	auth, err := os.ReadFile(filepath.Join(second.CodexHome(), "auth.json"))
	if err != nil || string(auth) != "refreshed" {
		t.Fatalf("issue auth continuity = %q err=%v", auth, err)
	}
	models, err := os.ReadFile(filepath.Join(second.CodexHome(), codexModelsCacheFile))
	if err != nil || string(models) != `{"source":"runtime-refreshed"}` {
		t.Fatalf("issue model cache continuity = %q err=%v", models, err)
	}
	config, err := os.ReadFile(filepath.Join(second.CodexHome(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := toml.Unmarshal(config, &cfg); err != nil || cfg["model"] != "shared-new" {
		t.Fatalf("refreshed shared config = %q parsed=%#v err=%v", config, cfg, err)
	}
}

func TestPrepareCodexSRTStateUsesTaskRootWithoutIssueContinuity(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "work")
	shared := filepath.Join(base, "shared")
	for _, dir := range []string{work, shared} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{RootDir: root, WorkDir: work, Provider: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	state, err := PrepareCodexSRTState(CodexSRTStateInput{Paths: paths, SharedCodexHome: shared})
	if err != nil {
		t.Fatal(err)
	}
	if state.CodexHome() != paths.TaskStateDir() {
		t.Fatalf("CODEX_HOME = %q, want task state %q", state.CodexHome(), paths.TaskStateDir())
	}
}

func TestPrepareCodexSRTStateRejectsProjectAndSharedSymlinkOwners(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "work")
	storage := filepath.Join(base, "storage")
	shared := filepath.Join(base, "shared")
	for _, dir := range []string{work, storage, shared} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	paths := testCodexSRTPaths(t, root, work, storage)
	if err := os.MkdirAll(filepath.Join(work, ".codex", "rules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareCodexSRTState(CodexSRTStateInput{Paths: paths, SharedCodexHome: shared}); err == nil {
		t.Fatal("project Codex security owner was accepted")
	}
	if err := os.RemoveAll(filepath.Join(work, ".codex")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "outside-config")
	if err := os.WriteFile(target, []byte("model = \"unsafe-link\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(shared, "config.toml")); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareCodexSRTState(CodexSRTStateInput{Paths: paths, SharedCodexHome: shared}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("shared config symlink error = %v", err)
	}
	if err := os.Remove(filepath.Join(shared, "config.toml")); err != nil {
		t.Fatal(err)
	}
	outsideSkills := filepath.Join(base, "outside-skills")
	if err := os.Mkdir(outsideSkills, 0o700); err != nil {
		t.Fatal(err)
	}
	issueState, _ := paths.IssueStateDir()
	if err := os.Symlink(outsideSkills, filepath.Join(issueState, "skills")); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareCodexSRTState(CodexSRTStateInput{Paths: paths, SharedCodexHome: shared}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("poisoned destination skills error = %v", err)
	}
}
