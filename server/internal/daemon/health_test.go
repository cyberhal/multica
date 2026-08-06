package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
)

func TestHealthHandlerReportsCLIVersionAndActiveTaskCount(t *testing.T) {
	t.Parallel()

	d := &Daemon{
		cfg: Config{
			CLIVersion:    "v9.9.9",
			DaemonID:      "daemon-test",
			DeviceName:    "dev",
			ServerBaseURL: "http://localhost:8080",
		},
		workspaces: map[string]*workspaceState{},
		logger:     slog.Default(),
	}
	d.activeTasks.Store(3)
	d.ready.Store(true) // preflight done -> status should be "running"

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	d.healthHandler(time.Now()).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	// Decode into a raw map so the test locks in the exact wire-level JSON
	// keys — the desktop TS client depends on snake_case (cli_version,
	// active_task_count), so a silent struct-tag rename must fail here.
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw response: %v", err)
	}
	if got, want := raw["cli_version"], "v9.9.9"; got != want {
		t.Errorf("cli_version key: got %v, want %q", got, want)
	}
	// JSON numbers decode to float64 through map[string]any.
	if got, want := raw["active_task_count"], float64(3); got != want {
		t.Errorf("active_task_count key: got %v, want %v", got, want)
	}
	if got, want := raw["status"], "running"; got != want {
		t.Errorf("status key: got %v, want %q", got, want)
	}
	// The desktop relies on the `os` key (runtime.GOOS) to detect a daemon it
	// can't manage (e.g. Linux-in-WSL behind a Windows desktop). A rename or
	// drop would silently re-break #3916, so lock both the key and its value.
	if got, want := raw["os"], runtime.GOOS; got != want {
		t.Errorf("os key: got %v, want %q", got, want)
	}

	// Also round-trip into the typed struct as a separate check that the
	// field values match, independent of key naming.
	var resp HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode typed response: %v", err)
	}
	if resp.CLIVersion != "v9.9.9" {
		t.Errorf("CLIVersion: got %q, want %q", resp.CLIVersion, "v9.9.9")
	}
	if resp.ActiveTaskCount != 3 {
		t.Errorf("ActiveTaskCount: got %d, want 3", resp.ActiveTaskCount)
	}
}

// TestHealthHandlerReportsStartingUntilReady pins the liveness/readiness split:
// the health server binds and answers before preflight finishes, but it must
// report "starting" until d.ready is set, and only then "running". Otherwise a
// slow or failing preflight would be misreported to `daemon start` (and the
// desktop) as a fully started daemon.
func TestHealthHandlerReportsStartingUntilReady(t *testing.T) {
	t.Parallel()

	d := &Daemon{
		cfg:        Config{CLIVersion: "v1.0.0"},
		workspaces: map[string]*workspaceState{},
		logger:     slog.Default(),
	}
	handler := d.healthHandler(time.Now())

	readStatus := func() string {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		var resp HealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return resp.Status
	}

	if got := readStatus(); got != "starting" {
		t.Fatalf("status before ready: got %q, want \"starting\"", got)
	}

	d.ready.Store(true)

	if got := readStatus(); got != "running" {
		t.Fatalf("status after ready: got %q, want \"running\"", got)
	}
}

func TestHealthHandlerActiveTaskCountTracksCounter(t *testing.T) {
	t.Parallel()

	d := &Daemon{
		cfg:        Config{CLIVersion: "v1.0.0"},
		workspaces: map[string]*workspaceState{},
		logger:     slog.Default(),
	}
	handler := d.healthHandler(time.Now())

	// Simulate the pollLoop increment/decrement protocol.
	d.activeTasks.Add(1)
	d.activeTasks.Add(1)
	assertActiveTaskCount(t, handler, 2)

	d.activeTasks.Add(-1)
	assertActiveTaskCount(t, handler, 1)

	d.activeTasks.Add(-1)
	assertActiveTaskCount(t, handler, 0)
}

func TestShutdownHandlerPostCancelsDaemonContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &Daemon{cancelFunc: cancel}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/shutdown", nil)
	d.shutdownHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("daemon context was not cancelled after POST /shutdown")
	}
}

func TestShutdownHandlerRejectsNonPost(t *testing.T) {
	t.Parallel()

	cancelled := false
	d := &Daemon{cancelFunc: func() { cancelled = true }}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/shutdown", nil)
	d.shutdownHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
	// Give the handler's deferred cancel goroutine a moment to fire
	// in case a bug causes it to run anyway.
	time.Sleep(10 * time.Millisecond)
	if cancelled {
		t.Fatal("GET request should not trigger cancellation")
	}
}

