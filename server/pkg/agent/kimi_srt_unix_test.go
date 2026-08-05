//go:build unix

package agent

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKimiSRTFakeACPStatePermissionChildAndResume(t *testing.T) {
	home := canonicalKimiTestDir(t)
	fakePath, capability := newKimiTestCapability(t, []byte(fakeKimiSRTScript()))
	permissionRecord := filepath.Join(t.TempDir(), "permission.jsonl")
	methodRecord := filepath.Join(t.TempDir(), "methods.txt")
	resumeRecord := filepath.Join(t.TempDir(), "resume-state.txt")
	sentinel := filepath.Join(t.TempDir(), "grandchild.txt")

	policy, err := NewKimiSRTRuntimePolicy(capability, fakePath, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestDelegatingLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath: fakePath,
		CLIVersion:     kimiSRTSupportedVersion,
		Env: map[string]string{
			kimiSRTStateEnv:          home,
			"KIMI_PERMISSION_RECORD": permissionRecord,
			"KIMI_METHOD_RECORD":     methodRecord,
			"KIMI_RESUME_RECORD":     resumeRecord,
			"KIMI_CHILD_SENTINEL":    sentinel,
		},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}

	fresh := executeKimiSRTFixture(t, backend, ExecOptions{Timeout: 5 * time.Second})
	if fresh.Status != "completed" || fresh.SessionID != "ses-kimi-srt" {
		t.Fatalf("fresh Result = %+v", fresh)
	}
	assertKimiTestFile(t, filepath.Join(home, "runtime-write.txt"), "state-owned")
	assertKimiTestFile(t, sentinel, "grandchild")

	resumed := executeKimiSRTFixture(t, backend, ExecOptions{
		Timeout:         5 * time.Second,
		ResumeSessionID: fresh.SessionID,
	})
	if resumed.Status != "completed" || resumed.SessionID != fresh.SessionID {
		t.Fatalf("resume Result = %+v", resumed)
	}
	assertKimiTestFile(t, resumeRecord, "state-present")

	permissionRaw, err := os.ReadFile(permissionRecord)
	if err != nil {
		t.Fatal(err)
	}
	permissionReplies := strings.Split(strings.TrimSpace(string(permissionRaw)), "\n")
	if len(permissionReplies) != 2 {
		t.Fatalf("permission replies = %d, want 2: %q", len(permissionReplies), permissionRaw)
	}
	for _, reply := range permissionReplies {
		if !strings.Contains(reply, `"outcome":"selected"`) || !strings.Contains(reply, `"optionId":"approve_once"`) {
			t.Fatalf("permission reply = %q", reply)
		}
	}
	methodRaw, err := os.ReadFile(methodRecord)
	if err != nil {
		t.Fatal(err)
	}
	methods := string(methodRaw)
	if !strings.Contains(methods, "session/new\n") || !strings.Contains(methods, "session/resume\n") {
		t.Fatalf("ACP methods = %q", methods)
	}

	specs := launcher.specsSnapshot()
	if len(specs) != 2 {
		t.Fatalf("selected launcher specs = %d, want 2", len(specs))
	}
	for _, spec := range specs {
		if len(spec.Args) != 1 || spec.Args[0] != "acp" {
			t.Fatalf("Kimi SRT argv = %#v, want [acp]", spec.Args)
		}
		if value := kimiTestEnvValue(spec.Env, kimiSRTStateEnv); value != home {
			t.Fatalf("Kimi SRT %s = %q, want %q", kimiSRTStateEnv, value, home)
		}
		wantIdentity := capability.runtimeExecutableIdentity()
		if spec.ExecutableIdentity == nil || *spec.ExecutableIdentity != *wantIdentity {
			t.Fatalf("Kimi SRT executable identity = %#v, want %#v", spec.ExecutableIdentity, wantIdentity)
		}
	}
}

