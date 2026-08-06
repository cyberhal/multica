package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
)

// HealthResponse is returned by the daemon's local health endpoint.
type HealthResponse struct {
	Status string `json:"status"`
	PID    int    `json:"pid"`
	// OS is the daemon's runtime.GOOS. The desktop app compares it against its
	// own host OS to detect a daemon it cannot manage — e.g. a Windows desktop
	// reaching a Linux daemon inside WSL2 over localhost forwarding. The
	// lifecycle CLI (`daemon start/stop`) acts on the host process namespace,
	// so a foreign-OS daemon can't be started/stopped by the app even though
	// /health is reachable. See #3916.
	OS              string   `json:"os"`
	Uptime          string   `json:"uptime"`
	DaemonID        string   `json:"daemon_id"`
	DeviceName      string   `json:"device_name"`
	ServerURL       string   `json:"server_url"`
	CLIVersion      string   `json:"cli_version"`
	ActiveTaskCount int64    `json:"active_task_count"`
	Agents          []string `json:"agents"`
	// SkippedAgents maps a provider that WAS discovered on this machine to the
	// reason the last registration round dropped it (version undetectable,
	// below the minimum supported version). Purely diagnostic, and omitted when
	// empty so older consumers see no change.
	//
	// Without it, "CLI not installed" and "CLI installed but rejected" both
	// render as an absent runtime, which is what made GH #6077 unactionable for
	// the reporter (MUL-5439).
	SkippedAgents map[string]string `json:"skipped_agents,omitempty"`
	Workspaces    []healthWorkspace `json:"workspaces"`
}

type healthWorkspace struct {
	ID       string   `json:"id"`
	Runtimes []string `json:"runtimes"`
}

// listenHealth binds the health port. Returns the listener or an error if
// another daemon is already running (port taken).
func (d *Daemon) listenHealth() (net.Listener, error) {
	addr := fmt.Sprintf("127.0.0.1:%d", d.cfg.HealthPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("another daemon is already running on %s: %w", addr, err)
	}
	return ln, nil
}

// repoCheckoutRequest is the body of a POST /repo/checkout request.
type repoCheckoutRequest struct {
	URL string `json:"url"`
	Ref string `json:"ref,omitempty"`
}

const maxRepoCheckoutRequestBytes = 64 << 10

// healthHandler returns the /health HTTP handler. Extracted from serveHealth
// so tests can exercise it without spinning up a listener.
func (d *Daemon) healthHandler(startedAt time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		var wsList []healthWorkspace
		for id, ws := range d.workspaces {
			wsList = append(wsList, healthWorkspace{
				ID:       id,
				Runtimes: ws.runtimeIDs,
			})
		}
		d.mu.Unlock()

		agents := make([]string, 0, len(d.agents()))
		for name := range d.agents() {
			agents = append(agents, name)
		}

		// "starting" until preflight (PAT renew + initial workspace sync +
		// runtime registration) completes; "running" once the daemon can
		// actually claim tasks. The health port is bound before preflight for
		// liveness/diagnostics, so callers must not treat a reachable endpoint
		// as ready — they gate on this status. Consumers that only know
		// "running" (older CLI/desktop) safely treat "starting" as not-ready.
		status := "starting"
		if d.ready.Load() {
			status = "running"
		}

		resp := HealthResponse{
			Status:          status,
			PID:             os.Getpid(),
			OS:              runtime.GOOS,
			Uptime:          time.Since(startedAt).Truncate(time.Second).String(),
			DaemonID:        d.cfg.DaemonID,
			DeviceName:      d.cfg.DeviceName,
			ServerURL:       d.cfg.ServerBaseURL,
			CLIVersion:      d.cfg.CLIVersion,
			ActiveTaskCount: d.activeTasks.Load(),
			Agents:          agents,
			SkippedAgents:   d.skippedAgentsSnapshot(),
			Workspaces:      wsList,
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}
}

// shutdownHandler triggers a graceful daemon shutdown by cancelling the
// top-level context. Used by `multica daemon stop` so we don't depend on
// OS-signal delivery, which is unreliable on Windows once the daemon is
// spawned with DETACHED_PROCESS (no shared console with the stop caller).
// The listener is bound to 127.0.0.1 only, so only local processes can hit
// this endpoint.
func (d *Daemon) shutdownHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "shutting down"})
		if d.cancelFunc != nil {
			// Cancel asynchronously so the response flushes first; otherwise
			// srv.Close() races with the writer.
			go d.cancelFunc()
		}
	}
}

