//go:build unix

package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/sandbox/srt"
)

func TestRunTaskAnthropicSRTStartsOnlyAfterCodexPolicyProofAndOwnsCleanup(t *testing.T) {
	sharedCodexHome := t.TempDir()
	t.Setenv("CODEX_HOME", sharedCodexHome)
	runtimeStartedMarker := filepath.Join(t.TempDir(), "runtime-started")
	threadProofMarker := filepath.Join(t.TempDir(), "thread-policy-proof")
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
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logOutput, nil))
	workspacesRoot := t.TempDir()
	d := New(Config{
		ServerBaseURL:   server.URL,
		HealthPort:      19514,
		WorkspacesRoot:  workspacesRoot,
		Profile:         "default",
		SandboxPolicies: policies,
		Agents: map[string]AgentEntry{
			"codex": {Path: codexPath},
		},
		AgentTimeout:                   5 * time.Second,
		CodexHandshakeTimeout:          3 * time.Second,
		CodexSemanticInactivityTimeout: 2 * time.Second,
	}, logger)
	d.executionEnvironmentCommand = nil
	d.setAgentVersion("codex", "0.144.6")
	d.srtInstallationResolver = &staticSRTInstallationResolver{installation: srt.Installation{
		Version:       srt.SupportedVersion,
		PackageSHA256: "0123456789abcdef",
	}}
	launcher := &daemonTestExternalLauncher{RuntimeProcessLauncher: agent.NewDirectRuntimeProcessLauncher()}
	launcherFactoryCalls := 0
	d.srtLauncherFactory = func(srt.Installation, srt.Policy) (agent.RuntimeProcessLauncher, error) {
		launcherFactoryCalls++
		return launcher, nil
	}

	task := Task{
		ID:          "task-srt-codex",
		AgentID:     "agent-srt-codex",
		RuntimeID:   "runtime-srt-codex",
		IssueID:     "issue-srt-codex",
		WorkspaceID: "workspace-srt-codex",
		AuthToken:   "mat_srt_codex",
		Repos:       []RepoData{{URL: "https://github.com/org/task-repo.git"}},
		Agent: &AgentData{
			ID:   "agent-srt-codex",
			Name: "SRT Codex",
		},
	}
	result, err := d.runTask(context.Background(), task, "codex", 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" {
		t.Fatalf("task result = %+v, want completed", result)
	}
	if startCalls.Load() != 1 || !startSawRuntime.Load() || !startSawPolicyProof.Load() {
		t.Fatalf("StartTask calls=%d runtime_ready=%v policy_proof=%v", startCalls.Load(), startSawRuntime.Load(), startSawPolicyProof.Load())
	}
	if launcherFactoryCalls != 1 {
		t.Fatalf("launcher factory calls = %d, want 1", launcherFactoryCalls)
	}

	specs := launcher.specsSnapshot()
	if len(specs) != 1 {
		t.Fatalf("runtime launch specs = %d, want exactly one", len(specs))
	}
	runtimeEnv := environmentSliceMap(specs[0].Env)
	for _, key := range []string{"HOME", "TMPDIR", "CODEX_HOME", "MULTICA_SERVER_URL", "MULTICA_DAEMON_URL", repoCheckoutTokenEnv} {
		if strings.TrimSpace(runtimeEnv[key]) == "" {
			t.Fatalf("runtime environment missing managed %s", key)
		}
	}
	if runtimeEnv["MULTICA_SERVER_URL"] != strings.Replace(server.URL, "127.0.0.1", "127.1", 1) {
		t.Fatalf("MULTICA_SERVER_URL = %q, want proxy-routable server URL", runtimeEnv["MULTICA_SERVER_URL"])
	}
	checkoutToken := runtimeEnv[repoCheckoutTokenEnv]
	if _, _, _, authErr := d.repoCheckoutCapabilities.authorize(checkoutToken, task.Repos[0].URL); !errors.Is(authErr, errRepoCheckoutUnauthorized) {
		t.Fatalf("checkout capability survived parent runtime return: %v", authErr)
	}
	for _, taskLocal := range []string{runtimeEnv["HOME"], runtimeEnv["TMPDIR"]} {
		if _, statErr := os.Stat(taskLocal); !os.IsNotExist(statErr) {
			t.Fatalf("task-local sandbox path survived cleanup: %v", statErr)
		}
	}
	if info, statErr := os.Stat(runtimeEnv["CODEX_HOME"]); statErr != nil || !info.IsDir() {
		t.Fatalf("issue-persistent CODEX_HOME was not preserved: %v", statErr)
	}
	if !strings.Contains(logOutput.String(), "anthropic SRT runtime readiness confirmed") ||
		!strings.Contains(logOutput.String(), "readiness=runtime-and-effective-policy") {
		t.Fatalf("SRT readiness evidence missing from task log: %s", logOutput.String())
	}
	for _, secret := range []string{codexPath, result.WorkDir, runtimeEnv["HOME"], runtimeEnv["TMPDIR"], runtimeEnv["CODEX_HOME"], task.AuthToken, checkoutToken} {
		if secret != "" && strings.Contains(logOutput.String(), secret) {
			t.Fatalf("SRT task log exposed launch path or credential %q", secret)
		}
	}
}

