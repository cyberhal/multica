package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRepoCheckoutCapabilityUsesCanonicalWorkDirAndTaskContext(t *testing.T) {
	t.Parallel()

	realWorkDir := t.TempDir()
	linkRoot := t.TempDir()
	linkedWorkDir := filepath.Join(linkRoot, "work")
	if err := os.Symlink(realWorkDir, linkedWorkDir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	registry := &repoCheckoutCapabilityRegistry{}
	token, revoke, err := registry.register(
		ctx, "ws-1", "task-1", linkedWorkDir, "agent", true,
		[]RepoData{{URL: "https://github.com/org/repo.git", Ref: "release/v2"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(revoke)

	scope, defaultRef, release, err := registry.authorize(token, "https://github.com/org/repo.git")
	if err != nil {
		t.Fatal(err)
	}
	release()
	canonicalWorkDir, err := filepath.EvalSymlinks(realWorkDir)
	if err != nil {
		t.Fatal(err)
	}
	if scope.WorkDir != canonicalWorkDir {
		t.Fatalf("WorkDir = %q, want canonical %q", scope.WorkDir, canonicalWorkDir)
	}
	if !scope.IsolatedGitMetadata || defaultRef != "release/v2" {
		t.Fatalf("scope = %+v, default ref = %q", scope, defaultRef)
	}

	cancel()
	if _, _, _, err := registry.authorize(token, "https://github.com/org/repo.git"); !errors.Is(err, errRepoCheckoutUnauthorized) {
		t.Fatalf("authorize after task cancellation = %v", err)
	}
}

func TestRepoCheckoutCapabilityTokensAreIndependent(t *testing.T) {
	t.Parallel()

	registry := &repoCheckoutCapabilityRegistry{}
	register := func(taskID string) (string, func()) {
		t.Helper()
		token, revoke, err := registry.register(
			context.Background(), "ws-1", taskID, t.TempDir(), "agent", false,
			[]RepoData{{URL: "https://github.com/org/repo.git"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		return token, revoke
	}
	tokenA, revokeA := register("task-a")
	tokenB, revokeB := register("task-b")
	t.Cleanup(revokeA)
	t.Cleanup(revokeB)
	if tokenA == tokenB {
		t.Fatal("two task executions received the same checkout capability")
	}

	revokeA()
	if _, _, _, err := registry.authorize(tokenA, "https://github.com/org/repo.git"); !errors.Is(err, errRepoCheckoutUnauthorized) {
		t.Fatalf("task-a authorize after revoke = %v", err)
	}
	_, _, releaseB, err := registry.authorize(tokenB, "https://github.com/org/repo.git")
	if err != nil {
		t.Fatalf("revoking task A invalidated task B: %v", err)
	}
	releaseB()
}

func TestRepoCheckoutCapabilityRevokeWaitsForAuthorizedOperation(t *testing.T) {
	t.Parallel()

	registry := &repoCheckoutCapabilityRegistry{}
	token, revoke, err := registry.register(
		context.Background(), "ws-1", "task-1", t.TempDir(), "agent", false,
		[]RepoData{{URL: "https://github.com/org/repo.git"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	_, _, release, err := registry.authorize(token, "https://github.com/org/repo.git")
	if err != nil {
		t.Fatal(err)
	}

	revokeDone := make(chan struct{})
	go func() {
		revoke()
		close(revokeDone)
	}()
	select {
	case <-revokeDone:
		t.Fatal("revoke returned while an authorized checkout was still active")
	case <-time.After(50 * time.Millisecond):
	}

	release()
	select {
	case <-revokeDone:
	case <-time.After(time.Second):
		t.Fatal("revoke did not return after the authorized checkout completed")
	}
	if _, _, _, err := registry.authorize(token, "https://github.com/org/repo.git"); !errors.Is(err, errRepoCheckoutUnauthorized) {
		t.Fatalf("authorize after revoke = %v", err)
	}
}