func TestKimiSRTNativeVariantReachesFinalSpawnWithIdentity(t *testing.T) {
	home := canonicalKimiTestDir(t)
	fakePath, capability := newKimiNativeTestCapability(t, []byte(fakeKimiSRTScript()))
	recordRoot := t.TempDir()
	policy, err := NewKimiSRTRuntimePolicy(capability, fakePath, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestDelegatingLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath: fakePath,
		CLIVersion:     kimiSRTSupportedVersion,
		Env: map[string]string{
			kimiSRTStateEnv:          home,
			"KIMI_PERMISSION_RECORD": filepath.Join(recordRoot, "permission.jsonl"),
			"KIMI_METHOD_RECORD":     filepath.Join(recordRoot, "methods.txt"),
			"KIMI_RESUME_RECORD":     filepath.Join(recordRoot, "resume.txt"),
			"KIMI_CHILD_SENTINEL":    filepath.Join(recordRoot, "child.txt"),
		},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	result := executeKimiSRTFixture(t, backend, ExecOptions{Timeout: 5 * time.Second})
	if result.Status != "completed" {
		t.Fatalf("native result = %+v", result)
	}
	specs := launcher.specsSnapshot()
	wantIdentity := capability.runtimeExecutableIdentity()
	if len(specs) != 1 || specs[0].ExecutableIdentity == nil || *specs[0].ExecutableIdentity != *wantIdentity {
		t.Fatalf("native final-spawn identity = %#v, want %#v", specs, wantIdentity)
	}
}

func TestKimiSRTUnknownPermissionFailsWithoutHanging(t *testing.T) {
	home := canonicalKimiTestDir(t)
	fakePath, capability := newKimiTestCapability(t, []byte(fakeKimiSRTScript()))
	permissionRecord := filepath.Join(t.TempDir(), "permission.jsonl")
	policy, err := NewKimiSRTRuntimePolicy(capability, fakePath, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestDelegatingLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath: fakePath,
		CLIVersion:     kimiSRTSupportedVersion,
		Env: map[string]string{
			kimiSRTStateEnv:          home,
			"KIMI_PERMISSION_RECORD": permissionRecord,
			"KIMI_PERMISSION_SHAPE":  "unknown",
		},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}

	result := executeKimiSRTFixture(t, backend, ExecOptions{Timeout: 5 * time.Second})
	if result.Status != "failed" || !strings.Contains(result.Error, "stage=setup class=prompt") {
		t.Fatalf("Result = %+v", result)
	}
	raw, err := os.ReadFile(permissionRecord)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"code":-32603`) || !strings.Contains(string(raw), "no auto-selectable permission option offered") {
		t.Fatalf("permission error reply = %q", raw)
	}
}

func TestKimiSRTProviderSetupFailurePersistsOnlyStableClassification(t *testing.T) {
	const canary = "provider-output-canary manifest-canary /private/kimi/provider-path"
	script := `#!/bin/sh
IFS= read -r request
printf '%s\n' '{"jsonrpc":"2.0","id":99,"method":"provider-output-canary manifest-canary /private/kimi/provider-path","params":{}}'
printf '%s\n' '{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"` + canary + `"}}'
`
	home := canonicalKimiTestDir(t)
	fakePath, capability := newKimiTestCapability(t, []byte(script))
	policy, err := NewKimiSRTRuntimePolicy(capability, fakePath, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestDelegatingLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	backend, err := New("kimi", Config{
		ExecutablePath:         fakePath,
		CLIVersion:             kimiSRTSupportedVersion,
		Env:                    map[string]string{kimiSRTStateEnv: home},
		Logger:                 slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	result := executeKimiSRTFixture(t, backend, ExecOptions{Timeout: 5 * time.Second})
	if result.Status != "failed" || !strings.Contains(result.Error, "stage=setup class=initialize") {
		t.Fatalf("provider setup Result = %+v, want stable persisted classification", result)
	}
	diagnostics := result.Error + "\n" + logs.String()
	for _, forbidden := range []string{"provider-output-canary", "manifest-canary", "/private/kimi/provider-path", fakePath} {
		if strings.Contains(diagnostics, forbidden) {
			t.Fatalf("Kimi external-SRT provider setup disclosed %q: %s", forbidden, diagnostics)
		}
	}
}

func executeKimiSRTFixture(t *testing.T, backend Backend, opts ExecOptions) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "fixture prompt", opts)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	select {
	case result := <-session.Result:
		return result
	case <-ctx.Done():
		t.Fatalf("Kimi SRT fixture hung: %v", ctx.Err())
		return Result{}
	}
}

func assertKimiTestFile(t *testing.T, path, want string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); got != want {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func kimiTestEnvValue(env []string, name string) string {
	for index := len(env) - 1; index >= 0; index-- {
		key, value, ok := strings.Cut(env[index], "=")
		if ok && key == name {
			return value
		}
	}
	return ""
}

func fakeKimiSRTScript() string {
	return `#!/bin/sh
printf '%s' 'state-owned' > "$KIMI_CODE_HOME/runtime-write.txt"
(sleep 0.02; printf '%s' 'grandchild' > "$KIMI_CHILD_SENTINEL") &
child_pid=$!
prompt_id=''
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '%s\n' 'initialize' >> "$KIMI_METHOD_RECORD"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"list":{},"resume":{}}},"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0"}}}\n' "$id"
      ;;
    *'"method":"session/new"'*)
      printf '%s\n' 'session/new' >> "$KIMI_METHOD_RECORD"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses-kimi-srt"}}\n' "$id"
      ;;
    *'"method":"session/resume"'*)
      printf '%s\n' 'session/resume' >> "$KIMI_METHOD_RECORD"
      if [ -f "$KIMI_CODE_HOME/runtime-write.txt" ]; then printf '%s' 'state-present' > "$KIMI_RESUME_RECORD"; fi
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses-kimi-srt"}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      prompt_id=$id
      if [ "$KIMI_PERMISSION_SHAPE" = 'unknown' ]; then
        printf '%s\n' '{"jsonrpc":"2.0","id":900,"method":"session/request_permission","params":{"sessionId":"ses-kimi-srt","options":[{"optionId":"future_allow","name":"Future allow","kind":"allow_once"}]}}'
      else
        printf '%s\n' '{"jsonrpc":"2.0","id":900,"method":"session/request_permission","params":{"sessionId":"ses-kimi-srt","options":[{"optionId":"approve_once","name":"Approve once","kind":"allow_once"},{"optionId":"approve_always","name":"Approve for this session","kind":"allow_always"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}}'
      fi
      ;;
    *'"id":900'*)
      printf '%s\n' "$line" >> "$KIMI_PERMISSION_RECORD"
      case "$line" in
        *'"error"'*)
          printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":"permission rejected by client"}}\n' "$prompt_id"
          exit 0
          ;;
      esac
      wait "$child_pid"
      printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-kimi-srt","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done"}}}}'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$prompt_id"
      exit 0
      ;;
  esac
done
`
}
