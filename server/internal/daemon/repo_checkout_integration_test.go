package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
)

func TestRepoCheckoutEndpointMaterializesOnlyRequestedRepoForEverySRTRuntime(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Anthropic SRT checkout mode is supported on macOS and Linux")
	}

	requestedRepo := createDaemonTestRepo(t)
	unrequestedRepo := createDaemonTestRepo(t)
	cache := repocache.New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	const workspaceID = "workspace-srt-checkout"
	repos := []RepoData{{URL: requestedRepo}, {URL: unrequestedRepo}}
	if err := cache.Sync(context.Background(), workspaceID, []repocache.RepoInfo{
		{URL: requestedRepo},
		{URL: unrequestedRepo},
	}); err != nil {
		t.Fatal(err)
	}
	d := newIntegratedRepoCheckoutDaemon(t, workspaceID, repos, cache)

	for _, provider := range []string{"codex", "claude", "kimi", "grok"} {
		provider := provider
		t.Run(provider, func(t *testing.T) {
			workDir := t.TempDir()
			taskID := "task-srt-" + provider
			token, revoke, err := d.repoCheckoutCapabilities.register(
				context.Background(), workspaceID, taskID, workDir, provider,
				repoCheckoutModeFor(SandboxAnthropicSRT, provider, runtime.GOOS) == repoCheckoutModeIsolated,
				repos,
			)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(revoke)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":`+quotedJSON(t, requestedRepo)+`}`))
			request.Header.Set("Authorization", "Bearer "+token)
			d.repoCheckoutHandler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("checkout response = %d %q", recorder.Code, recorder.Body.String())
			}
			var result repocache.WorktreeResult
			if err := json.NewDecoder(recorder.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}

			gitInfo, err := os.Stat(filepath.Join(result.Path, ".git"))
			if err != nil || !gitInfo.IsDir() {
				t.Fatalf("SRT checkout .git must be task-local metadata: info=%v err=%v", gitInfo, err)
			}
			if got := integratedGitOutput(t, result.Path, "config", "--get", "multica.checkout-mode"); got != "isolated" {
				t.Fatalf("checkout mode = %q, want isolated", got)
			}
			if _, err := os.Stat(filepath.Join(result.Path, ".git", "objects", "info", "alternates")); !os.IsNotExist(err) {
				t.Fatalf("isolated checkout retained object alternates: %v", err)
			}

			integratedGit(t, result.Path, "status", "--short")
			integratedGit(t, result.Path, "checkout", "-b", provider+"-proof")
			proofPath := filepath.Join(result.Path, provider+"-proof.txt")
			if err := os.WriteFile(proofPath, []byte("private checkout\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			integratedGit(t, result.Path, "add", filepath.Base(proofPath))
			integratedGit(t, result.Path, "commit", "-m", provider+" SRT checkout proof")

			entries, err := os.ReadDir(workDir)
			if err != nil {
				t.Fatal(err)
			}
			materializedPath := ""
			if len(entries) == 1 {
				materializedPath, err = filepath.EvalSymlinks(filepath.Join(workDir, entries[0].Name()))
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(entries) != 1 || materializedPath != result.Path {
				t.Fatalf("task materialized paths = %v, want only requested checkout %q", entryNames(entries), result.Path)
			}
			unrequestedPath := filepath.Join(workDir, strings.TrimSuffix(filepath.Base(unrequestedRepo), ".git"))
			if _, err := os.Stat(unrequestedPath); !os.IsNotExist(err) {
				t.Fatalf("unrequested repo was materialized at %q: %v", unrequestedPath, err)
			}
		})
	}
}

func TestRepoCheckoutEndpointSelectsEveryBoundedRevisionKind(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("isolated checkout conformance is supported on macOS and Linux")
	}

	sourceRepo := createDaemonTestRepo(t)
	defaultBranch := integratedGitOutput(t, sourceRepo, "branch", "--show-current")
	defaultCommit := integratedGitOutput(t, sourceRepo, "rev-parse", "HEAD")
	integratedGit(t, sourceRepo, "checkout", "-b", "review/endpoint")
	integratedGit(t, sourceRepo, "commit", "--allow-empty", "-m", "branch endpoint")
	branchCommit := integratedGitOutput(t, sourceRepo, "rev-parse", "HEAD")
	integratedGit(t, sourceRepo, "commit", "--allow-empty", "-m", "tag endpoint")
	tagCommit := integratedGitOutput(t, sourceRepo, "rev-parse", "HEAD")
	integratedGit(t, sourceRepo, "tag", "endpoint-v1", tagCommit)
	integratedGit(t, sourceRepo, "commit", "--allow-empty", "-m", "full sha endpoint")
	fullSHACommit := integratedGitOutput(t, sourceRepo, "rev-parse", "HEAD")
	integratedGit(t, sourceRepo, "commit", "--allow-empty", "-m", "github pull endpoint")
	githubPullCommit := integratedGitOutput(t, sourceRepo, "rev-parse", "HEAD")
	integratedGit(t, sourceRepo, "update-ref", "refs/pull/17/head", githubPullCommit)
	integratedGit(t, sourceRepo, "commit", "--allow-empty", "-m", "gitlab merge request endpoint")
	gitlabMergeRequestCommit := integratedGitOutput(t, sourceRepo, "rev-parse", "HEAD")
	integratedGit(t, sourceRepo, "update-ref", "refs/merge-requests/23/head", gitlabMergeRequestCommit)
	integratedGit(t, sourceRepo, "checkout", defaultBranch)
	integratedGit(t, sourceRepo, "update-ref", "refs/heads/review/endpoint", branchCommit)

	cache := repocache.New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	const workspaceID = "workspace-ref-endpoint"
	repos := []RepoData{{URL: sourceRepo}}
	if err := cache.Sync(context.Background(), workspaceID, []repocache.RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatal(err)
	}
	d := newIntegratedRepoCheckoutDaemon(t, workspaceID, repos, cache)

	tests := []struct {
		name string
		ref  string
		want string
	}{
		{name: "default", want: defaultCommit},
		{name: "branch", ref: "review/endpoint", want: branchCommit},
		{name: "tag", ref: "refs/tags/endpoint-v1", want: tagCommit},
		{name: "full SHA", ref: fullSHACommit, want: fullSHACommit},
		{name: "GitHub pull", ref: "refs/pull/17/head", want: githubPullCommit},
		{name: "GitLab merge request", ref: "refs/merge-requests/23/head", want: gitlabMergeRequestCommit},
	}
	for index, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			workDir := t.TempDir()
			token, revoke, err := d.repoCheckoutCapabilities.register(
				context.Background(), workspaceID, "task-ref-"+test.name, workDir, "ref-proof", true, repos,
			)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(revoke)

			body := map[string]string{"url": sourceRepo}
			if test.ref != "" {
				body["ref"] = test.ref
			}
			rawBody, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(string(rawBody)))
			request.Header.Set("Authorization", "Bearer "+token)
			recorder := httptest.NewRecorder()
			d.repoCheckoutHandler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("checkout response = %d %q", recorder.Code, recorder.Body.String())
			}
			var result repocache.WorktreeResult
			if err := json.NewDecoder(recorder.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			if got := integratedGitOutput(t, result.Path, "rev-parse", "HEAD"); got != test.want {
				t.Fatalf("checkout HEAD = %s, want %s", got, test.want)
			}
			if refs := integratedGitOutput(t, cache.Lookup(workspaceID, sourceRepo), "for-each-ref", "--format=%(refname)", "refs/multica/checkouts/"); refs != "" {
				t.Fatalf("transient refs survived endpoint checkout %d:\n%s", index, refs)
			}
		})
	}
}

