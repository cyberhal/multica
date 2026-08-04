//go:build srtintegration && !windows

package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// TestRealDaemonAnthropicSRTCodexLaunch proves that runTask's production
// resolver, compiled policy and launcher wrap the actual provider leader. The
// fixture speaks Codex app-server but never submits model input or requires
// credentials, so the host-specific SRT boundary remains the only opt-in.
func TestRealDaemonAnthropicSRTCodexLaunch(t *testing.T) {
	if os.Getenv("MULTICA_RUN_SRT_INTEGRATION") != "1" {
		t.Skip("set MULTICA_RUN_SRT_INTEGRATION=1 to run the daemon-produced SRT launch")
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	workspacesRoot := t.TempDir()
	taskID := "task-real-srt-codex"
	envRoot := execenv.PredictRootDir(workspacesRoot, "workspace-real-srt", taskID)
	runtimeStartedMarker := filepath.Join(envRoot, "workdir", "runtime-started")
	threadProofMarker := filepath.Join(envRoot, "workdir", "thread-policy-proof")
	codexPath := writeDaemonSRTCodex(t, runtimeStartedMarker, threadProofMarker)

	var startCalls atomic.Int32
	var startSawRuntime atomic.Bool
	var startSawPolicyProof atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if strings.HasSuffix(request.URL.Path, "/start") {
			startCalls.Add(1)
			_, runtimeErr := os.Stat(runtimeStartedMarker)
			_, proofErr := os.Stat(threadProofMarker)
			startSawRuntime.Store(runtimeErr == nil)
			startSawPolicyProof.Store(proofErr == nil)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	policies, err := NewSandboxPolicySet(cli.AgentSandboxConfig{
		Providers: map[string]cli.SandboxPolicy{"codex": cli.SandboxAnthropicSRT},
	})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := New(Config{
		ServerBaseURL:   server.URL,
		HealthPort:      19514,
		WorkspacesRoot:  workspacesRoot,
		Profile:         "default",
		SandboxPolicies: policies,
		Agents: map[string]AgentEntry{
			"codex": {Path: codexPath},
		},
		AgentTimeout:                   10 * time.Second,
		CodexHandshakeTimeout:          3 * time.Second,
		CodexSemanticInactivityTimeout: 3 * time.Second,
	}, logger)
	d.executionEnvironmentCommand = nil
	d.setAgentVersion("codex", "0.144.6")

	result, err := d.runTask(context.Background(), Task{
		ID:          taskID,
		AgentID:     "agent-real-srt",
		RuntimeID:   "runtime-real-srt",
		IssueID:     "issue-real-srt",
		WorkspaceID: "workspace-real-srt",
		AuthToken:   "mat_real_srt",
		Agent:       &AgentData{ID: "agent-real-srt", Name: "Real SRT Codex"},
	}, "codex", 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" {
		t.Fatalf("task result = %+v, want completed", result)
	}
	if startCalls.Load() != 1 || !startSawRuntime.Load() || !startSawPolicyProof.Load() {
		t.Fatalf("StartTask calls=%d runtime_ready=%v policy_proof=%v",
			startCalls.Load(), startSawRuntime.Load(), startSawPolicyProof.Load())
	}
}
