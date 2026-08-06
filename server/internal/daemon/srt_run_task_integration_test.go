//go:build srtintegration && !windows

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/internal/daemon/repocache"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// TestRealDaemonAnthropicSRTRuntimeCheckout proves that runTask's production
// resolver, compiled policy and launcher wrap credential-free Codex, Claude,
// and Grok protocol leaders. No fixture submits model input or requires a
// provider credential, so the host-specific SRT boundary is the only opt-in.
func TestRealDaemonAnthropicSRTRuntimeCheckout(t *testing.T) {
	if os.Getenv("MULTICA_RUN_SRT_INTEGRATION") != "1" {
		t.Skip("set MULTICA_RUN_SRT_INTEGRATION=1 to run the daemon-produced SRT launch")
	}
	multicaPath := buildDaemonIntegrationCLI(t)
	t.Setenv("PATH", filepath.Dir(multicaPath)+string(os.PathListSeparator)+os.Getenv("PATH"))
	tests := []struct {
		provider string
		version  string
	}{
		{provider: "codex", version: "0.144.6"},
		{provider: "claude", version: agent.ClaudeSRTVerifiedVersion},
		{provider: "grok", version: "0.2.118"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.provider, func(t *testing.T) {
			switch test.provider {
			case "codex":
				t.Setenv("CODEX_HOME", t.TempDir())
			case "claude":
				t.Setenv("HOME", t.TempDir())
			case "grok":
				t.Setenv("GROK_HOME", t.TempDir())
			}
			workspacesRoot := t.TempDir()
			taskID := "task-real-srt-" + test.provider
			workspaceID := "workspace-real-srt-" + test.provider
			envRoot := execenv.PredictRootDir(workspacesRoot, workspaceID, taskID)
			runtimeStartedMarker := filepath.Join(envRoot, "workdir", "runtime-started")
			threadProofMarker := filepath.Join(envRoot, "workdir", "thread-policy-proof")
			checkoutProofMarker := filepath.Join(envRoot, "workdir", "checkout-proof")
			checkoutTokenMarker := filepath.Join(envRoot, "workdir", "checkout-token")
			checkoutDiagnosticMarker := filepath.Join(envRoot, "workdir", "checkout-diagnostic")
			sourceRepo := createDaemonTestRepo(t)

			healthListener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			healthPort := healthListener.Addr().(*net.TCPAddr).Port

			var startCalls atomic.Int32
			var startSawRuntime atomic.Bool
			var startSawPolicyProof atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if request.Method == http.MethodGet && request.URL.Path == "/api/daemon/workspaces/"+workspaceID+"/repos" {
					if err := json.NewEncoder(w).Encode(WorkspaceReposResponse{
						WorkspaceID: workspaceID, Repos: []RepoData{{URL: sourceRepo}}, ReposVersion: "v1",
					}); err != nil {
						t.Error(err)
					}
					return
				}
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
				Providers: map[string]cli.SandboxPolicy{test.provider: cli.SandboxAnthropicSRT},
			})
			if err != nil {
				t.Fatal(err)
			}
			var logOutput bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logOutput, nil))
			d := New(Config{
				ServerBaseURL:                  server.URL,
				HealthPort:                     healthPort,
				WorkspacesRoot:                 workspacesRoot,
				Profile:                        "default",
				SandboxPolicies:                policies,
				Agents:                         map[string]AgentEntry{},
				AgentTimeout:                   10 * time.Second,
				CodexHandshakeTimeout:          3 * time.Second,
				CodexSemanticInactivityTimeout: 3 * time.Second,
			}, logger)
			d.workspaces[workspaceID] = newWorkspaceState(workspaceID, nil, "", nil)
			if err := d.repoCache.Sync(context.Background(), workspaceID, []repocache.RepoInfo{{URL: sourceRepo}}); err != nil {
				t.Fatal(err)
			}
			barePath := d.repoCache.Lookup(workspaceID, sourceRepo)
			refsBefore := daemonIntegrationGitOutput(t, barePath, "show-ref")
			controlRoot := filepath.Join(envRoot, "sandbox-control")
			leaderPath := buildDaemonSRTCheckoutLeader(t, test.provider)
			d.cfg.Agents[test.provider] = AgentEntry{Path: leaderPath}
			availableAgents := map[string]AgentEntry{test.provider: {Path: leaderPath}}
			d.agentsAvailable.Store(&availableAgents)
			healthCtx, cancelHealth := context.WithCancel(context.Background())
			healthDone := make(chan struct{})
			go func() {
				d.serveHealth(healthCtx, healthListener, time.Now())
				close(healthDone)
			}()
			t.Cleanup(func() {
				cancelHealth()
				<-healthDone
			})
			d.executionEnvironmentCommand = nil
			d.setAgentVersion(test.provider, test.version)

			result, err := d.runTask(context.Background(), Task{
				ID: taskID, AgentID: "agent-real-srt", RuntimeID: "runtime-real-srt",
				IssueID: "issue-real-srt", WorkspaceID: workspaceID,
				AuthToken: "mat_real_srt", Repos: []RepoData{{URL: sourceRepo}},
				Agent: &AgentData{ID: "agent-real-srt", Name: "Real SRT " + test.provider, CustomEnv: map[string]string{
					"SRT_CHECKOUT_REPO_URL":      sourceRepo,
					"SRT_CHECKOUT_BARE_PATH":     barePath,
					"SRT_CHECKOUT_CONTROL_PROBE": filepath.Join(controlRoot, "runtime-write-probe"),
					"SRT_CHECKOUT_PATH_PROOF":    checkoutProofMarker,
					"SRT_CHECKOUT_TOKEN_PROOF":   checkoutTokenMarker,
					"SRT_CHECKOUT_RUNTIME_PROOF": runtimeStartedMarker,
					"SRT_CHECKOUT_THREAD_PROOF":  threadProofMarker,
					"SRT_CHECKOUT_DIAGNOSTIC":    checkoutDiagnosticMarker,
				}},
			}, test.provider, 0, logger)
			if err != nil {
				diagnostic, _ := os.ReadFile(checkoutDiagnosticMarker)
				t.Fatalf("%v\ncheckout diagnostic:\n%s\nlogs:\n%s", err, diagnostic, logOutput.String())
			}
			if result.Status != "completed" {
				t.Fatalf("task result = %+v, want completed", result)
			}
			if startCalls.Load() != 1 {
				t.Fatalf("StartTask calls=%d, want 1", startCalls.Load())
			}
			if test.provider == "codex" && (!startSawRuntime.Load() || !startSawPolicyProof.Load()) {
				t.Fatalf("Codex start readiness = runtime:%v policy:%v, want both", startSawRuntime.Load(), startSawPolicyProof.Load())
			}
			checkoutPathRaw, err := os.ReadFile(checkoutProofMarker)
			if err != nil {
				t.Fatalf("read checkout proof: %v", err)
			}
			checkoutPath := strings.TrimSpace(string(checkoutPathRaw))
			if info, err := os.Stat(filepath.Join(checkoutPath, ".git")); err != nil || !info.IsDir() {
				t.Fatalf("daemon endpoint did not return private checkout metadata: info=%v err=%v", info, err)
			}
			if got := daemonIntegrationGitOutput(t, checkoutPath, "branch", "--show-current"); got != "srt-endpoint-proof" {
				t.Fatalf("checkout branch = %q, want srt-endpoint-proof", got)
			}
			if got := daemonIntegrationGitOutput(t, barePath, "show-ref"); got != refsBefore {
				t.Fatal("SRT checkout changed shared cache refs")
			}
			if output, err := exec.Command("git", "-C", barePath, "config", "--get", "multica.srt-mutated").CombinedOutput(); err == nil {
				t.Fatalf("SRT checkout changed shared cache config: %s", output)
			}
			if output, err := exec.Command("git", "-C", barePath, "fsck", "--no-dangling").CombinedOutput(); err != nil {
				t.Fatalf("cache fsck after endpoint proof: %s: %v", output, err)
			}

			checkoutToken, err := os.ReadFile(checkoutTokenMarker)
			if err != nil {
				t.Fatalf("read checkout token proof: %v", err)
			}
			retry := exec.Command(multicaPath, "repo", "checkout", sourceRepo)
			retry.Env = append(os.Environ(),
				"MULTICA_DAEMON_URL="+fmt.Sprintf("http://127.0.0.1:%d", healthPort),
				"MULTICA_DAEMON_PORT=",
				"MULTICA_REPO_CHECKOUT_TOKEN="+strings.TrimSpace(string(checkoutToken)),
			)
			if output, err := retry.CombinedOutput(); err == nil || !strings.Contains(string(output), "capability is missing or invalid") {
				t.Fatalf("revoked checkout retry = err:%v output:%s", err, output)
			}
		})
	}
}

func buildDaemonSRTCheckoutLeader(t *testing.T, provider string) string {
	t.Helper()
	return buildDaemonIntegrationBinary(t, provider, "./internal/daemon/testdata/srt_checkout_helper")
}

func buildDaemonIntegrationCLI(t *testing.T) string {
	t.Helper()
	return buildDaemonIntegrationBinary(t, "multica", "./cmd/multica")
}

func buildDaemonIntegrationBinary(t *testing.T, name, packagePath string) string {
	t.Helper()
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(t.TempDir(), name)
	command := exec.Command("go", "build", "-o", outputPath, packagePath)
	command.Dir = moduleRoot
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build integration %s: %s: %v", name, output, err)
	}
	return outputPath
}

func daemonIntegrationGitOutput(t *testing.T, repoPath string, args ...string) string {
	t.Helper()
	commandArgs := append([]string{"-C", repoPath}, args...)
	output, err := exec.Command("git", commandArgs...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %s: %v", strings.Join(commandArgs, " "), output, err)
	}
	return strings.TrimSpace(string(output))
}
