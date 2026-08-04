package execenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareGrokTaskStateSeedsMutableCredentialsIntoIssueHome(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	storage := t.TempDir()
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{
		RootDir: root, WorkDir: work, Provider: "grok", PersistIssueState: true,
		Profile: "test", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
		IssueStateStorageRoot: storage,
	})
	if err != nil {
		t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
	}

	shared := t.TempDir()
	if err := os.WriteFile(filepath.Join(shared, "auth.json"), []byte("shared-auth"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "config.toml"), []byte("[cli]\nuse_leader = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "managed_config.toml"), []byte("managed = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	state, err := PrepareGrokTaskState(paths, shared)
	if err != nil {
		t.Fatalf("PrepareGrokTaskState() error = %v", err)
	}
	issueHome, _ := paths.IssueStateDir()
	if state.Home() != issueHome {
		t.Fatalf("Home() = %q, want issue state %q", state.Home(), issueHome)
	}
	if got := state.Env()["GROK_HOME"]; got != issueHome {
		t.Fatalf("GROK_HOME = %q, want %q", got, issueHome)
	}
	if got := state.Env()["GROK_SANDBOX"]; got != "off" {
		t.Fatalf("GROK_SANDBOX = %q, want off", got)
	}
	if got := state.Env()["GROK_LOG_FILE"]; got != filepath.Join(paths.TaskStateDir(), "grok.log") {
		t.Fatalf("GROK_LOG_FILE = %q, want task-local log", got)
	}
	if got, err := os.ReadFile(filepath.Join(issueHome, "auth.json")); err != nil || string(got) != "shared-auth" {
		t.Fatalf("seeded auth = %q, %v", got, err)
	}

	if err := os.WriteFile(filepath.Join(issueHome, "auth.json"), []byte("refreshed-auth"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareGrokTaskState(paths, shared); err != nil {
		t.Fatalf("second PrepareGrokTaskState() error = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(issueHome, "auth.json")); err != nil || string(got) != "refreshed-auth" {
		t.Fatalf("refreshed auth = %q, %v; want preserved", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(shared, "auth.json")); err != nil || string(got) != "shared-auth" {
		t.Fatalf("shared auth = %q, %v; want unchanged", got, err)
	}
	managedInfo, err := os.Stat(filepath.Join(issueHome, "managed_config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if managedInfo.Mode().Perm()&0o222 != 0 {
		t.Fatalf("managed_config.toml mode = %o, want read-only", managedInfo.Mode().Perm())
	}
}

func TestPrepareGrokTaskStateAllowsMissingSharedHomeAndUsesTaskState(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{
		RootDir: root, WorkDir: work, Provider: "grok",
	})
	if err != nil {
		t.Fatal(err)
	}
	state, err := PrepareGrokTaskState(paths, filepath.Join(t.TempDir(), "missing-grok-home"))
	if err != nil {
		t.Fatalf("PrepareGrokTaskState() error = %v", err)
	}
	if state.Home() != paths.TaskStateDir() {
		t.Fatalf("Home() = %q, want task state %q", state.Home(), paths.TaskStateDir())
	}
}

func TestPrepareGrokTaskStateRejectsSharedHomeSymlink(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{
		RootDir: root, WorkDir: work, Provider: "grok",
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := t.TempDir()
	link := filepath.Join(t.TempDir(), "grok-home-link")
	if err := os.Symlink(shared, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := PrepareGrokTaskState(paths, link); err == nil {
		t.Fatal("PrepareGrokTaskState accepted a shared-home symlink")
	}
}
