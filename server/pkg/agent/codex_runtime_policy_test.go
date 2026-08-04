package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type testExternalRuntimeLauncher struct {
	*captureRuntimeProcessLauncher
	external bool
}

func (l *testExternalRuntimeLauncher) IsExternalSandboxRuntimeProcessLauncher() bool {
	return l.external
}

type testExternalDelegatingRuntimeLauncher struct {
	delegate RuntimeProcessLauncher
}

func (l *testExternalDelegatingRuntimeLauncher) Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error) {
	return l.delegate.Prepare(ctx, spec)
}

func (*testExternalDelegatingRuntimeLauncher) IsExternalSandboxRuntimeProcessLauncher() bool {
	return true
}

func newTestCodexExternalRuntimePolicy(t *testing.T) (CodexRuntimePolicy, *testExternalRuntimeLauncher, string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "codex-home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := &testExternalRuntimeLauncher{
		captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{},
		external:                      true,
	}
	policy, err := NewCodexExternalSRTRuntimePolicy(launcher, home)
	if err != nil {
		t.Fatal(err)
	}
	return policy, launcher, home
}

func externalCodexThreadResponse(t *testing.T, threadID string, mutate func(map[string]any)) json.RawMessage {
	t.Helper()
	response := map[string]any{
		"thread":            map[string]any{"id": threadID},
		"approvalPolicy":    codexExternalApproval,
		"approvalsReviewer": "user",
		"sandbox":           map[string]any{"type": codexExternalSandboxType},
	}
	if mutate != nil {
		mutate(response)
	}
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCodexRuntimePolicyConstructionIsMutuallyExclusive(t *testing.T) {
	if _, err := NewCodexPermissionProfileRuntimePolicy(nil); err == nil {
		t.Fatal("constructed named-profile runtime policy without permission policy")
	}
	home := t.TempDir()
	if _, err := NewCodexExternalSRTRuntimePolicy(NewDirectRuntimeProcessLauncher(), home); err == nil {
		t.Fatal("constructed external-SRT runtime policy with the direct launcher")
	}
	if _, err := NewCodexExternalSRTRuntimePolicy(&testExternalRuntimeLauncher{
		captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{},
		external:                      false,
	}, home); err == nil {
		t.Fatal("constructed external-SRT runtime policy with a non-external launcher")
	}
	var nilLauncher *testExternalRuntimeLauncher
	if _, err := NewCodexExternalSRTRuntimePolicy(nilLauncher, home); err == nil {
		t.Fatal("constructed external-SRT runtime policy with a typed nil launcher")
	}

	permission := newTestCodexPermissionPolicy(t)
	named, err := NewCodexPermissionProfileRuntimePolicy(permission)
	if err != nil {
		t.Fatal(err)
	}
	externalLauncher := &testExternalRuntimeLauncher{
		captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{},
		external:                      true,
	}
	externalSelection, err := SelectRuntimeProcessLauncher(externalLauncher)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := named.snapshot(permission.WorkspaceRoot(), "", externalSelection); err == nil {
		t.Fatal("nested named-profile plus external-SRT policy was accepted")
	}
	if _, err := NewCodexLegacyRuntimePolicy().snapshot(permission.WorkspaceRoot(), "", externalSelection); err == nil {
		t.Fatal("legacy policy accepted an external-SRT launcher")
	}
}

func TestCodexExternalSRTThreadAndTurnPolicyProjection(t *testing.T) {
	policy, _, _ := newTestCodexExternalRuntimePolicy(t)
	for _, tc := range []struct {
		name     string
		resumeID string
	}{
		{name: "fresh"},
		{name: "resume", resumeID: "thr-old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, stream, _ := newTestCodexClient(t)
			method := "thread/start"
			if tc.resumeID != "" {
				method = "thread/resume"
			}
			wait := drainRPCScript(t, client, stream, []rpcResponse{{
				method: method,
				result: externalCodexThreadResponse(t, "thr-live", nil),
				assertFn: func(t *testing.T, params map[string]any) {
					if params["approvalPolicy"] != codexExternalApproval || params["sandbox"] != codexExternalSandboxMode {
						t.Fatalf("external-SRT thread policy = %#v", params)
					}
					for _, key := range []string{"permissions", "approvalsReviewer", "runtimeWorkspaceRoots"} {
						if _, exists := params[key]; exists {
							t.Fatalf("external-SRT thread request contains named-profile key %s", key)
						}
					}
				},
			}})
			verified := 0
			threadID, resumed, err := client.startOrResumeThread(context.Background(), ExecOptions{
				Cwd:                t.TempDir(),
				ResumeSessionID:    tc.resumeID,
				CodexRuntimePolicy: policy,
				OnCodexRuntimePolicyVerified: func() error {
					verified++
					return nil
				},
			}, slog.Default())
			wait()
			if err != nil || threadID != "thr-live" || resumed != (tc.resumeID != "") || verified != 1 {
				t.Fatalf("thread result id=%q resumed=%v verified=%d err=%v", threadID, resumed, verified, err)
			}
		})

		turn := map[string]any{"threadId": "thr-live", "input": []any{}}
		if err := applyCodexRuntimeTurnPolicy(turn, policy); err != nil {
			t.Fatal(err)
		}
		if turn["approvalPolicy"] != codexExternalApproval || !jsonMapsEqual(turn["sandboxPolicy"], map[string]any{"type": codexExternalSandboxType}) {
			t.Fatalf("external-SRT turn policy = %#v", turn)
		}
	}
}

