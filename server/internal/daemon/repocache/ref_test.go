package repocache

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestParseRequestedRef(t *testing.T) {
	t.Parallel()
	valid := []string{
		"feature/review-fix",
		"refs/heads/release/v2",
		"refs/tags/v2.0.0",
		strings.Repeat("a", 40),
		strings.Repeat("b", 64),
		"refs/pull/17/head",
		"refs/pull/17/merge",
		"refs/merge-requests/23/head",
		"refs/merge-requests/23/merge",
	}
	for _, ref := range valid {
		ref := ref
		t.Run("valid_"+strings.ReplaceAll(ref, "/", "_"), func(t *testing.T) {
			t.Parallel()
			if _, err := parseRequestedRef(ref); err != nil {
				t.Fatalf("parseRequestedRef(%q): %v", ref, err)
			}
		})
	}

	invalid := []string{
		"deadbeef",
		" main",
		"main ",
		"-upload-pack=evil",
		"feature/*",
		"feature:evil",
		"feature^{}",
		"feature~1",
		"feature..main",
		"feature@{1}",
		"feature\nmain",
		"main\n",
		"refs/multica/checkouts/owned",
		"refs/remotes/origin/main",
		"refs/pull/0/head",
		"refs/pull/01/head",
		"refs/pull/17/base",
		"refs/merge-requests/23/base",
		"refs/heads/.hidden",
		"refs/tags/release.lock",
	}
	for _, ref := range invalid {
		ref := ref
		t.Run("invalid_"+strings.NewReplacer("/", "_", "\n", "newline").Replace(ref), func(t *testing.T) {
			t.Parallel()
			_, err := parseRequestedRef(ref)
			if got := CheckoutErrorKindOf(err); got != CheckoutErrorInvalidRef {
				t.Fatalf("parseRequestedRef(%q) kind = %q, want %q: %v", ref, got, CheckoutErrorInvalidRef, err)
			}
		})
	}
}

func TestExplicitBranchFetchesExactNewRemoteRef(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	barePath := cache.Lookup("ws-1", sourceRepo)
	runGitAuthored(t, barePath, "update-ref", transientRefNamespace+"abandoned", "HEAD")
	runGitAuthored(t, sourceRepo, "checkout", "-b", "review/fix")
	addEmptyCommit(t, sourceRepo, "review fix")
	want := gitHead(t, sourceRepo)

	result := createCheckoutAtRef(t, cache, sourceRepo, "review/fix", "branch-task")
	if got := gitHead(t, result.Path); got != want {
		t.Fatalf("worktree HEAD = %s, want new branch commit %s", got, want)
	}
	assertTransientRefsEmpty(t, barePath)
}

func TestUnqualifiedBranchWinsTagCollision(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	initial := gitHead(t, sourceRepo)
	runGitAuthored(t, sourceRepo, "tag", "collision", initial)
	runGitAuthored(t, sourceRepo, "checkout", "-b", "collision")
	addEmptyCommit(t, sourceRepo, "branch wins")
	branchCommit := gitHead(t, sourceRepo)

	result := createCheckoutAtRef(t, cache, sourceRepo, "collision", "collision-task")
	if got := gitHead(t, result.Path); got != branchCommit {
		t.Fatalf("worktree HEAD = %s, want branch commit %s", got, branchCommit)
	}
}

func TestExplicitLightweightAndAnnotatedTags(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	base := gitHead(t, sourceRepo)
	runGitAuthored(t, sourceRepo, "tag", "lightweight", base)
	addEmptyCommit(t, sourceRepo, "annotated target")
	annotated := gitHead(t, sourceRepo)
	runGitAuthored(t, sourceRepo, "tag", "-a", "annotated", "-m", "annotated", annotated)

	for _, test := range []struct {
		ref    string
		want   string
		taskID string
	}{{"lightweight", base, "taglite1"}, {"refs/tags/annotated", annotated, "taganno2"}} {
		result := createCheckoutAtRef(t, cache, sourceRepo, test.ref, test.taskID)
		if got := gitHead(t, result.Path); got != test.want {
			t.Fatalf("%s HEAD = %s, want %s", test.ref, got, test.want)
		}
	}
}

func TestFullObjectIDCachedAndExactFetched(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	cached := gitHead(t, sourceRepo)
	if got := gitHead(t, createCheckoutAtRef(t, cache, sourceRepo, cached, "cached-sha").Path); got != cached {
		t.Fatalf("cached SHA checkout HEAD = %s, want %s", got, cached)
	}

	addEmptyCommit(t, sourceRepo, "after cache sync")
	remoteOnly := gitHead(t, sourceRepo)
	if got := gitHead(t, createCheckoutAtRef(t, cache, sourceRepo, remoteOnly, "remote-sha").Path); got != remoteOnly {
		t.Fatalf("exact-fetched SHA checkout HEAD = %s, want %s", got, remoteOnly)
	}
	assertTransientRefsEmpty(t, cache.Lookup("ws-1", sourceRepo))
}

