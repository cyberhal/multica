package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func TestPrepareAnthropicSRTTaskPathsPersistsOnlyIssueIdentity(t *testing.T) {
	workspaces := t.TempDir()
	root := filepath.Join(workspaces, "task-root")
	work := filepath.Join(root, "work")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := &execenv.Environment{RootDir: root, WorkDir: work}
	cfg := Config{WorkspacesRoot: workspaces, Profile: "test"}

	issuePaths, err := prepareAnthropicSRTTaskPaths(cfg, Task{
		WorkspaceID: "workspace", IssueID: "issue",
	}, "codex", "agent", environment, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := issuePaths.IssueStateDir(); !ok {
		t.Fatal("issue task did not receive persistent state")
	}
	if issuePaths.TaskTemp() == "" || issuePaths.ControlDir() == "" {
		t.Fatalf("task paths are incomplete: %#v", issuePaths)
	}
	if err := execenv.CleanupTaskSandboxPaths(issuePaths); err != nil {
		t.Fatal(err)
	}

	chatPaths, err := prepareAnthropicSRTTaskPaths(cfg, Task{
		WorkspaceID: "workspace",
	}, "claude", "agent", environment, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := chatPaths.IssueStateDir(); ok {
		t.Fatal("task without issue identity received persistent state")
	}
	if err := execenv.CleanupTaskSandboxPaths(chatPaths); err != nil {
		t.Fatal(err)
	}
}