func TestHealthHandlerRespondsWhileTaskRepoLookupWaits(t *testing.T) {
	const workspaceID = "ws-health"
	const repoURL = "https://github.com/org/repo.git"
	cache := newBlockingLookupRepoCache("/cache/org/repo.git")
	d := &Daemon{
		cfg: Config{CLIVersion: "v1.0.0"},
		workspaces: map[string]*workspaceState{
			workspaceID: {
				workspaceID: workspaceID,
				runtimeIDs:  []string{"rt-1"},
			},
		},
		repoCache: cache,
		logger:    slog.Default(),
	}
	defer cache.release()

	registerDone := make(chan struct{})
	go func() {
		d.prewarmTaskRepos(workspaceID, []RepoData{{URL: repoURL}})
		close(registerDone)
	}()
	cache.waitForLookup(t)

	rec := httptest.NewRecorder()
	healthDone := make(chan struct{})
	go func() {
		d.healthHandler(time.Now()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		close(healthDone)
	}()

	select {
	case <-healthDone:
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("/health blocked behind task repo cache lookup")
	}

	cache.release()
	select {
	case <-registerDone:
	case <-time.After(time.Second):
		t.Fatal("prewarmTaskRepos did not unblock after repo lookup finished")
	}
}

func TestRepoCheckoutUsesTaskScopedProjectRefByDefault(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	token := registerRepoCheckoutTestCapability(t, d, workspaceID, repoURL, "release/v2", false)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	d.repoCheckoutHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := cache.lastCreateParams().Ref; got != "release/v2" {
		t.Fatalf("CreateWorktree Ref = %q, want release/v2", got)
	}
}

func TestRepoCheckoutExplicitRefOverridesProjectDefault(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	token := registerRepoCheckoutTestCapability(t, d, workspaceID, repoURL, "release/v2", false)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`","ref":"hotfix"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	d.repoCheckoutHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := cache.lastCreateParams().Ref; got != "hotfix" {
		t.Fatalf("CreateWorktree Ref = %q, want explicit hotfix", got)
	}
}

func TestRepoCheckoutMapsClassifiedErrorsWithoutLeakingDiagnostics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"invalid", &repocache.CheckoutError{Kind: repocache.CheckoutErrorInvalidRef}, http.StatusBadRequest, "invalid checkout ref\n"},
		{"missing", &repocache.CheckoutError{Kind: repocache.CheckoutErrorRefNotFound}, http.StatusNotFound, "requested ref was not found\n"},
		{"remote", &repocache.CheckoutError{Kind: repocache.CheckoutErrorRemote}, http.StatusBadGateway, "could not fetch requested ref\n"},
		{"canceled", &repocache.CheckoutError{Kind: repocache.CheckoutErrorCanceled}, http.StatusRequestTimeout, "repo checkout canceled\n"},
		{"internal", errors.New("secret remote output at /cache/private/repo.git"), http.StatusInternalServerError, "repo checkout failed\n"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const workspaceID = "ws-checkout"
			const repoURL = "https://github.com/org/repo.git"
			cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git", createErr: test.err}
			d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
			token := registerRepoCheckoutTestCapability(t, d, workspaceID, repoURL, "", false)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`"}`))
			req.Header.Set("Authorization", "Bearer "+token)
			d.repoCheckoutHandler().ServeHTTP(rec, req)

			if rec.Code != test.status || rec.Body.String() != test.message {
				t.Fatalf("response = %d %q, want %d %q", rec.Code, rec.Body.String(), test.status, test.message)
			}
			if strings.Contains(rec.Body.String(), "/cache/") || strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("response leaked internal diagnostics: %q", rec.Body.String())
			}
		})
	}
}