func TestMissingFullObjectIDUsesOneExactFetchAndReportsRemoteFailure(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	_, err := cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: strings.Repeat("f", 40),
		AgentName: "reviewer", TaskID: "missingsha",
	})
	if got := CheckoutErrorKindOf(err); got != CheckoutErrorRemote {
		t.Fatalf("missing full ID kind = %q, want %q: %v", got, CheckoutErrorRemote, err)
	}
	assertTransientRefsEmpty(t, cache.Lookup("ws-1", sourceRepo))
}

func TestFullSHA256ObjectIDMatchesRepositoryFormat(t *testing.T) {
	t.Parallel()
	sourceRepo := t.TempDir()
	if out, err := exec.Command("git", "init", "--object-format=sha256", sourceRepo).CombinedOutput(); err != nil {
		t.Skipf("Git SHA-256 repositories are unavailable: %s: %v", out, err)
	}
	runGitAuthored(t, sourceRepo, "commit", "--allow-empty", "-m", "sha256 initial")
	want := gitHead(t, sourceRepo)
	if len(want) != 64 {
		t.Fatalf("SHA-256 HEAD length = %d, want 64", len(want))
	}
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync(context.Background(), "ws-1", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatal(err)
	}
	result := createCheckoutAtRef(t, cache, sourceRepo, want, "sha256id")
	if got := gitHead(t, result.Path); got != want {
		t.Fatalf("SHA-256 checkout HEAD = %s, want %s", got, want)
	}

	_, err := cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: strings.Repeat("a", 40),
		AgentName: "reviewer", TaskID: "sha1wrong",
	})
	if got := CheckoutErrorKindOf(err); got != CheckoutErrorInvalidRef {
		t.Fatalf("SHA-1 ID in SHA-256 repo kind = %q, want %q: %v", got, CheckoutErrorInvalidRef, err)
	}
}

func TestGitHubAndGitLabPseudoRefs(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	pseudoRefs := []struct {
		ref    string
		taskID string
	}{
		{"refs/pull/17/head", "pullhead"},
		{"refs/pull/17/merge", "pullmerg"},
		{"refs/merge-requests/23/head", "mrhead23"},
		{"refs/merge-requests/23/merge", "mrmerge2"},
	}
	wants := make(map[string]string, len(pseudoRefs))
	for i, pseudo := range pseudoRefs {
		addEmptyCommit(t, sourceRepo, "pseudo "+pseudo.ref)
		wants[pseudo.ref] = gitHead(t, sourceRepo)
		runGitAuthored(t, sourceRepo, "update-ref", pseudo.ref, wants[pseudo.ref])
		if i == 0 {
			// Keep moving the ordinary branch to prove each pseudo-ref is fetched
			// by its exact source name rather than inferred from HEAD.
			continue
		}
	}

	for _, pseudo := range pseudoRefs {
		result := createCheckoutAtRef(t, cache, sourceRepo, pseudo.ref, pseudo.taskID)
		if got := gitHead(t, result.Path); got != wants[pseudo.ref] {
			t.Fatalf("%s HEAD = %s, want %s", pseudo.ref, got, wants[pseudo.ref])
		}
		assertTransientRefsEmpty(t, cache.Lookup("ws-1", sourceRepo))
	}
}

func TestExplicitWrongObjectTypeIsInvalid(t *testing.T) {
	t.Parallel()
	sourceRepo := createTestRepo(t)
	blobPath := filepath.Join(sourceRepo, "blob.txt")
	if err := os.WriteFile(blobPath, []byte("not a commit"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", sourceRepo, "hash-object", "-w", blobPath).Output()
	if err != nil {
		t.Fatalf("hash blob: %v", err)
	}
	blob := strings.TrimSpace(string(out))
	runGitAuthored(t, sourceRepo, "tag", "blob-tag", blob)
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync(context.Background(), "ws-1", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatal(err)
	}

	_, err = cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: "refs/tags/blob-tag",
		AgentName: "reviewer", TaskID: "blob-task",
	})
	if got := CheckoutErrorKindOf(err); got != CheckoutErrorInvalidRef {
		t.Fatalf("wrong-object error kind = %q, want %q: %v", got, CheckoutErrorInvalidRef, err)
	}
	assertTransientRefsEmpty(t, cache.Lookup("ws-1", sourceRepo))
}

func TestExplicitMutableRefDoesNotUseStaleCacheOnRemoteFailure(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	branch := currentBranch(t, sourceRepo)
	barePath := cache.Lookup("ws-1", sourceRepo)
	runGitAuthored(t, barePath, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

	_, err := cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: branch,
		AgentName: "reviewer", TaskID: "remote-failure",
	})
	if got := CheckoutErrorKindOf(err); got != CheckoutErrorRemote {
		t.Fatalf("remote failure kind = %q, want %q: %v", got, CheckoutErrorRemote, err)
	}
}

