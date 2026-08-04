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
	fake := filepath.Join(t.TempDir(), "claude")
	writeTestExecutable(t, fake, []byte(`#!/bin/sh
if [ "$1" = "--help" ]; then
cat <<'EOF'
`+claudeSRTFakeHelp+`EOF
exit 0
fi
debug_file=""
previous=""
for argument in "$@"; do
  if [ "$previous" = "--debug-file" ]; then debug_file="$argument"; fi
  previous="$argument"
done
if [ -n "$debug_file" ]; then
  IFS= read -r request
  printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"multica-srt-policy","response":{"mode":"bypassPermissions"}}}'
  printf '%s\n' 'MDM settings load completed in 0ms' > "$debug_file"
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
	paths := newClaudeSRTTestTaskPaths(t)
	stateDir := paths.TaskStateDir()
	observed := &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	launcher := &claudeSRTObservedLauncher{
		observedRuntimeProcessLauncher: observed,
		binding:                        ExternalSandboxRuntimeBinding{WorkDir: paths.WorkDir(), ControlDir: paths.ControlDir()},
	}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	env := claudeSRTEnvironmentForPaths(paths, stateDir)
	backend, err := New("claude", Config{
		ExecutablePath: fake, CLIVersion: ClaudeSRTVerifiedVersion,
		Env: env, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection, ClaudeSRTPolicy: policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(paths.ControlDir(), ClaudeSRTSettingsFilename)
	if err := os.WriteFile(settingsPath, []byte(`{"sandbox":{"enabled":false}}`), 0o400); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(paths.ControlDir(), ClaudeSRTMCPFilename)
	taskState, err := NewClaudeSRTTaskState(paths, stateDir, settingsPath, mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	session, err := backend.Execute(context.Background(), "prompt", ExecOptions{
		Cwd: paths.WorkDir(), Timeout: 5 * time.Second,
		ClaudeSettingsPath: settingsPath, ClaudeMCPConfigPath: mcpPath,
		ClaudeSRTTaskState: taskState,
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

type claudeSRTObservedLauncher struct {
	*observedRuntimeProcessLauncher
	binding ExternalSandboxRuntimeBinding
}

func (*claudeSRTObservedLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
func (*claudeSRTObservedLauncher) EnforcesRuntimeExecutableIdentity() bool       { return true }
func (l *claudeSRTObservedLauncher) ExternalSandboxRuntimeBinding() ExternalSandboxRuntimeBinding {
	return l.binding
}