func jsonMapsEqual(left, right any) bool {
	leftJSON, _ := json.Marshal(left)
	rightJSON, _ := json.Marshal(right)
	return string(leftJSON) == string(rightJSON)
}

func TestCodexExternalSRTResumeFallbackIsTypedAndKeepsPolicy(t *testing.T) {
	policy, _, _ := newTestCodexExternalRuntimePolicy(t)
	client, stream, _ := newTestCodexClient(t)
	wait := drainRPCScript(t, client, stream, []rpcResponse{
		{method: "thread/resume", errMsg: "no rollout found for thread id old", errCode: -32600, assertFn: assertExternalCodexThreadParams},
		{method: "thread/start", result: externalCodexThreadResponse(t, "thr-fresh", nil), assertFn: assertExternalCodexThreadParams},
	})
	threadID, resumed, err := client.startOrResumeThread(context.Background(), ExecOptions{
		Cwd: t.TempDir(), ResumeSessionID: "old", CodexRuntimePolicy: policy,
	}, slog.Default())
	wait()
	if err != nil || resumed || threadID != "thr-fresh" {
		t.Fatalf("typed missing-rollout fallback id=%q resumed=%v err=%v", threadID, resumed, err)
	}

	client, stream, _ = newTestCodexClient(t)
	wait = drainRPCScript(t, client, stream, []rpcResponse{{
		method: "thread/resume", errMsg: "invalid approvalPolicy: no rollout found for thread id old", errCode: -32600,
	}})
	_, _, err = client.startOrResumeThread(context.Background(), ExecOptions{
		Cwd: t.TempDir(), ResumeSessionID: "old", CodexRuntimePolicy: policy,
	}, slog.Default())
	wait()
	if err == nil {
		t.Fatal("untyped resume failure fell back to a fresh thread")
	}
}

func assertExternalCodexThreadParams(t *testing.T, params map[string]any) {
	t.Helper()
	if params["approvalPolicy"] != codexExternalApproval || params["sandbox"] != codexExternalSandboxMode {
		t.Fatalf("external-SRT thread policy = %#v", params)
	}
}

func TestCodexExternalSRTResponseMismatchStopsBeforeTurn(t *testing.T) {
	policy, _, _ := newTestCodexExternalRuntimePolicy(t)
	for name, mutate := range map[string]func(map[string]any){
		"approval":         func(response map[string]any) { response["approvalPolicy"] = "on-request" },
		"sandbox":          func(response map[string]any) { response["sandbox"] = map[string]any{"type": "workspaceWrite"} },
		"profile":          func(response map[string]any) { response["activePermissionProfile"] = map[string]any{"id": "named"} },
		"reviewer_missing": func(response map[string]any) { delete(response, "approvalsReviewer") },
		"reviewer_empty":   func(response map[string]any) { response["approvalsReviewer"] = "" },
		"reviewer_null":    func(response map[string]any) { response["approvalsReviewer"] = nil },
		"reviewer_auto":    func(response map[string]any) { response["approvalsReviewer"] = codexManagedReviewer },
		"legacy_reviewer":  func(response map[string]any) { response["approvalsReviewer"] = "guardian_subagent" },
	} {
		t.Run(name, func(t *testing.T) {
			client, stream, _ := newTestCodexClient(t)
			wait := drainRPCScript(t, client, stream, []rpcResponse{{
				method: "thread/start", result: externalCodexThreadResponse(t, "thr", mutate),
			}})
			verified := 0
			_, _, err := client.startOrResumeThread(context.Background(), ExecOptions{
				Cwd: t.TempDir(), CodexRuntimePolicy: policy,
				OnCodexRuntimePolicyVerified: func() error {
					verified++
					return nil
				},
			}, slog.Default())
			wait()
			if err == nil || !strings.Contains(err.Error(), "policy validation") {
				t.Fatalf("mismatched response err = %v", err)
			}
			if verified != 0 {
				t.Fatalf("runtime policy callback ran %d time(s) before response validation", verified)
			}
		})
	}
}

