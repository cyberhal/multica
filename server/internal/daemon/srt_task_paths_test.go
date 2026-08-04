package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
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
	d := &Daemon{cfg: cfg}

	issuePaths, releaseIssueState, err := d.prepareAnthropicSRTTaskPaths(Task{
		WorkspaceID: "workspace", IssueID: "issue",
	}, "codex", "agent", environment, nil)
	if err != nil {
		t.Fatal(err)
	}
	issueState, ok := issuePaths.IssueStateDir()
	if !ok {
		t.Fatal("issue task did not receive persistent state")
	}
	if releaseIssueState == nil || !d.isActiveEnvRoot(issueState) {
		t.Fatal("issue state was not guarded before task path preparation returned")
	}
	releaseIssueState()
	if d.isActiveEnvRoot(issueState) {
		t.Fatal("issue state remained active after release")
	}
	if issuePaths.TaskTemp() == "" || issuePaths.ControlDir() == "" {
		t.Fatalf("task paths are incomplete: %#v", issuePaths)
	}
	if err := execenv.CleanupTaskSandboxPaths(issuePaths); err != nil {
		t.Fatal(err)
	}

	chatPaths, releaseChatState, err := d.prepareAnthropicSRTTaskPaths(Task{
		WorkspaceID: "workspace",
	}, "claude", "agent", environment, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := chatPaths.IssueStateDir(); ok {
		t.Fatal("task without issue identity received persistent state")
	}
	if releaseChatState != nil {
		t.Fatal("task without issue identity received a state guard")
	}
	if err := execenv.CleanupTaskSandboxPaths(chatPaths); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareAnthropicSRTTaskPathsWaitsForIssueStateGCReservation(t *testing.T) {
	workspaces := t.TempDir()
	root := filepath.Join(workspaces, "task-root")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{cfg: Config{WorkspacesRoot: workspaces, Profile: "test"}}
	storage, err := execenv.EnsureTaskSandboxIssueStorageRoot(workspaces)
	if err != nil {
		t.Fatal(err)
	}
	statePath, err := execenv.TaskSandboxIssueStatePath(execenv.TaskSandboxPathInput{
		RootDir: root, WorkDir: work, Provider: "codex",
		PersistIssueState: true, IssueStateStorageRoot: storage,
		Profile: "test", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
	})
	if err != nil {
		t.Fatal(err)
	}
	d.activeEnvRootsMu.Lock()
	d.ensureActiveEnvRootStateLocked()
	d.deletingEnvRoots[statePath] = true
	d.activeEnvRootsMu.Unlock()

	type result struct {
		paths   tasksandbox.TaskPaths
		release func()
		err     error
	}
	resultCh := make(chan result, 1)
	go func() {
		paths, release, prepareErr := d.prepareAnthropicSRTTaskPaths(Task{
			WorkspaceID: "workspace", IssueID: "issue",
		}, "codex", "agent", &execenv.Environment{RootDir: root, WorkDir: work}, nil)
		resultCh <- result{paths: paths, release: release, err: prepareErr}
	}()

	select {
	case got := <-resultCh:
		if got.release != nil {
			got.release()
		}
		t.Fatalf("path preparation bypassed an in-flight GC reservation: %v", got.err)
	case <-time.After(30 * time.Millisecond):
	}
	if _, statErr := os.Lstat(filepath.Join(root, "home")); !os.IsNotExist(statErr) {
		t.Fatalf("task paths were materialized before the GC reservation released: %v", statErr)
	}
	d.activeEnvRootsMu.Lock()
	delete(d.deletingEnvRoots, statePath)
	d.activeEnvRootsCond.Broadcast()
	d.activeEnvRootsMu.Unlock()

	select {
	case got := <-resultCh:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.release == nil || !d.isActiveEnvRoot(statePath) {
			t.Fatal("issue state was not active when preparation completed")
		}
		got.release()
		if err := execenv.CleanupTaskSandboxPaths(got.paths); err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("path preparation did not continue after the GC reservation released")
	}
}