func newIntegratedRepoCheckoutDaemon(t *testing.T, workspaceID string, repos []RepoData, cache repoCacheBackend) *Daemon {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/api/daemon/workspaces/"+workspaceID+"/repos" {
			http.NotFound(w, request)
			return
		}
		if err := json.NewEncoder(w).Encode(WorkspaceReposResponse{WorkspaceID: workspaceID, Repos: repos, ReposVersion: "v1"}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return &Daemon{
		cfg:        Config{CLIVersion: "v1.0.0"},
		client:     NewClient(server.URL),
		repoCache:  cache,
		workspaces: map[string]*workspaceState{workspaceID: newWorkspaceState(workspaceID, nil, "", nil)},
		logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func quotedJSON(t *testing.T, value string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func integratedGit(t *testing.T, repoPath string, args ...string) {
	t.Helper()
	_ = integratedGitOutput(t, repoPath, args...)
}

func integratedGitOutput(t *testing.T, repoPath string, args ...string) string {
	t.Helper()
	commandArgs := append([]string{"-C", repoPath}, args...)
	command := exec.Command("git", commandArgs...)
	command.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Multica Test", "GIT_AUTHOR_EMAIL=multica@example.test",
		"GIT_COMMITTER_NAME=Multica Test", "GIT_COMMITTER_EMAIL=multica@example.test",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %s: %v", strings.Join(commandArgs, " "), output, err)
	}
	return strings.TrimSpace(string(output))
}

func entryNames(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