// serveHealth runs the health HTTP server on the given listener.
// Blocks until ctx is cancelled.
func (d *Daemon) serveHealth(ctx context.Context, ln net.Listener, startedAt time.Time) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", d.healthHandler(startedAt))
	mux.HandleFunc("/shutdown", d.shutdownHandler())
	mux.HandleFunc("/repo/checkout", d.repoCheckoutHandler())

	srv := &http.Server{Handler: mux}

	go func() {
		<-ctx.Done()
		srv.Close()
	}()

	d.logger.Info("health server listening", "addr", ln.Addr().String())
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		d.logger.Warn("health server error", "error", err)
	}
}

func (d *Daemon) repoCheckoutHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		bearer, ok := repoCheckoutBearer(r.Header.Get("Authorization"))
		if !ok {
			http.Error(w, errRepoCheckoutUnauthorized.Error(), http.StatusUnauthorized)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxRepoCheckoutRequestBytes)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var req repoCheckoutRequest
		if err := decoder.Decode(&req); err != nil {
			http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			http.Error(w, "invalid request body: expected one JSON object", http.StatusBadRequest)
			return
		}
		req.URL = strings.TrimSpace(req.URL)
		if req.URL == "" {
			http.Error(w, "url is required", http.StatusBadRequest)
			return
		}

		scope, defaultRef, releaseCheckout, err := d.repoCheckoutCapabilities.authorize(bearer, req.URL)
		if err != nil {
			statusCode := http.StatusUnauthorized
			if errors.Is(err, errRepoCheckoutForbidden) {
				statusCode = http.StatusForbidden
			}
			http.Error(w, err.Error(), statusCode)
			return
		}
		defer releaseCheckout()

		checkoutRef := req.Ref
		if checkoutRef == "" {
			checkoutRef = defaultRef
		}
		if err := repocache.ValidateCheckoutRef(checkoutRef); err != nil {
			d.logger.Warn("repo checkout rejected invalid ref", "url", req.URL)
			http.Error(w, "invalid checkout ref", http.StatusBadRequest)
			return
		}

		checkoutCtx, cancelCheckout := context.WithCancel(r.Context())
		stopTaskCancel := context.AfterFunc(scope.Context, cancelCheckout)
		defer func() {
			stopTaskCancel()
			cancelCheckout()
		}()

		if d.repoCache == nil {
			http.Error(w, "repo cache not initialized", http.StatusInternalServerError)
			return
		}

		if err := d.ensureAuthorizedRepoReady(checkoutCtx, scope.WorkspaceID, req.URL); err != nil {
			d.logger.Error("repo checkout readiness failed", "workspace_id", scope.WorkspaceID, "url", req.URL, "error", err)
			if checkoutCtx.Err() != nil {
				http.Error(w, "repo checkout canceled", http.StatusRequestTimeout)
				return
			}
			http.Error(w, "repo checkout unavailable", http.StatusInternalServerError)
			return
		}

		result, err := d.repoCache.CreateWorktree(checkoutCtx, repocache.WorktreeParams{
			WorkspaceID:         scope.WorkspaceID,
			RepoURL:             req.URL,
			WorkDir:             scope.WorkDir,
			Ref:                 checkoutRef,
			AgentName:           scope.AgentName,
			TaskID:              scope.TaskID,
			CoAuthoredByEnabled: d.workspaceCoAuthoredByEnabled(scope.WorkspaceID),
			IsolatedGitMetadata: scope.IsolatedGitMetadata,
		})
		if err != nil {
			kind := repocache.CheckoutErrorKindOf(err)
			diagnostic := errors.Unwrap(err)
			if diagnostic == nil {
				diagnostic = err
			}
			d.logger.Error("repo checkout failed", "url", req.URL, "kind", kind, "error", diagnostic)
			statusCode := http.StatusInternalServerError
			message := "repo checkout failed"
			switch kind {
			case repocache.CheckoutErrorInvalidRef:
				statusCode = http.StatusBadRequest
				message = "invalid checkout ref"
			case repocache.CheckoutErrorRefNotFound:
				statusCode = http.StatusNotFound
				message = "requested ref was not found"
			case repocache.CheckoutErrorRemote:
				statusCode = http.StatusBadGateway
				message = "could not fetch requested ref"
			case repocache.CheckoutErrorCanceled:
				statusCode = http.StatusRequestTimeout
				message = "repo checkout canceled"
			}
			http.Error(w, message, statusCode)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	}
}

func repoCheckoutBearer(header string) (string, bool) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}