func TestRepoCheckoutRejectsInvalidRefBeforeColdCacheReadiness(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		defaultRef string
		bodyRef    string
	}{
		{"explicit", "", `,"ref":"deadbeef"`},
		{"project default", "deadbeef", ""},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const workspaceID = "ws-cold-invalid"
			const repoURL = "https://github.com/org/repo.git"
			var refreshCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				refreshCalls.Add(1)
			}))
			t.Cleanup(srv.Close)
			cache := &guardRepoCache{}
			d := &Daemon{
				cfg: Config{CLIVersion: "v1.0.0"}, client: NewClient(srv.URL), repoCache: cache,
				workspaces: map[string]*workspaceState{workspaceID: newWorkspaceState(workspaceID, nil, "", nil)},
				logger:     slog.Default(),
			}
			token := registerRepoCheckoutTestCapability(t, d, workspaceID, repoURL, test.defaultRef, false)
			rec := httptest.NewRecorder()
			body := `{"url":"` + repoURL + `"` + test.bodyRef + `}`
			req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			d.repoCheckoutHandler().ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest || rec.Body.String() != "invalid checkout ref\n" {
				t.Fatalf("response = %d %q, want invalid-ref 400", rec.Code, rec.Body.String())
			}
			if refreshCalls.Load() != 0 || cache.lookupCalls.Load() != 0 || cache.syncCalls.Load() != 0 || cache.createCalls.Load() != 0 {
				t.Fatalf("invalid ref reached readiness: refresh=%d lookup=%d sync=%d create=%d",
					refreshCalls.Load(), cache.lookupCalls.Load(), cache.syncCalls.Load(), cache.createCalls.Load())
			}
		})
	}
}

func TestRepoCheckoutTaskRevocationCancelsRefreshGateWait(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &signalingRepoCache{
		recordingRepoCache: recordingRepoCache{lookupPath: "/cache/repo.git"},
		lookupSeen:         make(chan struct{}),
	}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	ws := d.workspaces[workspaceID]
	unlockRefresh, err := ws.lockRepoRefresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	unlocked := false
	defer func() {
		if !unlocked {
			unlockRefresh()
		}
	}()

	token, revoke, err := d.repoCheckoutCapabilities.register(
		context.Background(), workspaceID, "task-gate", t.TempDir(), "agent", false,
		[]RepoData{{URL: repoURL}},
	)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	handlerDone := make(chan struct{})
	go func() {
		d.repoCheckoutHandler().ServeHTTP(rec, req)
		close(handlerDone)
	}()
	select {
	case <-cache.lookupSeen:
	case <-time.After(time.Second):
		t.Fatal("checkout did not reach readiness gate")
	}

	revokeDone := make(chan struct{})
	go func() {
		revoke()
		close(revokeDone)
	}()
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		unlockRefresh()
		unlocked = true
		t.Fatal("task revocation did not cancel refresh-gate wait")
	}
	select {
	case <-revokeDone:
	case <-time.After(time.Second):
		unlockRefresh()
		unlocked = true
		t.Fatal("revocation remained blocked on checkout lease")
	}
	if rec.Code != http.StatusRequestTimeout || rec.Body.String() != "repo checkout canceled\n" {
		t.Fatalf("response = %d %q, want cancellation", rec.Code, rec.Body.String())
	}
}

func TestRepoCheckoutTaskRevocationCancelsBackendContext(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &cancelAwareRepoCache{started: make(chan struct{})}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	token, revoke, err := d.repoCheckoutCapabilities.register(
		context.Background(), workspaceID, "task-1", t.TempDir(), "agent", false,
		[]RepoData{{URL: repoURL}},
	)
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	handlerDone := make(chan struct{})
	go func() {
		d.repoCheckoutHandler().ServeHTTP(rec, req)
		close(handlerDone)
	}()
	select {
	case <-cache.started:
	case <-time.After(time.Second):
		t.Fatal("checkout backend did not start")
	}

	revokeDone := make(chan struct{})
	go func() {
		revoke()
		close(revokeDone)
	}()
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		t.Fatal("handler did not return after task revocation")
	}
	select {
	case <-revokeDone:
	case <-time.After(time.Second):
		t.Fatal("revocation did not observe checkout release")
	}
	if rec.Code != http.StatusRequestTimeout || rec.Body.String() != "repo checkout canceled\n" {
		t.Fatalf("response = %d %q, want cancellation", rec.Code, rec.Body.String())
	}
}