func TestInvalidRefIsRejectedBeforeRemoteAccess(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	barePath := cache.Lookup("ws-1", sourceRepo)
	runGitAuthored(t, barePath, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

	_, err := cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: "deadbeef",
		AgentName: "reviewer", TaskID: "invalid-ref",
	})
	if got := CheckoutErrorKindOf(err); got != CheckoutErrorInvalidRef {
		t.Fatalf("invalid ref kind = %q, want %q: %v", got, CheckoutErrorInvalidRef, err)
	}
}

func TestDefaultCheckoutMayUseStaleCacheOnRemoteFailure(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	want := gitHead(t, sourceRepo)
	barePath := cache.Lookup("ws-1", sourceRepo)
	runGitAuthored(t, barePath, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

	result := createCheckoutAtRef(t, cache, sourceRepo, "", "stale-default")
	if got := gitHead(t, result.Path); got != want {
		t.Fatalf("default stale checkout HEAD = %s, want cached %s", got, want)
	}
}

func TestConcurrentExactCheckoutsNeverCrossCommits(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	refs := []struct {
		ref    string
		taskID string
	}{{"concurrent/a", "conca111"}, {"concurrent/b", "concb222"}}
	wants := make(map[string]string, len(refs))
	for _, checkout := range refs {
		runGitAuthored(t, sourceRepo, "checkout", "-b", checkout.ref)
		addEmptyCommit(t, sourceRepo, checkout.ref)
		wants[checkout.ref] = gitHead(t, sourceRepo)
		runGitAuthored(t, sourceRepo, "checkout", "-")
	}

	type outcome struct {
		ref  string
		head string
		err  error
	}
	results := make(chan outcome, len(refs))
	var start sync.WaitGroup
	start.Add(1)
	for _, checkout := range refs {
		checkout := checkout
		go func() {
			start.Wait()
			result, err := cache.CreateWorktree(context.Background(), WorktreeParams{
				WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: checkout.ref,
				AgentName: "reviewer", TaskID: checkout.taskID,
			})
			if err != nil {
				results <- outcome{ref: checkout.ref, err: err}
				return
			}
			results <- outcome{ref: checkout.ref, head: gitHead(t, result.Path)}
		}()
	}
	start.Done()
	for range refs {
		result := <-results
		if result.err != nil {
			t.Fatalf("checkout %s: %v", result.ref, result.err)
		}
		if result.head != wants[result.ref] {
			t.Fatalf("checkout %s HEAD = %s, want %s", result.ref, result.head, wants[result.ref])
		}
	}
	assertTransientRefsEmpty(t, cache.Lookup("ws-1", sourceRepo))
}

func TestCanceledCheckoutDoesNotWaitForRepoLock(t *testing.T) {
	t.Parallel()
	sourceRepo, cache := syncedTestCache(t)
	barePath := cache.Lookup("ws-1", sourceRepo)
	lockHeld := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_ = cache.WithRepoLock(barePath, func() error {
			close(lockHeld)
			<-release
			return nil
		})
	}()
	<-lockHeld

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := cache.CreateWorktree(ctx, WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(),
		AgentName: "reviewer", TaskID: "canceled-lock",
	})
	close(release)
	if got := CheckoutErrorKindOf(err); got != CheckoutErrorCanceled || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lock error = %v (kind %q), want context cancellation", err, got)
	}
}

func syncedTestCache(t *testing.T) (string, *Cache) {
	t.Helper()
	sourceRepo := createTestRepo(t)
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync(context.Background(), "ws-1", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatalf("sync cache: %v", err)
	}
	return sourceRepo, cache
}

func createCheckoutAtRef(t *testing.T, cache *Cache, sourceRepo, ref, taskID string) *WorktreeResult {
	t.Helper()
	result, err := cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: sourceRepo, WorkDir: t.TempDir(), Ref: ref,
		AgentName: "reviewer", TaskID: taskID,
	})
	if err != nil {
		t.Fatalf("checkout %q: %v (cause: %v)", ref, err, errors.Unwrap(err))
	}
	return result
}

func currentBranch(t *testing.T, repoPath string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repoPath, "branch", "--show-current").Output()
	if err != nil {
		t.Fatalf("current branch: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func assertTransientRefsEmpty(t *testing.T, barePath string) {
	t.Helper()
	out, err := exec.Command("git", "-C", barePath, "for-each-ref", "--format=%(refname)", transientRefNamespace).Output()
	if err != nil {
		t.Fatalf("list transient refs: %v", err)
	}
	if refs := strings.TrimSpace(string(out)); refs != "" {
		t.Fatalf("transient refs leaked:\n%s", refs)
	}
}