func TestRunTaskAnthropicSRTStartsClaudeAfterProbeAndBeforePrompt(t *testing.T) {
	sharedHome := t.TempDir()
	t.Setenv("HOME", sharedHome)
	promptReadMarker := filepath.Join(t.TempDir(), "prompt-read")
	claudePath := writeDaemonSRTClaude(t, promptReadMarker)

	var startCalls atomic.Int32
	var startSawMainRuntime atomic.Bool
	var startSawCompletedProbe atomic.Bool
	var startSawPrompt atomic.Bool
	var readinessLauncher *daemonReadinessLauncher
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if strings.HasSuffix(request.URL.Path, "/start") {
			startCalls.Add(1)
			if readinessLauncher != nil {
				startSawMainRuntime.Store(readinessLauncher.mainStarts.Load() == 1)
				startSawCompletedProbe.Store(readinessLauncher.probeWaits.Load() == 1)
			}
			_, promptErr := os.Stat(promptReadMarker)
			startSawPrompt.Store(promptErr == nil)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	policies, err := NewSandboxPolicySet(cli.AgentSandboxConfig{
		Providers: map[string]cli.SandboxPolicy{"claude": cli.SandboxAnthropicSRT},
	})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	workspacesRoot := t.TempDir()
	taskID := "task-srt-claude"
	canonicalWorkspacesRoot, err := filepath.EvalSymlinks(workspacesRoot)
	if err != nil {
		t.Fatal(err)
	}
	envRoot := execenv.PredictRootDir(canonicalWorkspacesRoot, "workspace-srt-claude", taskID)
	d := New(Config{
		ServerBaseURL:   server.URL,
		HealthPort:      19514,
		WorkspacesRoot:  workspacesRoot,
		Profile:         "default",
		SandboxPolicies: policies,
		Agents: map[string]AgentEntry{
			"claude": {Path: claudePath},
		},
		AgentTimeout: 5 * time.Second,
	}, logger)
	d.executionEnvironmentCommand = nil
	d.setAgentVersion("claude", agent.ClaudeSRTVerifiedVersion)
	d.srtInstallationResolver = &staticSRTInstallationResolver{installation: srt.Installation{
		Version:       srt.SupportedVersion,
		PackageSHA256: "0123456789abcdef",
	}}
	readinessLauncher = &daemonReadinessLauncher{
		daemonTestExternalLauncher: &daemonTestExternalLauncher{RuntimeProcessLauncher: agent.NewDirectRuntimeProcessLauncher()},
		binding: agent.ExternalSandboxRuntimeBinding{
			WorkDir:    filepath.Join(envRoot, "workdir"),
			ControlDir: filepath.Join(envRoot, "sandbox-control"),
		},
	}
	d.srtLauncherFactory = func(srt.Installation, srt.Policy) (agent.RuntimeProcessLauncher, error) {
		return readinessLauncher, nil
	}

	task := Task{
		ID:          taskID,
		AgentID:     "agent-srt-claude",
		RuntimeID:   "runtime-srt-claude",
		IssueID:     "issue-srt-claude",
		WorkspaceID: "workspace-srt-claude",
		AuthToken:   "mat_srt_claude",
		Repos:       []RepoData{{URL: "https://github.com/org/claude-task-repo.git"}},
		Agent:       &AgentData{ID: "agent-srt-claude", Name: "SRT Claude"},
	}
	result, err := d.runTask(context.Background(), task, "claude", 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" {
		t.Fatalf("task result = %+v, want completed", result)
	}
	if startCalls.Load() != 1 || !startSawMainRuntime.Load() || !startSawCompletedProbe.Load() || startSawPrompt.Load() {
		t.Fatalf("StartTask calls=%d main_ready=%v probe_finished=%v prompt_already_read=%v",
			startCalls.Load(), startSawMainRuntime.Load(), startSawCompletedProbe.Load(), startSawPrompt.Load())
	}
	if _, err := os.Stat(promptReadMarker); err != nil {
		t.Fatalf("Claude did not receive prompt after StartTask: %v", err)
	}
	specs := readinessLauncher.specsSnapshot()
	if len(specs) != 2 {
		t.Fatalf("Claude SRT launch specs = %d, want one policy probe and one runtime", len(specs))
	}
	runtimeEnv := environmentSliceMap(specs[1].Env)
	if runtimeEnv["MULTICA_DAEMON_URL"] != "http://127.1:19514" || runtimeEnv[repoCheckoutTokenEnv] == "" {
		t.Fatalf("Claude runtime checkout environment = route:%q token_present:%v", runtimeEnv["MULTICA_DAEMON_URL"], runtimeEnv[repoCheckoutTokenEnv] != "")
	}
	if _, _, _, authErr := d.repoCheckoutCapabilities.authorize(runtimeEnv[repoCheckoutTokenEnv], task.Repos[0].URL); !errors.Is(authErr, errRepoCheckoutUnauthorized) {
		t.Fatalf("Claude checkout capability survived parent runtime return: %v", authErr)
	}
}

func writeDaemonSRTCodex(t *testing.T, runtimeStartedMarker, threadProofMarker string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex")
	script := fmt.Sprintf(`#!/bin/sh
printf 'started' > %q
while IFS= read -r line; do
  id=$(printf '%%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%%s,"result":{}}\n' "$id"
      ;;
    *'"method":"thread/start"'*)
      printf 'proved' > %q
      printf '{"jsonrpc":"2.0","id":%%s,"result":{"thread":{"id":"thr-srt"},"approvalPolicy":"never","approvalsReviewer":"user","sandbox":{"type":"dangerFullAccess"}}}\n' "$id"
      ;;
    *'"method":"thread/name/set"'*)
      printf '{"jsonrpc":"2.0","id":%%s,"result":{}}\n' "$id"
      ;;
    *'"method":"turn/start"'*)
      printf '{"jsonrpc":"2.0","id":%%s,"result":{"turn":{"id":"turn-srt"}}}\n' "$id"
      printf '%%s\n' '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-srt","turn":{"id":"turn-srt","status":"completed"}}}'
      ;;
  esac
done
`, runtimeStartedMarker, threadProofMarker)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeDaemonSRTClaude(t *testing.T, promptReadMarker string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--help" ]; then
  printf '%%s\n' 'Usage: claude [options]'
  printf '%%s\n' '--permission-mode <mode> choices: bypassPermissions'
  printf '%%s\n' '--settings <file-or-json>' '--setting-sources <sources>' '--mcp-config <configs...>' '--strict-mcp-config' '--bg, --background'
  exit 0
fi
debug_file=""
previous=""
for argument in "$@"; do
  if [ "$previous" = "--debug-file" ]; then debug_file="$argument"; fi
  previous="$argument"
done
if [ -n "$debug_file" ]; then
  IFS= read -r _
  printf '%%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}'
  printf '%%s\n' 'MDM settings load completed in 0ms' > "$debug_file"
  exit 0
fi
if IFS= read -r _; then
  printf 'read' > %q
fi
printf '%%s\n' '{"type":"system","subtype":"init","session_id":"sess-srt"}'
printf '%%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"sess-srt","result":"done"}'
`, promptReadMarker)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func (l *daemonTestExternalLauncher) specsSnapshot() []agent.RuntimeProcessSpec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]agent.RuntimeProcessSpec(nil), l.specs...)
}

func environmentSliceMap(entries []string) map[string]string {
	environment := make(map[string]string, len(entries))
	for _, entry := range entries {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			environment[name] = value
		}
	}
	return environment
}

type daemonReadinessLauncher struct {
	*daemonTestExternalLauncher
	binding    agent.ExternalSandboxRuntimeBinding
	mainStarts atomic.Int32
	probeWaits atomic.Int32
}

func (l *daemonReadinessLauncher) Prepare(ctx context.Context, spec agent.RuntimeProcessSpec) (agent.RuntimeProcess, error) {
	process, err := l.daemonTestExternalLauncher.Prepare(ctx, spec)
	if err != nil {
		return nil, err
	}
	isProbe := false
	for _, argument := range spec.Args {
		if argument == "--debug-file" {
			isProbe = true
			break
		}
	}
	return &daemonReadinessProcess{RuntimeProcess: process, launcher: l, probe: isProbe}, nil
}

func (l *daemonReadinessLauncher) ExternalSandboxRuntimeBinding() agent.ExternalSandboxRuntimeBinding {
	return l.binding
}

type daemonReadinessProcess struct {
	agent.RuntimeProcess
	launcher *daemonReadinessLauncher
	probe    bool
}

func (p *daemonReadinessProcess) Start(ctx context.Context) error {
	if err := p.RuntimeProcess.Start(ctx); err != nil {
		return err
	}
	if !p.probe {
		p.launcher.mainStarts.Add(1)
	}
	return nil
}

func (p *daemonReadinessProcess) Wait() error {
	err := p.RuntimeProcess.Wait()
	if p.probe {
		p.launcher.probeWaits.Add(1)
	}
	return err
}
