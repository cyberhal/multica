package execenv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

func TestPrepareClaudeTaskStateSeedsBoundedMutableState(t *testing.T) {
	paths := prepareClaudeTaskStatePaths(t, true)
	sourceHome := filepath.Join(t.TempDir(), "shared-home")
	if err := os.MkdirAll(filepath.Join(sourceHome, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	sharedCredentials := filepath.Join(sourceHome, ".claude", ".credentials.json")
	sharedClientState := filepath.Join(sourceHome, ".claude.json")
	if err := os.WriteFile(sharedCredentials, []byte(`{"oauth":"shared"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedClientState, []byte(`{"onboarding":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	state, err := PrepareClaudeTaskState(ClaudeTaskStateInput{
		Paths:      paths,
		SourceHome: sourceHome,
		DisabledSkills: []RuntimeSkillRefForEnv{{
			Root: "provider", Key: "unsafe-skill", Name: "unsafe-skill",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	issueDir, _ := paths.IssueStateDir()
	if state.ConfigDir != issueDir {
		t.Fatalf("ConfigDir = %q, want issue state %q", state.ConfigDir, issueDir)
	}
	wantEnv := TaskSandboxEnv(paths)
	wantEnv["CLAUDE_CONFIG_DIR"] = issueDir
	wantEnv["IS_SANDBOX"] = "1"
	wantEnv["CLAUDE_CODE_FORCE_SANDBOX"] = "0"
	if !reflect.DeepEqual(state.Env, wantEnv) {
		t.Fatalf("Env = %#v, want %#v", state.Env, wantEnv)
	}

	localCredentials := filepath.Join(issueDir, ".credentials.json")
	localClientState := filepath.Join(issueDir, ".claude.json")
	for _, path := range []string{localCredentials, localClientState} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("seed %s is not a regular copied file: %v", path, info.Mode())
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("seed mode(%s) = %#o, want 0600", path, got)
		}
	}
	if err := os.WriteFile(localCredentials, []byte(`{"oauth":"refreshed-locally"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sharedAfter, err := os.ReadFile(sharedCredentials)
	if err != nil {
		t.Fatal(err)
	}
	if string(sharedAfter) != `{"oauth":"shared"}` {
		t.Fatalf("shared credentials changed through seed: %s", sharedAfter)
	}

	settingsData, err := os.ReadFile(state.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(settingsData, &settings); err != nil {
		t.Fatal(err)
	}
	sandboxSettings, ok := settings["sandbox"].(map[string]any)
	if !ok || sandboxSettings["enabled"] != false {
		t.Fatalf("settings sandbox policy = %#v, want enabled=false", settings["sandbox"])
	}
	if _, ok := settings["skillOverrides"]; !ok {
		t.Fatalf("settings omitted managed skill policy: %#v", settings)
	}
	settingsInfo, err := os.Stat(state.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := settingsInfo.Mode().Perm(); got != 0o400 {
		t.Fatalf("settings mode = %#o, want 0400", got)
	}
	if filepath.Dir(state.SettingsPath) != paths.ControlDir() || filepath.Dir(state.MCPConfigPath) != paths.ControlDir() {
		t.Fatalf("control artifacts escaped ControlDir: settings=%q mcp=%q", state.SettingsPath, state.MCPConfigPath)
	}
	if state.SRTTaskState == nil {
		t.Fatal("Claude task state omitted immutable SRT TaskPaths binding")
	}
	if _, err := os.Lstat(state.MCPConfigPath); !os.IsNotExist(err) {
		t.Fatalf("unused managed MCP path should not be materialized: %v", err)
	}

	// Re-preparing against persistent issue state must retain a locally
	// refreshed credential instead of replacing it from shared state.
	if err := os.Chmod(state.SettingsPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(state.SettingsPath); err != nil {
		t.Fatal(err)
	}
	second, err := PrepareClaudeTaskState(ClaudeTaskStateInput{Paths: paths, SourceHome: sourceHome})
	if err != nil {
		t.Fatal(err)
	}
	localAfter, err := os.ReadFile(filepath.Join(second.ConfigDir, ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(localAfter) != `{"oauth":"refreshed-locally"}` {
		t.Fatalf("persistent credential refresh was replaced: %s", localAfter)
	}
}

func TestPrepareClaudeTaskStateSeedsFromAncestorHomeWithoutReadingIssueState(t *testing.T) {
	sourceHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sourceHome, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	sharedCredentials := filepath.Join(sourceHome, ".claude", ".credentials.json")
	sharedClientState := filepath.Join(sourceHome, ".claude.json")
	if err := os.WriteFile(sharedCredentials, []byte(`{"oauth":"shared"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedClientState, []byte(`{"onboarding":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := prepareClaudeTaskStatePathsUnder(t, filepath.Join(sourceHome, ".multica"), true)
	issueDir, ok := paths.IssueStateDir()
	if !ok {
		t.Fatal("persistent Claude paths omitted issue state directory")
	}
	issueSentinel := filepath.Join(issueDir, "destination-only-secret")
	if err := os.WriteFile(issueSentinel, []byte("must-not-be-seed-input"), 0o600); err != nil {
		t.Fatal(err)
	}

	state, err := PrepareClaudeTaskState(ClaudeTaskStateInput{Paths: paths, SourceHome: sourceHome})
	if err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, filepath.Join(state.ConfigDir, ".credentials.json"), `{"oauth":"shared"}`)
	assertFileContents(t, filepath.Join(state.ConfigDir, ".claude.json"), `{"onboarding":true}`)
	assertFileContents(t, issueSentinel, "must-not-be-seed-input")

	if err := os.WriteFile(filepath.Join(state.ConfigDir, ".credentials.json"), []byte(`{"oauth":"refreshed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state.SettingsPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(state.SettingsPath); err != nil {
		t.Fatal(err)
	}
	second, err := PrepareClaudeTaskState(ClaudeTaskStateInput{Paths: paths, SourceHome: sourceHome})
	if err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, filepath.Join(second.ConfigDir, ".credentials.json"), `{"oauth":"refreshed"}`)
	assertFileContents(t, sharedCredentials, `{"oauth":"shared"}`)
}

func TestPrepareClaudeTaskStateUsesTaskStateWithoutIssuePersistence(t *testing.T) {
	paths := prepareClaudeTaskStatePaths(t, false)
	sourceHome := t.TempDir()
	state, err := PrepareClaudeTaskState(ClaudeTaskStateInput{Paths: paths, SourceHome: sourceHome})
	if err != nil {
		t.Fatal(err)
	}
	if state.ConfigDir != paths.TaskStateDir() {
		t.Fatalf("ConfigDir = %q, want task state %q", state.ConfigDir, paths.TaskStateDir())
	}
}

func TestPrepareClaudeTaskStateRejectsSharedSeedSymlink(t *testing.T) {
	paths := prepareClaudeTaskStatePaths(t, false)
	sourceHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sourceHome, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(outside, []byte(`{"secret":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sourceHome, ".claude", ".credentials.json")); err != nil {
		t.Fatal(err)
	}
	_, err := PrepareClaudeTaskState(ClaudeTaskStateInput{Paths: paths, SourceHome: sourceHome})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("PrepareClaudeTaskState() error = %v, want symlink rejection", err)
	}
	if _, statErr := os.Lstat(filepath.Join(paths.TaskStateDir(), ".credentials.json")); !os.IsNotExist(statErr) {
		t.Fatalf("rejected seed materialized a destination: %v", statErr)
	}
}

func TestClaudeManagedTaskEnvironmentKeys(t *testing.T) {
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "claude_config_dir", "IS_SANDBOX", "Claude_Code_Force_Sandbox"} {
		if !IsManagedTaskEnvironmentKey(key) {
			t.Fatalf("%q is not recognized as daemon-owned", key)
		}
	}
}

func prepareClaudeTaskStatePaths(t *testing.T, persist bool) sandbox.TaskPaths {
	t.Helper()
	return prepareClaudeTaskStatePathsUnder(t, t.TempDir(), persist)
}

func prepareClaudeTaskStatePathsUnder(t *testing.T, base string, persist bool) sandbox.TaskPaths {
	t.Helper()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "workdir")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	input := TaskSandboxPathInput{RootDir: root, WorkDir: work, Provider: "claude"}
	if persist {
		input.PersistIssueState = true
		input.IssueStateStorageRoot = filepath.Join(base, "issue-storage")
		input.Profile = "default"
		input.WorkspaceID = "workspace"
		input.AgentID = "agent"
		input.IssueID = "issue"
		if err := os.MkdirAll(input.IssueStateStorageRoot, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := PrepareTaskSandboxPaths(input)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}