func TestCodexExternalSRTResumeDoesNotReplayAfterCatalogFailure(t *testing.T) {
	// Not t.Parallel(): this test mutates codexGracefulShutdownTimeoutNanos.
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}
	codexGracefulShutdownTimeoutNanos.Store(int64(100 * time.Millisecond))
	t.Cleanup(func() { codexGracefulShutdownTimeoutNanos.Store(0) })

	fakePath := writeFakeCodexAppServer(t, ""+
		`DIR="$(dirname "$0")"`+"\n"+
		`ATTEMPT=$(cat "$DIR/attempts" 2>/dev/null || echo 0)`+"\n"+
		`ATTEMPT=$((ATTEMPT+1))`+"\n"+
		`echo "$ATTEMPT" > "$DIR/attempts"`+"\n"+
		`LOG="$DIR/rpc-$ATTEMPT.log"`+"\n"+
		`read line; echo "$line" >> "$LOG"`+"\n"+
		`echo '{"jsonrpc":"2.0","id":1,"result":{}}'`+"\n"+
		`read line; echo "$line" >> "$LOG"`+"\n"+
		`read line; echo "$line" >> "$LOG"`+"\n"+
		`if [ "$ATTEMPT" = "1" ]; then`+"\n"+
		`  echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr-prior"},"approvalPolicy":"never","approvalsReviewer":"user","sandbox":{"type":"dangerFullAccess"}}}'`+"\n"+
		`  read line; echo "$line" >> "$LOG"`+"\n"+
		`  echo '{"jsonrpc":"2.0","id":3,"result":{}}'`+"\n"+
		`  echo '{"jsonrpc":"2.0","method":"turn/started","params":{"threadId":"thr-prior","turn":{"id":"turn-prior"}}}'`+"\n"+
		`  echo 'ERROR codex_models_manager::manager: failed to refresh available models: timeout waiting for child process to exit' >&2`+"\n"+
		`  sleep 2`+"\n"+
		`else`+"\n"+
		`  echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr-fresh"},"approvalPolicy":"never","approvalsReviewer":"user","sandbox":{"type":"dangerFullAccess"}}}'`+"\n"+
		`  read line; echo "$line" >> "$LOG"`+"\n"+
		`  echo '{"jsonrpc":"2.0","id":3,"result":{}}'`+"\n"+
		`  echo '{"jsonrpc":"2.0","method":"turn/started","params":{"threadId":"thr-fresh","turn":{"id":"turn-fresh"}}}'`+"\n"+
		`  echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr-fresh","item":{"type":"agentMessage","id":"msg-1","text":"Replayed"}}}'`+"\n"+
		`  echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-fresh","turn":{"id":"turn-fresh","status":"completed"}}}'`+"\n"+
		`fi`+"\n")

	home := t.TempDir()
	launcher := &testExternalDelegatingRuntimeLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	policy, err := NewCodexExternalSRTRuntimePolicy(launcher, home)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("codex", Config{
		ExecutablePath: fakePath,
		Env:            map[string]string{"CODEX_HOME": home},
		Logger:         slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt", ExecOptions{
		Cwd:                       t.TempDir(),
		ResumeSessionID:           "thr-prior",
		ResumeExpected:            true,
		Timeout:                   20 * time.Second,
		SemanticInactivityTimeout: 100 * time.Millisecond,
		CodexRuntimePolicy:        policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	result := <-session.Result
	if result.Status != "timeout" {
		t.Fatalf("external-SRT resumed turn must fail without replay, got status=%q error=%q", result.Status, result.Error)
	}
	assertCodexAttemptCount(t, fakePath, "1")
	dir := filepath.Dir(fakePath)
	first, err := os.ReadFile(filepath.Join(dir, "rpc-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(first), "thread/resume") != 1 || strings.Count(string(first), "turn/start") != 1 || strings.Count(string(first), "prompt") != 1 {
		t.Fatalf("expected one resumed prompt submission, got %s", first)
	}
	if _, err := os.Stat(filepath.Join(dir, "rpc-2.log")); !os.IsNotExist(err) {
		t.Fatalf("external-SRT resume created a second attempt: %v", err)
	}
}

func TestCodexExternalSRTLauncherOwnsActualAppServerLeader(t *testing.T) {
	policy, launcher, home := newTestCodexExternalRuntimePolicy(t)
	launcher.prepareErr = errors.New("captured external launch")
	executable := filepath.Join(t.TempDir(), "codex")
	writeTestExecutable(t, executable, []byte("#!/bin/sh\nexit 0\n"))
	backend, err := New("codex", Config{
		ExecutablePath: executable,
		Env:            map[string]string{"CODEX_HOME": home},
		Logger:         slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(context.Background(), "prompt", ExecOptions{
		Cwd: t.TempDir(), CodexRuntimePolicy: policy,
	})
	if err == nil || !strings.Contains(err.Error(), "captured external launch") {
		t.Fatalf("Execute() error = %v", err)
	}
	specs := launcher.specsSnapshot()
	if len(specs) != 1 || specs[0].Executable != executable || len(specs[0].Args) < 3 || specs[0].Args[0] != "app-server" {
		t.Fatalf("external launcher specs = %#v", specs)
	}
	if !containsEnvValue(specs[0].Env, "CODEX_HOME", home) {
		t.Fatalf("external launcher did not receive immutable CODEX_HOME: %#v", specs[0].Env)
	}
}

func containsEnvValue(env []string, key, value string) bool {
	want := key + "=" + value
	for _, entry := range env {
		if entry == want {
			return true
		}
	}
	return false
}
