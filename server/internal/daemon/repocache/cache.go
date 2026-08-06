// Package repocache manages bare git clone caches for workspace repositories.
// The daemon uses these caches as the source for creating per-task worktrees.
package repocache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// gitEnv returns an environment for git subprocesses that contact remotes.
// It passes the full daemon environment so credential helpers (e.g. gh) can
// locate their config, and disables TTY prompting so auth failures produce
// clear errors instead of blocking on a non-existent terminal.
//
// safe.directory=* is set via GIT_CONFIG_* env vars so git trusts all
// directories regardless of ownership. The daemon manages its own bare
// caches and worktrees, so the ownership check adds no security value
// and breaks CI environments where the runner UID differs from the
// directory owner.
func gitEnv() []string {
	base := os.Environ()

	// Find the existing GIT_CONFIG_COUNT so we append at the next index
	// rather than overwriting any env-scoped git config (auth, URL
	// rewrites, extra headers, etc.).
	existing := 0
	for _, e := range base {
		if strings.HasPrefix(e, "GIT_CONFIG_COUNT=") {
			if n, err := strconv.Atoi(strings.TrimPrefix(e, "GIT_CONFIG_COUNT=")); err == nil {
				existing = n
			}
		}
	}

	idx := strconv.Itoa(existing)
	return append(base,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT="+strconv.Itoa(existing+1),
		"GIT_CONFIG_KEY_"+idx+"=safe.directory",
		"GIT_CONFIG_VALUE_"+idx+"=*",
	)
}

var agentGitExcludePatterns = []string{
	".agent_context",
	"CLAUDE.md",
	"AGENTS.md",
	".claude",
	".opencode",
	".deveco",
	"CODEBUDDY.md",
	".codebuddy",
}

const repoCacheGitTimeout = 10 * time.Minute

const maxRepoMetadataReadBytes = 1 << 20

func newGitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = gitEnv()
	configureGitCommandCancellation(cmd)
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

type gitRunner struct {
	ctx         context.Context
	noLazyFetch bool
	taskOwned   bool
	stableDir   *stableDirectory
}

func newGitRunner(ctx context.Context) gitRunner {
	return gitRunner{ctx: ctx}
}

func (r gitRunner) withoutLazyFetch() gitRunner {
	r.noLazyFetch = true
	return r
}

func (r gitRunner) forTaskOwnedRepo() gitRunner {
	r.taskOwned = true
	r.noLazyFetch = true
	return r
}

func (r gitRunner) withinStableDirectory(directory *stableDirectory) gitRunner {
	r.stableDir = directory
	return r
}

func (r gitRunner) withoutStableDirectory() gitRunner {
	r.stableDir = nil
	return r
}

func (r gitRunner) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := newGitCommand(ctx, args...)
	if r.taskOwned {
		cmd.Env = taskOwnedGitEnv()
	}
	if r.noLazyFetch {
		cmd.Env = setEnvValue(cmd.Env, "GIT_NO_LAZY_FETCH", "1")
	}
	return cmd
}

func taskOwnedGitEnv() []string {
	base := make([]string, 0, len(os.Environ())+11)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") {
			continue
		}
		base = append(base, entry)
	}
	return append(base,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_CONFIG_COUNT=3",
		"GIT_CONFIG_KEY_0=safe.directory",
		"GIT_CONFIG_VALUE_0=*",
		"GIT_CONFIG_KEY_1=core.hooksPath",
		"GIT_CONFIG_VALUE_1="+os.DevNull,
		"GIT_CONFIG_KEY_2=core.fsmonitor",
		"GIT_CONFIG_VALUE_2=false",
	)
}

