//go:build unix

package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeSRTSelectedLauncherCompletesWithDescendantState(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "claude")
	writeTestExecutable(t, fake, []byte(`#!/bin/sh
if [ "$1" = "--help" ]; then
cat <<'EOF'
`+claudeSRTFakeHelp+`EOF
exit 0
fi
IFS= read -r _
( printf 'descendant\n' > "$CLAUDE_CONFIG_DIR/descendant-state" ) &
wait
printf '%s\n' '{"type":"system","subtype":"init","session_id":"sess-srt"}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"sess-srt","result":"done"}'
`))
	policy, err := ProbeClaudeSRTCapability(context.Background(), fake, ClaudeSRTVerifiedVersion)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	selection, err := SelectExternalSandboxRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	env := claudeSRTTestEnvironment(t)
	env["CLAUDE_CONFIG_DIR"] = stateDir
	backend, err := New("claude", Config{
		ExecutablePath: fake, CLIVersion: ClaudeSRTVerifiedVersion,
		Env: env, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection, ClaudeSRTPolicy: policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
		t.Fatal(err)
	}
	session, err := backend.Execute(context.Background(), "prompt", ExecOptions{
		Cwd: t.TempDir(), Timeout: 5 * time.Second, ClaudeSettingsPath: settingsPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	result := <-session.Result
	if result.Status != "completed" || result.Output != "done" {
		t.Fatalf("Result = %+v", result)
	}
	if data, err := os.ReadFile(filepath.Join(stateDir, "descendant-state")); err != nil || string(data) != "descendant\n" {
		t.Fatalf("descendant state = %q, err=%v", data, err)
	}
	calls := launcher.callsSnapshot()
	if calls.waits == 0 || calls.finishes == 0 {
		t.Fatalf("selected launcher lifecycle = %+v", calls)
	}
}