func TestRepoCheckoutUsesDaemonOwnedScope(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	workDir := t.TempDir()
	token, revoke, err := d.repoCheckoutCapabilities.register(
		context.Background(), workspaceID, "task-1", workDir, "Checkout Agent", true,
		[]RepoData{{URL: repoURL}},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(revoke)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	d.repoCheckoutHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	params := cache.lastCreateParams()
	canonicalWorkDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if !params.IsolatedGitMetadata || params.WorkspaceID != workspaceID || params.TaskID != "task-1" || params.AgentName != "Checkout Agent" || params.WorkDir != canonicalWorkDir {
		t.Fatalf("CreateWorktree params = %+v, want daemon-owned task scope", params)
	}
}

func TestRepoCheckoutRejectsLegacyAuthorityFields(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	token := registerRepoCheckoutTestCapability(t, d, workspaceID, repoURL, "", false)

	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"url":"` + repoURL + `","workdir":"/tmp/forged","checkout_mode":"isolated"}`)
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", body)
	req.Header.Set("Authorization", "Bearer "+token)
	d.repoCheckoutHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := cache.lastCreateParams(); got != (repocache.WorktreeParams{}) {
		t.Fatalf("legacy authority fields reached repo cache: %+v", got)
	}
}

func TestRepoCheckoutRejectsMalformedOrOversizedBody(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "trailing JSON", body: `{"url":"` + repoURL + `"}{}`},
		{name: "oversized", body: `{"url":"` + repoURL + `","ref":"` + strings.Repeat("x", maxRepoCheckoutRequestBytes) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
			d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
			token := registerRepoCheckoutTestCapability(t, d, workspaceID, repoURL, "", false)
			req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			d.repoCheckoutHandler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if got := cache.lastCreateParams(); got != (repocache.WorktreeParams{}) {
				t.Fatalf("invalid body reached repo cache: %+v", got)
			}
		})
	}
}

func TestRepoCheckoutRequiresActiveCapability(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	for _, tc := range []struct {
		name   string
		header string
	}{
		{name: "missing"},
		{name: "malformed", header: "Basic secret"},
		{name: "unknown", header: "Bearer unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
			d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
			req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`"}`))
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			d.repoCheckoutHandler().ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if got := cache.lastCreateParams(); got != (repocache.WorktreeParams{}) {
				t.Fatalf("unauthorized request reached repo cache: %+v", got)
			}
		})
	}
}

func TestRepoCheckoutRejectsRepoOutsideCapability(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	token := registerRepoCheckoutTestCapability(t, d, workspaceID, repoURL, "", false)
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"https://github.com/org/other.git"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	d.repoCheckoutHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if got := cache.lastCreateParams(); got != (repocache.WorktreeParams{}) {
		t.Fatalf("forbidden repo reached repo cache: %+v", got)
	}
}

func TestRepoCheckoutRejectsRevokedCapability(t *testing.T) {
	t.Parallel()

	const workspaceID = "ws-checkout"
	const repoURL = "https://github.com/org/repo.git"
	cache := &recordingRepoCache{lookupPath: "/cache/org/repo.git"}
	d := newRepoCheckoutTestDaemon(t, workspaceID, repoURL, cache)
	workDir := t.TempDir()
	token, revoke, err := d.repoCheckoutCapabilities.register(context.Background(), workspaceID, "task-1", workDir, "agent", false, []RepoData{{URL: repoURL}})
	if err != nil {
		t.Fatal(err)
	}
	revoke()
	req := httptest.NewRequest(http.MethodPost, "/repo/checkout", strings.NewReader(`{"url":"`+repoURL+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	d.repoCheckoutHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func registerRepoCheckoutTestCapability(t *testing.T, d *Daemon, workspaceID, repoURL, defaultRef string, isolated bool) string {
	t.Helper()
	token, revoke, err := d.repoCheckoutCapabilities.register(
		context.Background(), workspaceID, "task-1", t.TempDir(), "agent", isolated,
		[]RepoData{{URL: repoURL, Ref: defaultRef}},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(revoke)
	return token
}

func newRepoCheckoutTestDaemon(t *testing.T, workspaceID, repoURL string, cache repoCacheBackend) *Daemon {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/daemon/workspaces/"+workspaceID+"/repos" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(WorkspaceReposResponse{
			WorkspaceID:  workspaceID,
			Repos:        []RepoData{{URL: repoURL}},
			ReposVersion: "v1",
		})
	}))
	t.Cleanup(srv.Close)
	return &Daemon{
		cfg:       Config{CLIVersion: "v1.0.0"},
		client:    NewClient(srv.URL),
		repoCache: cache,
		workspaces: map[string]*workspaceState{
			workspaceID: newWorkspaceState(workspaceID, nil, "", nil),
		},
		logger: slog.Default(),
	}
}