func setEnvValue(env []string, key, value string) []string {
	prefix := key + "="
	for i, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func readFileLimited(path string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	contents, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(contents)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	return contents, nil
}

func (r gitRunner) combinedOutput(args ...string) ([]byte, error) {
	return r.combinedOutputWithTimeout(repoCacheGitTimeout, args...)
}

func (r gitRunner) combinedOutputWithTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	if r.stableDir != nil {
		if err := r.stableDir.verify(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(r.ctx, timeout)
	defer cancel()

	cmd := r.command(ctx, args...)
	out, err := cmd.CombinedOutput()
	if r.stableDir != nil {
		if stableErr := r.stableDir.verify(); stableErr != nil {
			return out, stableErr
		}
	}
	if ctx.Err() != nil {
		return out, fmt.Errorf("git command stopped: %w", ctx.Err())
	}
	return out, err
}

func (r gitRunner) output(args ...string) ([]byte, error) {
	return r.outputWithTimeout(repoCacheGitTimeout, args...)
}

func (r gitRunner) outputWithTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	if r.stableDir != nil {
		if err := r.stableDir.verify(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(r.ctx, timeout)
	defer cancel()

	cmd := r.command(ctx, args...)
	out, err := cmd.Output()
	if r.stableDir != nil {
		if stableErr := r.stableDir.verify(); stableErr != nil {
			return out, stableErr
		}
	}
	if ctx.Err() != nil {
		return out, fmt.Errorf("git command stopped: %w", ctx.Err())
	}
	return out, err
}

func (r gitRunner) run(args ...string) error {
	return r.runWithTimeout(repoCacheGitTimeout, args...)
}

func (r gitRunner) runWithTimeout(timeout time.Duration, args ...string) error {
	if r.stableDir != nil {
		if err := r.stableDir.verify(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(r.ctx, timeout)
	defer cancel()

	cmd := r.command(ctx, args...)
	err := cmd.Run()
	if r.stableDir != nil {
		if stableErr := r.stableDir.verify(); stableErr != nil {
			return stableErr
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("git command stopped: %w", ctx.Err())
	}
	return err
}

type repoMutex struct {
	token chan struct{}
}

func newRepoMutex() *repoMutex {
	lock := &repoMutex{token: make(chan struct{}, 1)}
	lock.token <- struct{}{}
	return lock
}

func (m *repoMutex) lock(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.token:
		return nil
	}
}

func (m *repoMutex) unlock() {
	m.token <- struct{}{}
}

// RepoInfo describes a repository to cache.
type RepoInfo struct {
	URL string
}

// CachedRepo describes a cached bare clone ready for worktree creation.
type CachedRepo struct {
	URL       string // remote URL
	LocalPath string // absolute path to the bare clone
}

// Cache manages bare git clones for workspace repositories.
type Cache struct {
	root   string // base directory for all caches (e.g. ~/multica_workspaces/.repos)
	logger *slog.Logger
	// repoLocks maps bare repo path → dedicated context-aware gate. Any mutating operation
	// on a given bare repo (clone, fetch, worktree add, ref update) must
	// hold its lock — git's own lockfiles (packed-refs.lock, config.lock,
	// worktree admin dirs) don't tolerate parallel mutations on the same
	// repo. Separate repos are independent and run concurrently.
	repoLocks sync.Map // barePath -> *repoMutex
	// checkoutLocks serializes the full classify/materialize/publish transaction
	// by canonical checkout path. Different repository URLs may share a basename
	// and therefore a destination even though their bare-cache locks differ. Its
	// reference-counted entries disappear after the last holder/waiter so task-ID
	// paths do not accumulate for the daemon lifetime.
	checkoutLocksMu sync.Mutex
	checkoutLocks   map[string]*checkoutLockEntry
}

type checkoutLockEntry struct {
	lock *repoMutex
	refs int
}

// New creates a new repo cache rooted at the given directory.
func New(root string, logger *slog.Logger) *Cache {
	return &Cache{root: root, logger: logger}
}

// lockForRepo returns the gate dedicated to the given bare repo path. See
// the Cache.repoLocks field comment for semantics.
func (c *Cache) lockForRepo(barePath string) *repoMutex {
	if l, ok := c.repoLocks.Load(barePath); ok {
		return l.(*repoMutex)
	}
	newLock := newRepoMutex()
	actual, _ := c.repoLocks.LoadOrStore(barePath, newLock)
	return actual.(*repoMutex)
}

func (c *Cache) acquireCheckoutLock(ctx context.Context, checkoutPath string) (func(), error) {
	c.checkoutLocksMu.Lock()
	if c.checkoutLocks == nil {
		c.checkoutLocks = make(map[string]*checkoutLockEntry)
	}
	entry := c.checkoutLocks[checkoutPath]
	if entry == nil {
		entry = &checkoutLockEntry{lock: newRepoMutex()}
		c.checkoutLocks[checkoutPath] = entry
	}
	entry.refs++
	c.checkoutLocksMu.Unlock()

	if err := entry.lock.lock(ctx); err != nil {
		c.releaseCheckoutLockReference(checkoutPath, entry)
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.lock.unlock()
			c.releaseCheckoutLockReference(checkoutPath, entry)
		})
	}, nil
}

func (c *Cache) releaseCheckoutLockReference(checkoutPath string, entry *checkoutLockEntry) {
	c.checkoutLocksMu.Lock()
	defer c.checkoutLocksMu.Unlock()
	entry.refs--
	if entry.refs == 0 && c.checkoutLocks[checkoutPath] == entry {
		delete(c.checkoutLocks, checkoutPath)
	}
}

// Sync ensures all repos for a workspace are cloned (or fetched if already cached).
// Repos no longer in the list are left in place (cheap to keep, avoids re-cloning
// if a repo is temporarily removed and re-added).
//
// Per-repo mutation serializes against CreateWorktree on the same bare path
// via lockForRepo. Different repos run sequentially within a single Sync call
// but concurrent Sync calls (different workspaces, or the same workspace
// re-synced while checkouts are running) do not block each other.
func (c *Cache) Sync(ctx context.Context, workspaceID string, repos []RepoInfo) error {
	runner := newGitRunner(ctx)
	wsDir := filepath.Join(c.root, workspaceID)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		return fmt.Errorf("create workspace cache dir: %w", err)
	}

	var firstErr error
	for _, repo := range repos {
		if repo.URL == "" {
			continue
		}
		barePath := filepath.Join(wsDir, bareDirName(repo.URL))

		repoLock := c.lockForRepo(barePath)
		if err := repoLock.lock(runner.ctx); err != nil {
			return err
		}
		if isBareRepo(barePath) {
			// Already cached — fetch latest.
			c.logger.Info("repo cache: fetching", "url", repo.URL, "path", barePath)
			if err := gitFetch(runner, barePath); err != nil {
				c.logger.Warn("repo cache: fetch failed", "url", repo.URL, "error", err)
				if firstErr == nil {
					firstErr = err
				}
			}
		} else {
			// Not cached — bare clone.
			c.logger.Info("repo cache: cloning", "url", repo.URL, "path", barePath)
			if err := gitCloneBare(runner, repo.URL, barePath); err != nil {
				c.logger.Error("repo cache: clone failed", "url", repo.URL, "error", err)
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		repoLock.unlock()
	}
	return firstErr
}

// Lookup returns the local bare clone path for a repo URL within a workspace.
// Returns "" if not cached.
func (c *Cache) Lookup(workspaceID, url string) string {
	barePath := filepath.Join(c.root, workspaceID, bareDirName(url))
	if isBareRepo(barePath) {
		return barePath
	}
	return ""
}

// WithRepoLock serializes caller-supplied mutations on a bare repo against all
// other same-repo operations that use the cache's lock (Sync, Fetch,
// CreateWorktree, and daemon GC maintenance).
func (c *Cache) WithRepoLock(barePath string, fn func() error) error {
	repoLock := c.lockForRepo(barePath)
	if err := repoLock.lock(context.Background()); err != nil {
		return err
	}
	defer repoLock.unlock()
	return fn()
}

// Fetch runs `git fetch origin` on a cached bare clone to get latest refs.
func (c *Cache) Fetch(barePath string) error {
	return c.WithRepoLock(barePath, func() error {
		return gitFetch(newGitRunner(context.Background()), barePath)
	})
}

// bareDirName returns a filesystem-safe, collision-free directory name for
// the bare clone of rawURL. The name is built from the host plus each
// path segment, joined by '+'. '+' is disallowed in GitHub and GitLab
// path segments, so two URLs produce the same name only if they point at
// the same repository on the same host.
//
// Examples:
//
//	https://github.com/org/my-repo.git           -> github.com+org+my-repo.git
//	git@github.com:org/my-repo                   -> github.com+org+my-repo.git
//	git@github.com:foo/bar-baz.git               -> github.com+foo+bar-baz.git
//	git@github.com:foo-bar/baz.git               -> github.com+foo-bar+baz.git
//	git@github.com:org/repo.git                  -> github.com+org+repo.git
//	git@gitlab.example.com:org/repo.git          -> gitlab.example.com+org+repo.git
//	ssh://git@gitlab.example.com:22/g/s/r.git    -> gitlab.example.com%3A22+g+s+r.git
//	git@gitlab.example.com-22:org/repo.git       -> gitlab.example.com-22+org+repo.git
//	my-repo                                      -> my-repo.git (bare name fallback)
func bareDirName(rawURL string) string {
	rawURL = strings.TrimRight(rawURL, "/")

	host, path := splitHostAndPath(rawURL)
	host = strings.ToLower(strings.TrimSpace(host))
	// Encode ':' as '%3A' so host:port is lossless. A naive ':'->'-' rewrite
	// would collapse `gitlab.example.com:22` onto a literal hostname
	// `gitlab.example.com-22`, reintroducing the silent wrong-remote class
	// this function exists to prevent. '%' is forbidden in valid hostnames
	// (RFC 952 / RFC 1123), and in GitHub/GitLab path segments, so the
	// encoded marker can never come from a legal input.
	host = strings.ReplaceAll(host, ":", "%3A")

	var parts []string
	if host != "" {
		parts = append(parts, host)
	}
	for _, seg := range strings.Split(path, "/") {
		if seg != "" {
			parts = append(parts, seg)
		}
	}

	name := strings.Join(parts, "+")
	if !strings.HasSuffix(name, ".git") {
		name += ".git"
	}
	if name == "" || name == ".git" {
		name = "repo.git"
	}
	return name
}

// splitHostAndPath extracts the host and path-with-namespace from the
// supported git URL forms:
//
//   - URL form (ssh://user@host[:port]/path, https://host/path) — returns
//     u.Host verbatim (may include :port) and u.Path without the leading slash.
//   - scp-style ([user@]host:path) — splits on the first ':' after the
//     optional 'user@'.
//   - Anything else (bare repo names, absolute filesystem paths) — returns
//     an empty host and the raw input as the path.
func splitHostAndPath(rawURL string) (host, path string) {
	if u, err := url.Parse(rawURL); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Host, strings.TrimPrefix(u.Path, "/")
	}
	s := rawURL
	if i := strings.Index(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.Index(s, ":"); i >= 0 {
		return s[:i], s[i+1:]
	}
	return "", s
}

// isBareRepo checks if a path looks like a bare git repository.
func isBareRepo(path string) bool {
	// A bare repo has a HEAD file at the root.
	_, err := os.Stat(filepath.Join(path, "HEAD"))
	return err == nil
}

// modernFetchRefspec is the remote-tracking refspec that keeps fetched heads
// out of the bare repo's refs/heads/* namespace. That namespace is reserved
// for per-task worktree branches created by `git worktree add -b ...`, and any
// mirror-style fetch that targets refs/heads/* can collide with those locked
// refs and abort the entire fetch.
const modernFetchRefspec = "+refs/heads/*:refs/remotes/origin/*"

func gitCloneBare(runner gitRunner, url, dest string) error {
	if out, err := runner.combinedOutput("clone", "--bare", url, dest); err != nil {
		// Clean up partial clone.
		os.RemoveAll(dest)
		return fmt.Errorf("git clone --bare: %s: %w", strings.TrimSpace(string(out)), err)
	}
	// `git clone --bare` populates refs/heads/* as a snapshot and defaults to
	// a mirror-style fetch refspec. Convert the bare repo to the standard
	// remote-tracking layout immediately so subsequent fetches write to
	// refs/remotes/origin/* and can't conflict with worktree-locked heads.
	if err := ensureRemoteTrackingLayout(runner, dest); err != nil {
		os.RemoveAll(dest)
		return fmt.Errorf("configure fetch refspec: %w", err)
	}
	return nil
}

// gitFetch runs `git fetch origin` on a bare cache, migrating its fetch
// refspec to the remote-tracking layout first if it's still using the legacy
// mirror-style layout from an older version of this package. After a
// successful fetch it also refreshes refs/remotes/origin/HEAD so a remote
// default-branch change (e.g. master→main on an existing repo) actually
// takes effect in getRemoteDefaultBranch. Plain `git fetch origin` never
// touches that symref on its own, so without this call an existing cache
// would keep basing new worktrees on the original default branch forever
// after the remote flipped.
func gitFetch(runner gitRunner, barePath string) error {
	if err := ensureRemoteTrackingLayout(runner, barePath); err != nil {
		return fmt.Errorf("ensure refspec: %w", err)
	}
	if err := runGitFetch(runner, barePath); err != nil {
		return err
	}
	// Refresh refs/remotes/origin/HEAD after every successful fetch.
	// set-head --auto is lightweight (a single ls-remote HEAD round-trip)
	// and non-fatal: if it fails we still have the step 2-5 fallbacks in
	// getRemoteDefaultBranch, but the modern-cache default-branch-change
	// path (the only path that can't be recovered any other way) relies
	// on this call.
	_ = runner.run("-C", barePath, "remote", "set-head", "origin", "--auto")
	return nil
}

// runGitFetch is the raw `git fetch origin` wrapper. Callers should go through
// gitFetch, which migrates legacy caches first.
func runGitFetch(runner gitRunner, barePath string) error {
	if out, err := runner.combinedOutput("-C", barePath, "fetch", "origin"); err != nil {
		return fmt.Errorf("git fetch: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// ensureRemoteTrackingLayout upgrades a bare repo from the legacy mirror
// refspec (+refs/heads/*:refs/heads/*) to the standard remote-tracking refspec
// (+refs/heads/*:refs/remotes/origin/*). It's idempotent: on an already-modern
// cache it's a single `git config --get` call. On legacy caches it rewrites
// the refspec, performs a backfill fetch to populate refs/remotes/origin/*,
// and runs `git remote set-head origin --auto` so getRemoteDefaultBranch can
// resolve the remote's default branch.
func ensureRemoteTrackingLayout(runner gitRunner, barePath string) error {
	cur, err := readFetchRefspec(runner, barePath)
	if err != nil {
		return err
	}
	if cur == modernFetchRefspec || cur == strings.TrimPrefix(modernFetchRefspec, "+") {
		return nil // already modern
	}
	if err := setFetchRefspec(runner, barePath, modernFetchRefspec); err != nil {
		return err
	}
	// Backfill refs/remotes/origin/* by fetching with the new refspec. This
	// writes to the origin/* namespace, so even worktree-locked refs/heads/*
	// branches can't collide.
	if err := runGitFetch(runner, barePath); err != nil {
		return fmt.Errorf("backfill fetch after refspec migration: %w", err)
	}
	// Set refs/remotes/origin/HEAD so getRemoteDefaultBranch can read it.
	// Non-fatal: if this fails we fall back to origin/main, origin/master.
	_ = runner.run("-C", barePath, "remote", "set-head", "origin", "--auto")
	return nil
}

// readFetchRefspec returns the current remote.origin.fetch config value, or
// the empty string if it's not set. Distinguishes "missing" (exit 1) from
// real git errors.
func readFetchRefspec(runner gitRunner, barePath string) (string, error) {
	out, err := runner.output("-C", barePath, "config", "--get", "remote.origin.fetch")
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return "", nil // key missing, not an error
		}
		return "", fmt.Errorf("read remote.origin.fetch: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func setFetchRefspec(runner gitRunner, barePath, refspec string) error {
	out, err := runner.combinedOutput("-C", barePath, "config", "remote.origin.fetch", refspec)
	if err != nil {
		return fmt.Errorf("set remote.origin.fetch: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// WorktreeParams holds inputs for creating a worktree from a cached bare clone.
type WorktreeParams struct {
	WorkspaceID         string // workspace that owns the repo
	RepoURL             string // remote URL to look up in the cache
	WorkDir             string // parent directory for the worktree (e.g. task workdir)
	Ref                 string // optional branch, tag, or commit to base the worktree on
	AgentName           string // for branch naming
	TaskID              string // for branch naming uniqueness
	CoAuthoredByEnabled bool   // install prepare-commit-msg hook for Co-authored-by trailer
	// IsolatedGitMetadata creates a local clone whose .git directory lives
	// inside WorkDir instead of a linked worktree whose gitdir lives under the
	// shared cache. SRT tasks on macOS/Linux and non-SRT Linux Codex tasks need
	// this because their workspace-write boundary cannot grant write access to
	// linked metadata under the daemon-owned cache (multica-ai/multica#2925).
	IsolatedGitMetadata bool
}

// WorktreeResult describes a successfully created worktree.
type WorktreeResult struct {
	Path       string `json:"path"`        // absolute path to the worktree
	BranchName string `json:"branch_name"` // git branch created for this worktree
}

// CreateWorktree looks up the bare cache for a repo, fetches latest, and creates
// a git worktree in the agent's working directory. If a worktree already exists
// at the target path (reused environment), it updates the existing worktree to
// the latest remote default branch instead of failing.
func (c *Cache) CreateWorktree(ctx context.Context, params WorktreeParams) (_ *WorktreeResult, retErr error) {
	runner := newGitRunner(ctx)
	defer func() {
		retErr = checkoutMaterializationError(runner.ctx, retErr)
	}()
	requested, err := parseRequestedRef(params.Ref)
	if err != nil {
		return nil, err
	}
	barePath := c.Lookup(params.WorkspaceID, params.RepoURL)
	if barePath == "" {
		return nil, fmt.Errorf("repo not found in cache: %s (workspace: %s)", params.RepoURL, params.WorkspaceID)
	}
	worktreePath, err := resolveCheckoutPath(params.WorkDir, params.RepoURL)
	if err != nil {
		return nil, err
	}
	releaseCheckoutLock, err := c.acquireCheckoutLock(runner.ctx, worktreePath)
	if err != nil {
		return nil, checkoutCanceled(err)
	}
	defer releaseCheckoutLock()

	// Serialize concurrent CreateWorktree calls on the same bare repo. Git's
	// own lockfiles (packed-refs.lock, config.lock, worktree admin dirs)
	// can't tolerate parallel fetch + worktree mutations on the same repo.
	repoLock := c.lockForRepo(barePath)
	if err := repoLock.lock(runner.ctx); err != nil {
		return nil, checkoutCanceled(err)
	}
	defer repoLock.unlock()

	// Fetch latest from origin. This also migrates the bare cache's refspec
	// to the modern remote-tracking layout on first run, so subsequent fetches
	// never collide with the refs/heads/agent/* branches that worktree creation
	// locks in this same bare repo.
	if requested.kind == requestedRefDefault {
		if err := gitFetch(runner, barePath); err != nil {
			// Non-fatal: preserve cached state and continue, but make the warning
			// loud enough that it's findable in the daemon log. The agent will
			// receive an older snapshot than the remote head.
			c.logger.Warn("repo checkout: fetch failed, agent will see possibly stale code",
				"url", params.RepoURL,
				"error", err,
			)
		}
	}

	// Determine the ref to base the worktree on. By default this is the remote's
	// default branch (resolved internally via getRemoteDefaultBranch, which walks
	// origin/HEAD → origin/main, origin/master → bare-HEAD hint into origin/<same>
	// → single-entry scan of origin/* → bare HEAD when origin/* is empty).
	// Callers may request a specific branch, tag, or commit so review/QA agents
	// can inspect the exact revision without trying to mutate the daemon-owned
	// worktree metadata themselves.
	materialized, err := materializeRequestedRef(runner, barePath, requested)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cleanupErr := materialized.close(); cleanupErr != nil {
			retErr = checkoutMaterializationError(runner.ctx, retErr)
			retErr = joinTransientCleanupError(retErr, cleanupErr)
		}
	}()
	baseRef := materialized.baseRef
	baseCommit := materialized.commit

	// Build branch name: agent/{sanitized-name}/{short-task-id}
	branchName := fmt.Sprintf("agent/%s/%s", sanitizeName(params.AgentName), shortID(params.TaskID))
	checkoutRunner := runner.forTaskOwnedRepo()

	// Once a workdir has moved to isolated metadata, keep using that safer
	// shape even if a later task comes from an older CLI or a different runtime
	// that omits the mode hint. This also makes provider transitions on a reused
	// workdir backward compatible.
	isolatedCheckout := c.isOwnedIsolatedCheckout(checkoutRunner, barePath, worktreePath, params.RepoURL)
	if isolatedCheckout {
		if err := verifyIsolatedCheckoutIdentity(checkoutRunner, barePath, worktreePath, worktreePath, params.RepoURL); err != nil {
			return nil, err
		}
	}
	linkedCheckout := isGitWorktree(worktreePath)
	if linkedCheckout {
		if err := verifyLinkedWorktreeIdentity(runner, barePath, worktreePath); err != nil {
			return nil, err
		}
	}
	if params.IsolatedGitMetadata || isolatedCheckout {
		if err := hydratePartialCheckoutCommit(runner, barePath, baseCommit); err != nil {
			return nil, err
		}
		actualBranch, err := c.createOrUpdateIsolatedCheckout(
			checkoutRunner,
			barePath,
			params.RepoURL,
			worktreePath,
			branchName,
			baseRef,
			baseCommit,
			params.CoAuthoredByEnabled,
		)
		if err != nil {
			return nil, fmt.Errorf("create isolated checkout: %w", err)
		}

		c.logger.Info("repo checkout: isolated checkout ready",
			"url", params.RepoURL,
			"path", worktreePath,
			"branch", actualBranch,
			"base", baseRef,
		)
		return &WorktreeResult{Path: worktreePath, BranchName: actualBranch}, nil
	}

	// If worktree already exists (reused environment from a prior task),
	// update it to the latest remote code instead of creating a new one.
	if linkedCheckout {
		actualBranch, err := updateExistingWorktree(runner, worktreePath, branchName, baseCommit)
		if err != nil {
			return nil, fmt.Errorf("update existing worktree: %w", err)
		}

		for _, pattern := range agentGitExcludePatterns {
			_ = excludeFromGit(runner, worktreePath, pattern)
		}

		// Install or remove the Co-authored-by hook based on the workspace
		// setting. The hook lives in the bare repo's shared hooks dir, so we
		// must actively remove it when disabled — otherwise a previously
		// installed hook keeps appending the trailer to every commit even
		// after the user toggles the setting off.
		if params.CoAuthoredByEnabled {
			if err := installCoAuthoredByHook(runner, worktreePath); err != nil {
				c.logger.Warn("repo checkout: install co-authored-by hook failed (non-fatal)", "error", err)
			}
		} else {
			if err := removeCoAuthoredByHook(runner, worktreePath); err != nil {
				c.logger.Warn("repo checkout: remove co-authored-by hook failed (non-fatal)", "error", err)
			}
		}

		c.logger.Info("repo checkout: existing worktree updated",
			"url", params.RepoURL,
			"path", worktreePath,
			"branch", actualBranch,
			"base", baseRef,
		)

		return &WorktreeResult{
			Path:       worktreePath,
			BranchName: actualBranch,
		}, nil
	}

	// Create a new worktree. createWorktree may rename the branch to avoid
	// collisions with stale per-task refs left over from previous runs.
	actualBranch, err := createWorktree(runner, barePath, worktreePath, branchName, baseCommit)
	if err != nil {
		return nil, fmt.Errorf("create worktree: %w", err)
	}

	// Exclude agent context files from git tracking.
	for _, pattern := range agentGitExcludePatterns {
		_ = excludeFromGit(runner, worktreePath, pattern)
	}

	// Install or remove the Co-authored-by hook based on the workspace
	// setting. See the existing-worktree branch above for why removal is
	// required when the setting is disabled.
	if params.CoAuthoredByEnabled {
		if err := installCoAuthoredByHook(runner, worktreePath); err != nil {
			c.logger.Warn("repo checkout: install co-authored-by hook failed (non-fatal)", "error", err)
		}
	} else {
		if err := removeCoAuthoredByHook(runner, worktreePath); err != nil {
			c.logger.Warn("repo checkout: remove co-authored-by hook failed (non-fatal)", "error", err)
		}
	}

	c.logger.Info("repo checkout: worktree created",
		"url", params.RepoURL,
		"path", worktreePath,
		"branch", actualBranch,
		"base", baseRef,
	)

	return &WorktreeResult{
		Path:       worktreePath,
		BranchName: actualBranch,
	}, nil
}

const (
	isolatedCheckoutConfigKey   = "multica.checkout-mode"
	isolatedCheckoutConfigValue = "isolated"
	isolatedCacheRemoteName     = "multica-cache"
)

// createOrUpdateIsolatedCheckout keeps Git metadata inside the task workdir.
// A fresh checkout copies objects without hardlinks. Existing v1 checkouts are
// upgraded in place before any mutating Git operation so their refs, commits,
// and worktree survive while every object inode becomes task-private.
func (c *Cache) createOrUpdateIsolatedCheckout(runner gitRunner, barePath, repoURL, checkoutPath, branchName, baseRef, baseCommit string, coAuthoredByEnabled bool) (string, error) {
	directory, openErr := openStableDirectory(checkoutPath)
	if openErr == nil {
		defer directory.Close()
		stableRunner := runner.withinStableDirectory(directory)
		stablePath := directory.canonicalPath
		if c.isOwnedIsolatedCheckout(stableRunner, barePath, checkoutPath, repoURL) {
			// This is the authoritative identity check. The outer classification
			// is only routing; another same-basename checkout may have appeared
			// before the stable O_NOFOLLOW handle was acquired.
			if err := verifyIsolatedCheckoutIdentity(stableRunner, barePath, checkoutPath, stablePath, repoURL); err != nil {
				return "", err
			}
			quarantinePath, err := moveCheckoutToQuarantine(directory, checkoutPath)
			if err != nil {
				return "", err
			}
			actualBranch, operationErr := func() (string, error) {
				migrated, err := ensurePrivateObjectStore(runner, barePath, checkoutPath, quarantinePath, repoURL)
				if err != nil {
					return "", err
				}
				if err := writeSafeIsolatedConfig(runner, barePath, quarantinePath, repoURL); err != nil {
					return "", err
				}
				if err := scrubGitRevisionOverrides(runner, quarantinePath); err != nil {
					return "", err
				}
				if migrated {
					if err := verifyAndMarkPrivateObjectStore(runner, checkoutPath, quarantinePath, repoURL); err != nil {
						return "", err
					}
				}
				if err := syncIsolatedCheckoutRefs(runner, barePath, quarantinePath, baseRef); err != nil {
					return "", err
				}
				actualBranch, err := updateExistingWorktree(runner, quarantinePath, branchName, baseCommit)
				if err != nil {
					return "", err
				}
				if err := deleteStaleAgentBranches(runner, quarantinePath, actualBranch); err != nil {
					c.logger.Warn("repo checkout: prune stale branches failed (non-fatal)", "error", err)
				}
				c.configureIsolatedCheckout(runner, quarantinePath, coAuthoredByEnabled)
				return actualBranch, nil
			}()
			restoreErr := restoreQuarantinedCheckout(checkoutPath)
			if operationErr != nil || restoreErr != nil {
				return "", errors.Join(operationErr, restoreErr)
			}
			return actualBranch, nil
		}
		if isGitWorktree(stablePath) {
			if err := removeLinkedWorktree(stableRunner, barePath, checkoutPath, stablePath); err != nil {
				return "", err
			}
		} else {
			return "", fmt.Errorf("checkout path already exists and is not a Multica isolated checkout: %s", checkoutPath)
		}
	} else if !errors.Is(openErr, os.ErrNotExist) {
		return "", openErr
	}
	if restored, err := recoverQuarantinedCheckout(checkoutPath); err != nil {
		return "", err
	} else if restored {
		return c.createOrUpdateIsolatedCheckout(runner, barePath, repoURL, checkoutPath, branchName, baseRef, baseCommit, coAuthoredByEnabled)
	}

	return c.createIsolatedCheckout(runner, barePath, repoURL, checkoutPath, branchName, baseRef, baseCommit, coAuthoredByEnabled)
}

func (c *Cache) configureIsolatedCheckout(runner gitRunner, checkoutPath string, coAuthoredByEnabled bool) {
	for _, pattern := range agentGitExcludePatterns {
		_ = excludeFromGit(runner, checkoutPath, pattern)
	}
	if coAuthoredByEnabled {
		if err := installCoAuthoredByHook(runner, checkoutPath); err != nil {
			c.logger.Warn("repo checkout: install co-authored-by hook failed (non-fatal)", "error", err)
		}
	} else if err := removeCoAuthoredByHook(runner, checkoutPath); err != nil {
		c.logger.Warn("repo checkout: remove co-authored-by hook failed (non-fatal)", "error", err)
	}
}

func removeLinkedWorktree(runner gitRunner, barePath, checkoutPath, stablePath string) error {
	if err := verifyLinkedWorktreeIdentity(runner, barePath, stablePath); err != nil {
		return err
	}
	quarantinePath, err := moveCheckoutToQuarantine(runner.stableDir, checkoutPath)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(quarantinePath); err != nil {
		return fmt.Errorf("remove retired linked worktree: %w", err)
	}
	if out, err := runner.withoutStableDirectory().combinedOutput("-C", barePath, "worktree", "prune", "--expire", "now"); err != nil {
		return fmt.Errorf("prune retired linked worktree: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func verifyLinkedWorktreeIdentity(runner gitRunner, barePath, checkoutPath string) error {
	out, err := runner.output("-C", checkoutPath, "rev-parse", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("resolve linked worktree common dir: %w", err)
	}
	commonDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(checkoutPath, commonDir)
	}
	if !sameResolvedPath(commonDir, barePath) {
		return fmt.Errorf("linked worktree common dir %s does not match cache %s", commonDir, barePath)
	}
	return nil
}

// sameResolvedPath reports whether a and b denote the same location after
// resolving to absolute, symlink-free, cleaned form. It is a path-equality
// check (not a same-device check): the migration guard uses it to confirm a
// linked worktree's git-common-dir really points at this cache bare repo
// before removing the worktree.
func sameResolvedPath(a, b string) bool {
	clean := func(path string) string {
		abs, err := filepath.Abs(path)
		if err == nil {
			path = abs
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
		return filepath.Clean(path)
	}
	return clean(a) == clean(b)
}

func (c *Cache) createIsolatedCheckout(runner gitRunner, barePath, repoURL, checkoutPath, branchName, baseRef, baseCommit string, coAuthoredByEnabled bool) (_ string, retErr error) {
	// Stage in a daemon-controlled sibling of the task workdir. The sibling is
	// outside the runtime's writable root but necessarily on the checkout's
	// filesystem, so final publication is one atomic rename even when the bare
	// cache is on a different volume.
	controlRoot, err := ensureCheckoutControlRoot(checkoutPath)
	if err != nil {
		return "", err
	}
	stagingPath, err := os.MkdirTemp(controlRoot, ".multica-isolated-clone-")
	if err != nil {
		return "", fmt.Errorf("create isolated checkout staging dir: %w", err)
	}
	defer func() {
		if stagingPath != "" {
			_ = os.RemoveAll(stagingPath)
		}
	}()
	markerPath := privateObjectMarkerPath(checkoutPath)
	published := false
	defer func() {
		if !published {
			_ = os.Remove(markerPath)
		}
	}()

	if out, err := runner.combinedOutput(
		"clone", "--local", "--no-hardlinks", "--no-checkout", "--no-tags",
		"--origin", isolatedCacheRemoteName,
		barePath, stagingPath,
	); err != nil {
		return "", fmt.Errorf("git clone --local --no-hardlinks: %s: %w", strings.TrimSpace(string(out)), err)
	}

	// Safe local configuration has to be installed before the first checkout.
	// A local clone does not inherit a partial cache's promisor settings, so the
	// daemon writes the real origin and promisor contract before missing blobs
	// can be materialized. The same writer scrubs task-controlled executable
	// config before every later reuse.
	if err := writeSafeIsolatedConfig(runner, barePath, stagingPath, repoURL); err != nil {
		return "", err
	}

	if out, err := runner.combinedOutput("-C", stagingPath, "checkout", "--detach", baseCommit); err != nil {
		return "", fmt.Errorf("git checkout --detach: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if err := deleteAllLocalBranches(runner, stagingPath); err != nil {
		return "", err
	}
	if err := syncIsolatedCheckoutRefs(runner, barePath, stagingPath, baseRef); err != nil {
		return "", err
	}

	actualBranch, err := checkoutNewBranch(runner, stagingPath, branchName, baseCommit)
	if err != nil {
		return "", err
	}
	c.configureIsolatedCheckout(runner, stagingPath, coAuthoredByEnabled)
	if err := verifyAndMarkPrivateObjectStore(runner, checkoutPath, stagingPath, repoURL); err != nil {
		return "", err
	}
	if err := os.Rename(stagingPath, checkoutPath); err != nil {
		return "", fmt.Errorf("publish isolated checkout: %w", err)
	}
	published = true
	stagingPath = ""
	return actualBranch, nil
}

func resolveCommit(runner gitRunner, repoPath, ref string) (string, error) {
	out, err := runner.output("-C", repoPath, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve checkout base %q: %w", ref, err)
	}
	commit := strings.TrimSpace(string(out))
	if commit == "" {
		return "", fmt.Errorf("resolve checkout base %q: empty commit", ref)
	}
	return commit, nil
}

func isIsolatedCheckout(runner gitRunner, path string) bool {
	info, err := os.Lstat(filepath.Join(path, ".git"))
	if err != nil || !info.IsDir() {
		return false
	}
	out, err := runner.output("config", "--no-includes", "--file", filepath.Join(path, ".git", "config"), "--get", isolatedCheckoutConfigKey)
	return err == nil && strings.TrimSpace(string(out)) == isolatedCheckoutConfigValue
}

// partialCloneFilter is the object filter a blobless partial clone is created
// with, and the value that has to be restored on any repository that inherits
// such a clone's incomplete object store.
const partialCloneFilter = "blob:none"

// hydratePartialCheckoutCommit resolves every blob needed for the selected
// tree while Git still runs against the daemon-owned cache and may use the
// daemon's credential configuration. Commands that later touch task-owned Git
// metadata disable lazy fetch and global configuration entirely.
func hydratePartialCheckoutCommit(runner gitRunner, barePath, commit string) error {
	if !isPartialClone(runner, barePath) {
		return nil
	}
	if out, err := runner.combinedOutput(
		"-C", barePath, "archive", "--format=tar", "--output="+os.DevNull, commit,
	); err != nil {
		return fmt.Errorf("hydrate isolated checkout tree: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// isPartialClone reports whether a repository was created as a partial clone,
// i.e. whether git will lazily fetch missing objects from its promisor remote.
func isPartialClone(runner gitRunner, repoPath string) bool {
	out, err := runner.outputWithTimeout(30*time.Second, "-C", repoPath, "config", "--get", "remote.origin.promisor")
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "true"
}

// syncIsolatedCheckoutRefs mirrors the cache's real origin/* and tag refs into
// the task-local repository. It also fetches the selected base ref directly so
// a reused checkout can move to a newly-fetched commit without depending on
// the cache after this function returns.
func syncIsolatedCheckoutRefs(runner gitRunner, barePath, checkoutPath, baseRef string) error {
	refspecs := []string{
		"+refs/remotes/origin/*:refs/remotes/origin/*",
		"+refs/tags/*:refs/tags/*",
	}
	args := []string{"-C", checkoutPath, "fetch", "--force", "--no-tags", barePath}
	args = append(args, refspecs...)
	if out, err := runner.combinedOutput(args...); err != nil {
		return fmt.Errorf("sync cache refs: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if out, err := runner.combinedOutput("-C", checkoutPath, "fetch", "--force", "--no-tags", barePath, baseRef); err != nil {
		return fmt.Errorf("fetch checkout base: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// deleteAllLocalBranches removes the heads copied from the bare cache into a
// fresh local clone. The clone is detached and has no task-created branches to
// preserve yet.
func deleteAllLocalBranches(runner gitRunner, repoPath string) error {
	return deleteLocalBranchesUnder(runner, repoPath, "refs/heads/", "")
}

// deleteStaleAgentBranches prunes branches left by earlier Multica tasks while
// preserving the current task branch and every user-created local branch.
func deleteStaleAgentBranches(runner gitRunner, repoPath, keepBranch string) error {
	return deleteLocalBranchesUnder(runner, repoPath, "refs/heads/agent/", "refs/heads/"+keepBranch)
}

func deleteLocalBranchesUnder(runner gitRunner, repoPath, namespace, keepRef string) error {
	out, err := runner.output("-C", repoPath, "for-each-ref", "--format=%(refname)", namespace)
	if err != nil {
		return fmt.Errorf("list local branches: %w", err)
	}
	for _, ref := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		ref = strings.TrimSpace(ref)
		if ref == "" || ref == keepRef {
			continue
		}
		if out, err := runner.combinedOutput("-C", repoPath, "update-ref", "-d", ref); err != nil {
			return fmt.Errorf("delete local branch %s: %s: %w", ref, strings.TrimSpace(string(out)), err)
		}
	}
	return nil
}

func checkoutNewBranch(runner gitRunner, repoPath, branchName, baseRef string) (string, error) {
	out, err := runner.combinedOutput("-C", repoPath, "checkout", "-b", branchName, baseRef)
	if err == nil {
		return branchName, nil
	}
	wrapped := fmt.Errorf("git checkout -b: %s: %w", strings.TrimSpace(string(out)), err)
	if !isBranchCollisionError(wrapped) {
		return "", wrapped
	}
	branchName = collisionBranchName(branchName)
	if out2, err2 := runner.combinedOutput("-C", repoPath, "checkout", "-b", branchName, baseRef); err2 != nil {
		return "", fmt.Errorf("git checkout -b (retry): %s: %w", strings.TrimSpace(string(out2)), err2)
	}
	return branchName, nil
}

// createWorktree creates a git worktree at the given path with a new branch.
// Returns the actual branch name used — which may differ from the requested
// branchName if a collision was resolved by appending a timestamp suffix.
func createWorktree(runner gitRunner, gitRoot, worktreePath, branchName, baseRef string) (string, error) {
	// Pre-check: if the worktree path already exists we would get a confusing
	// "already exists" error from `git worktree add` — which used to be
	// misclassified as a branch collision, causing the retry to leak branches
	// into the bare repo. Fail cleanly here instead. The caller is expected
	// to route reused workdirs through updateExistingWorktree via isGitWorktree.
	if _, err := os.Stat(worktreePath); err == nil {
		return "", fmt.Errorf("worktree path already exists and is not a valid git worktree: %s", worktreePath)
	}

	err := runWorktreeAdd(runner, gitRoot, worktreePath, branchName, baseRef)
	if err != nil && isBranchCollisionError(err) {
		// Branch name collision: append timestamp and retry once.
		branchName = collisionBranchName(branchName)
		err = runWorktreeAdd(runner, gitRoot, worktreePath, branchName, baseRef)
	}
	if err != nil {
		return "", err
	}
	return branchName, nil
}

func runWorktreeAdd(runner gitRunner, gitRoot, worktreePath, branchName, baseRef string) error {
	if out, err := runner.combinedOutput("-C", gitRoot, "worktree", "add", "-b", branchName, worktreePath, baseRef); err != nil {
		return fmt.Errorf("git worktree add: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// isBranchCollisionError returns true if err is specifically about a branch
// name already existing. Git's other "already exists" messages (notably path
// collisions from `git worktree add`) must NOT be treated as branch
// collisions, or the retry-with-suffix logic will leak branches while
// still failing on the original path collision.
func isBranchCollisionError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	// Git's message is "fatal: a branch named 'X' already exists".
	return strings.Contains(msg, "a branch named")
}

var branchCollisionCounter atomic.Uint64

func collisionBranchName(base string) string {
	return fmt.Sprintf("%s-%d-%d", base, time.Now().UnixNano(), branchCollisionCounter.Add(1))
}

// isGitWorktree checks if a path is an existing git worktree.
// Worktrees have a .git *file* (not directory) that points to the main repo.
func isGitWorktree(path string) bool {
	info, err := os.Lstat(filepath.Join(path, ".git"))
	return err == nil && info.Mode().IsRegular()
}

// updateExistingWorktree resets the worktree to a clean state and checks out a
// new branch from the default branch. The caller is responsible for fetching
// the bare cache beforehand (worktrees share the same object store).
// Returns the actual branch name used (may differ from input on collision).
func updateExistingWorktree(runner gitRunner, worktreePath, branchName, baseRef string) (string, error) {
	// Discard any leftover uncommitted changes from the previous task.
	if out, err := runner.combinedOutput("-C", worktreePath, "reset", "--hard"); err != nil {
		return "", fmt.Errorf("git reset --hard: %s: %w", strings.TrimSpace(string(out)), err)
	}

	// Clean untracked files (e.g. build artifacts from previous task).
	if out, err := runner.combinedOutput("-C", worktreePath, "clean", "-fd"); err != nil {
		return "", fmt.Errorf("git clean -fd: %s: %w", strings.TrimSpace(string(out)), err)
	}

	// Create a new branch from the resolved default-branch ref and switch to
	// it. baseRef is a ref path returned by getRemoteDefaultBranch — usually
	// "refs/remotes/origin/<branch>" but may be "refs/heads/<branch>" on a
	// legacy/migration-pending cache. Either form is valid as a checkout
	// startpoint.
	out, err := runner.combinedOutput("-C", worktreePath, "checkout", "-b", branchName, baseRef)
	if err == nil {
		return branchName, nil
	}
	wrapped := fmt.Errorf("git checkout -b: %s: %w", strings.TrimSpace(string(out)), err)
	if !isBranchCollisionError(wrapped) {
		return "", wrapped
	}
	// Branch name collision: append timestamp and retry once.
	branchName = collisionBranchName(branchName)
	if out2, err2 := runner.combinedOutput("-C", worktreePath, "checkout", "-b", branchName, baseRef); err2 != nil {
		return "", fmt.Errorf("git checkout -b (retry): %s: %w", strings.TrimSpace(string(out2)), err2)
	}
	return branchName, nil
}

// getRemoteDefaultBranch returns a ref path (e.g. "refs/remotes/origin/main")
// that points at the remote's default branch in a bare cache. The return value
// is usable directly as a `git worktree add` / `git checkout -b` startpoint.
//
// Resolution order:
//  1. refs/remotes/origin/HEAD (verified; set by `git remote set-head origin --auto`)
//  2. refs/remotes/origin/main, refs/remotes/origin/master (common defaults)
//  3. The bare repo's own HEAD mapped into refs/remotes/origin/<same name> —
//     `git clone --bare` sets HEAD to the remote's default, so this is a
//     reliable hint for custom default branches (trunk, develop, …) when
//     `git remote set-head --auto` failed to populate refs/remotes/origin/HEAD.
//  4. Scan refs/remotes/origin/* — returns a result ONLY when exactly one
//     non-HEAD ref exists. Multiple refs cannot be disambiguated from refname
//     order alone (git for-each-ref sorts alphabetically), so we refuse to
//     guess; returning a wrong default would silently base new agent work on
//     an arbitrary feature branch.
//  5. Legacy last-resort: the bare repo's own HEAD as a plain refs/heads/*
//     ref, for caches that haven't populated refs/remotes/origin/* at all
//     yet (e.g. a migration-pending cache whose backfill fetch failed).
//     Gated on refs/remotes/origin/* being completely empty so we don't fall
//     back to a stale snapshot when the cache has real remote-tracking refs
//     but we just can't pick between them.
//
// Returns "" only when none of the above resolve — which the caller treats
// as a hard error with a clear "cache has no usable refs" message.
func getRemoteDefaultBranch(runner gitRunner, barePath string) string {
	// 1) Primary: refs/remotes/origin/HEAD set by `git remote set-head
	//    origin --auto` during ensureRemoteTrackingLayout. Verify the
	//    target actually exists — a partial set-head or a manually-broken
	//    repo can leave a symref pointing at a deleted ref, and returning
	//    it here would later fail in `git worktree add` with a confusing
	//    "invalid reference" error.
	if out, err := runner.output("-C", barePath, "symbolic-ref", "refs/remotes/origin/HEAD"); err == nil {
		ref := strings.TrimSpace(string(out))
		if ref != "" {
			if err := runner.run("-C", barePath, "rev-parse", "--verify", ref); err == nil {
				return ref
			}
		}
	}
	// 2) Common default branch names under the origin namespace.
	for _, candidate := range []string{"refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if err := runner.run("-C", barePath, "rev-parse", "--verify", candidate); err == nil {
			return candidate
		}
	}
	// 3) Use the bare repo's own HEAD as a hint. `git clone --bare` sets HEAD
	//    to the remote's default branch, so this reliably identifies custom
	//    default branch names (trunk, develop, ...) when set-head --auto
	//    didn't populate refs/remotes/origin/HEAD. We only return when the
	//    matching origin/<name> exists, so we still pick up up-to-date code
	//    rather than a stale local head.
	bareRef := bareHeadBranch(runner, barePath)
	if bareRef != "" {
		originRef := "refs/remotes/origin/" + strings.TrimPrefix(bareRef, "refs/heads/")
		if err := runner.run("-C", barePath, "rev-parse", "--verify", originRef); err == nil {
			return originRef
		}
	}
	// 4) Scan refs/remotes/origin/* — return a result ONLY when there's
	//    exactly one non-HEAD candidate. Multiple candidates cannot be
	//    disambiguated from refname order alone; returning the alphabetically-
	//    first entry would silently base new agent work on a feature branch
	//    instead of the real default. Count entries here so step 5 can tell
	//    "legacy empty" apart from "ambiguous".
	originCount := 0
	var singleton string
	if out, err := runner.output("-C", barePath, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/"); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line == "refs/remotes/origin/HEAD" {
				continue
			}
			originCount++
			if singleton == "" {
				singleton = line
			}
		}
		if originCount == 1 {
			return singleton
		}
	}
	// 5) Last-resort fallback: legacy / migration-pending caches still have
	//    refs/heads/* and a bare HEAD from the mirror-style layout. Gate this
	//    on refs/remotes/origin/* being completely empty — if origin/* has
	//    multiple refs but none match bare HEAD, the cache is in an
	//    ambiguous state and returning the local head would mask the
	//    problem with a stale snapshot. Let the caller fail loudly instead.
	if originCount == 0 && bareRef != "" {
		return bareRef
	}
	return ""
}

// bareHeadBranch returns the bare repo's local HEAD ref (e.g.
// "refs/heads/main") if HEAD is a symbolic ref to an existing branch.
// Returns "" if HEAD is detached, missing, or points at a non-existent ref.
//
// Only used by getRemoteDefaultBranch as a last-resort fallback for caches
// that haven't successfully populated refs/remotes/origin/* yet. Healthy
// modern caches should never reach this path because origin/* resolution
// succeeds first.
func bareHeadBranch(runner gitRunner, barePath string) string {
	out, err := runner.output("-C", barePath, "symbolic-ref", "HEAD")
	if err != nil {
		return ""
	}
	ref := strings.TrimSpace(string(out))
	if ref == "" {
		return ""
	}
	if err := runner.run("-C", barePath, "rev-parse", "--verify", ref); err != nil {
		return ""
	}
	return ref
}

// multicaHookMarker is a sentinel comment embedded in every prepare-commit-msg
// hook installed by the daemon. removeCoAuthoredByHook uses it to recognize
// hooks it owns so it never deletes a hook installed by the user or another
// tool. Do not change without bumping the recognition logic.
const multicaHookMarker = "# multica:prepare-commit-msg:co-authored-by"

// daemonInstalledHookSignatures lists substrings that identify a
// prepare-commit-msg hook as one the daemon installed. removeCoAuthoredByHook
// treats a hook as Multica-owned if its content contains ANY of these
// substrings. The list deliberately includes the legacy comment that the
// daemon used before multicaHookMarker existed, so disabling the toggle on
// existing installations still cleans up old hooks seeded by previous daemon
// versions. Add to this list — never remove from it — so future tweaks to
// prepareCommitMsgHook keep recognizing every previously-shipped variant.
var daemonInstalledHookSignatures = []string{
	multicaHookMarker,
	"# Installed by the Multica daemon.",
}

// prepareCommitMsgHook is the prepare-commit-msg hook script that appends a
// Co-authored-by trailer for the Multica Agent to every commit message.
const prepareCommitMsgHook = `#!/bin/sh
# multica:prepare-commit-msg:co-authored-by
# Multica: add Co-authored-by trailer for the Multica Agent.
# Installed by the Multica daemon. Do not edit — it will be overwritten.

COMMIT_MSG_FILE="$1"
COMMIT_SOURCE="$2"

# Skip merge and squash commits.
case "$COMMIT_SOURCE" in
  merge|squash) exit 0 ;;
esac

TRAILER="Co-authored-by: multica-agent <github@multica.ai>"

# Don't add if already present.
if grep -qF "$TRAILER" "$COMMIT_MSG_FILE"; then
  exit 0
fi

# Use git interpret-trailers for proper formatting.
git interpret-trailers --in-place --trailer "$TRAILER" "$COMMIT_MSG_FILE"
`

// installCoAuthoredByHook installs a prepare-commit-msg git hook that appends
// a Co-authored-by trailer for the Multica Agent. The hook is installed in the
// git common directory (the bare repo for worktrees) so it applies to all
// worktrees created from this cache.
func installCoAuthoredByHook(runner gitRunner, worktreePath string) error {
	out, err := runner.output("-C", worktreePath, "rev-parse", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("resolve git common dir: %w", err)
	}
	commonDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(worktreePath, commonDir)
	}

	hooksDir := filepath.Join(commonDir, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return fmt.Errorf("create hooks dir: %w", err)
	}

	hookPath := filepath.Join(hooksDir, "prepare-commit-msg")
	if err := writeFileAtomically(hookPath, []byte(prepareCommitMsgHook), 0o755); err != nil {
		return fmt.Errorf("write prepare-commit-msg hook: %w", err)
	}
	return nil
}

// isDaemonInstalledHook reports whether a prepare-commit-msg hook on disk was
// installed by the Multica daemon (current or any previously released
// version). It returns false for hooks that don't carry any known daemon
// signature, so a user-installed hook at the same path is left alone.
func isDaemonInstalledHook(contents []byte) bool {
	body := string(contents)
	for _, sig := range daemonInstalledHookSignatures {
		if strings.Contains(body, sig) {
			return true
		}
	}
	return false
}

// removeCoAuthoredByHook removes the prepare-commit-msg hook installed by
// installCoAuthoredByHook. It only deletes the file when the content matches
// a known daemon signature (current marker or any previously released hook
// content), so a user-installed prepare-commit-msg hook is never touched.
// Returns nil when no hook is present or when an unrelated hook occupies
// the path.
func removeCoAuthoredByHook(runner gitRunner, worktreePath string) error {
	out, err := runner.output("-C", worktreePath, "rev-parse", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("resolve git common dir: %w", err)
	}
	commonDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(worktreePath, commonDir)
	}

	hookPath := filepath.Join(commonDir, "hooks", "prepare-commit-msg")
	contents, err := readFileLimited(hookPath, maxRepoMetadataReadBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read prepare-commit-msg hook: %w", err)
	}
	if !isDaemonInstalledHook(contents) {
		// Unrelated hook (user or third-party): leave it alone.
		return nil
	}
	if err := os.Remove(hookPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove prepare-commit-msg hook: %w", err)
	}
	return nil
}

// excludeFromGit adds a pattern to the worktree's .git/info/exclude file.
func excludeFromGit(runner gitRunner, worktreePath, pattern string) error {
	out, err := runner.output("-C", worktreePath, "rev-parse", "--git-dir")
	if err != nil {
		return fmt.Errorf("resolve git dir: %w", err)
	}

	gitDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(worktreePath, gitDir)
	}

	excludePath := filepath.Join(gitDir, "info", "exclude")

	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return fmt.Errorf("create info dir: %w", err)
	}

	existing, err := readFileLimited(excludePath, maxRepoMetadataReadBytes)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read exclude file: %w", err)
	}
	if strings.Contains(string(existing), pattern) {
		return nil
	}
	if len(existing)+len(pattern)+2 > maxRepoMetadataReadBytes {
		return fmt.Errorf("exclude file exceeds %d bytes", maxRepoMetadataReadBytes)
	}
	updated := append(append(existing, '\n'), pattern...)
	updated = append(updated, '\n')
	if err := writeFileAtomically(excludePath, updated, 0o644); err != nil {
		return fmt.Errorf("write exclude pattern: %w", err)
	}
	return nil
}

// repoNameFromURL extracts a short directory name from a git remote URL.
// e.g. "https://github.com/org/my-repo.git" → "my-repo"
func repoNameFromURL(url string) string {
	url = strings.TrimRight(url, "/")
	url = strings.TrimSuffix(url, ".git")

	if i := strings.LastIndex(url, "/"); i >= 0 {
		url = url[i+1:]
	}
	if i := strings.LastIndex(url, ":"); i >= 0 {
		url = url[i+1:]
		if j := strings.LastIndex(url, "/"); j >= 0 {
			url = url[j+1:]
		}
	}

	name := strings.TrimSpace(url)
	return name
}

var nonAlphanumeric = regexp.MustCompile(`[^a-z0-9]+`)

// sanitizeName produces a git-branch-safe name from a human-readable string.
func sanitizeName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = nonAlphanumeric.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 30 {
		s = s[:30]
		s = strings.TrimRight(s, "-")
	}
	if s == "" {
		s = "agent"
	}
	return s
}

// shortID returns the first 8 characters of a UUID string (dashes stripped).
func shortID(uuid string) string {
	s := strings.ReplaceAll(uuid, "-", "")
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
