//go:build !windows

package repocache

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCancellationTerminatesGitChildAndReleasesRepoLock(t *testing.T) {
	sourceRepo, cache := syncedTestCache(t)
	branch := currentBranch(t, sourceRepo)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is unavailable")
	}

	wrapperDir := t.TempDir()
	marker := filepath.Join(wrapperDir, "worktree-add-started")
	wrapper := filepath.Join(wrapperDir, "git")
	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "worktree" ]; then
    : > "$MULTICA_TEST_GIT_MARKER"
    while :; do sleep 1; done
  fi
done
exec "$MULTICA_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	originalPath := os.Getenv("PATH")
	t.Setenv("MULTICA_TEST_REAL_GIT", realGit)
	t.Setenv("MULTICA_TEST_GIT_MARKER", marker)
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+originalPath)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := cache.CreateWorktree(ctx, WorktreeParams{
			WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: branch,
			AgentName: "reviewer", TaskID: "cancel-child",
		})
		result <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for worktree Git child")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	select {
	case err := <-result:
		if got := CheckoutErrorKindOf(err); got != CheckoutErrorCanceled {
			t.Fatalf("canceled child error kind = %q, want %q: %v", got, CheckoutErrorCanceled, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("checkout did not return after cancellation")
	}

	// Restore real Git before the second checkout. Its successful completion
	// proves the canceled operation released the same cache's mutation lock.
	if err := os.Setenv("PATH", originalPath); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: branch,
		AgentName: "reviewer", TaskID: "after-cancel",
	}); err != nil {
		t.Fatalf("checkout after cancellation: %v", err)
	}
	assertTransientRefsEmpty(t, cache.Lookup("ws-1", sourceRepo))
}