type blockingLookupRepoCache struct {
	path          string
	lookupSeen    chan struct{}
	releaseLookup chan struct{}
	releaseOnce   sync.Once
}

func newBlockingLookupRepoCache(path string) *blockingLookupRepoCache {
	return &blockingLookupRepoCache{
		path:          path,
		lookupSeen:    make(chan struct{}),
		releaseLookup: make(chan struct{}),
	}
}

func (c *blockingLookupRepoCache) Lookup(_, _ string) string {
	select {
	case <-c.lookupSeen:
	default:
		close(c.lookupSeen)
	}
	<-c.releaseLookup
	return c.path
}

func (c *blockingLookupRepoCache) Sync(context.Context, string, []repocache.RepoInfo) error {
	return nil
}

func (c *blockingLookupRepoCache) WithRepoLock(_ string, fn func() error) error {
	return fn()
}

func (c *blockingLookupRepoCache) CreateWorktree(context.Context, repocache.WorktreeParams) (*repocache.WorktreeResult, error) {
	return nil, nil
}

type recordingRepoCache struct {
	lookupPath string
	createErr  error
	mu         sync.Mutex
	params     []repocache.WorktreeParams
}

func (c *recordingRepoCache) Lookup(_, _ string) string {
	return c.lookupPath
}

func (c *recordingRepoCache) Sync(context.Context, string, []repocache.RepoInfo) error {
	return nil
}

func (c *recordingRepoCache) WithRepoLock(_ string, fn func() error) error {
	return fn()
}

func (c *recordingRepoCache) CreateWorktree(_ context.Context, params repocache.WorktreeParams) (*repocache.WorktreeResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.params = append(c.params, params)
	if c.createErr != nil {
		return nil, c.createErr
	}
	return &repocache.WorktreeResult{Path: params.WorkDir, BranchName: "agent/test"}, nil
}

func (c *recordingRepoCache) lastCreateParams() repocache.WorktreeParams {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.params) == 0 {
		return repocache.WorktreeParams{}
	}
	return c.params[len(c.params)-1]
}

type cancelAwareRepoCache struct {
	started chan struct{}
}

type guardRepoCache struct {
	lookupCalls atomic.Int32
	syncCalls   atomic.Int32
	createCalls atomic.Int32
}

func (c *guardRepoCache) Lookup(_, _ string) string {
	c.lookupCalls.Add(1)
	return ""
}

func (c *guardRepoCache) Sync(context.Context, string, []repocache.RepoInfo) error {
	c.syncCalls.Add(1)
	return nil
}

func (c *guardRepoCache) WithRepoLock(_ string, fn func() error) error { return fn() }

func (c *guardRepoCache) CreateWorktree(context.Context, repocache.WorktreeParams) (*repocache.WorktreeResult, error) {
	c.createCalls.Add(1)
	return nil, nil
}

type signalingRepoCache struct {
	recordingRepoCache
	lookupSeen chan struct{}
	lookupOnce sync.Once
}

func (c *signalingRepoCache) Lookup(workspaceID, url string) string {
	c.lookupOnce.Do(func() { close(c.lookupSeen) })
	return c.recordingRepoCache.Lookup(workspaceID, url)
}

func (c *cancelAwareRepoCache) Lookup(_, _ string) string { return "/cache/repo.git" }

func (c *cancelAwareRepoCache) Sync(context.Context, string, []repocache.RepoInfo) error {
	return nil
}

func (c *cancelAwareRepoCache) WithRepoLock(_ string, fn func() error) error { return fn() }

func (c *cancelAwareRepoCache) CreateWorktree(ctx context.Context, _ repocache.WorktreeParams) (*repocache.WorktreeResult, error) {
	close(c.started)
	<-ctx.Done()
	return nil, &repocache.CheckoutError{Kind: repocache.CheckoutErrorCanceled}
}

func (c *blockingLookupRepoCache) waitForLookup(t *testing.T) {
	t.Helper()
	select {
	case <-c.lookupSeen:
	case <-time.After(time.Second):
		t.Fatal("prewarmTaskRepos did not call repo lookup")
	}
}

func (c *blockingLookupRepoCache) release() {
	c.releaseOnce.Do(func() {
		close(c.releaseLookup)
	})
}

func assertActiveTaskCount(t *testing.T, h http.HandlerFunc, want int64) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	var resp HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ActiveTaskCount != want {
		t.Errorf("active_task_count: got %d, want %d", resp.ActiveTaskCount, want)
	}
}
