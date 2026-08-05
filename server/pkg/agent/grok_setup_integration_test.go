//go:build agentintegration

package agent_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// TestGrokRealCustomSessionSetupNoPrompt proves that exact Grok 0.2.118 can
// reach session readiness from the daemon-approved task-local state projection
// without authenticate or session/prompt. The proxy records method names and a
// readiness bit only; it never stores ACP payloads or response bodies.
func TestGrokRealCustomSessionSetupNoPrompt(t *testing.T) {
	if os.Getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" {
		t.Skip("set MULTICA_RUN_REAL_AGENT_SMOKE=1 to run the real no-prompt Grok setup smoke")
	}
	if testing.Short() {
		t.Skip("skipping real-binary smoke test in -short mode")
	}
	realGrok, err := exec.LookPath("grok")
	if err != nil {
		t.Skip("grok not on PATH; skipping real-binary smoke test")
	}
	sharedHome, err := execenv.SharedGrokHome()
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	if err := os.Mkdir(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	paths, err := execenv.PrepareTaskSandboxPaths(execenv.TaskSandboxPathInput{
		RootDir:  root,
		WorkDir:  workDir,
		Provider: "grok",
	})
	if err != nil {
		t.Fatal(err)
	}
	state, err := execenv.PrepareGrokTaskState(paths, sharedHome)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range state.Env() {
		t.Setenv(key, value)
	}
	t.Setenv("XAI_API_KEY", "")

	versionOutput, err := exec.Command(realGrok, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("read Grok version: %v", err)
	}
	probeCtx, probeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer probeCancel()
	if _, err := agent.ProbeGrokSRTCapability(probeCtx, realGrok, strings.TrimSpace(string(versionOutput)), state.Home()); err != nil {
		t.Fatalf("exact Grok capability probe: %v", err)
	}

	methodsPath := filepath.Join(root, "methods.txt")
	readyPath := filepath.Join(root, "session-ready")
	proxyPath := filepath.Join(root, "grok-method-recorder")
	if err := os.WriteFile(proxyPath, []byte(grokMethodRecorderScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_GROK_SMOKE_REAL_PATH", realGrok)
	t.Setenv("MULTICA_GROK_SMOKE_METHODS_PATH", methodsPath)
	t.Setenv("MULTICA_GROK_SMOKE_READY_PATH", readyPath)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := agent.ListModels(ctx, "grok", proxyPath); err != nil {
		t.Fatalf("real Grok setup discovery: %v", err)
	}
	methodsRaw, err := os.ReadFile(methodsPath)
	if err != nil {
		t.Fatal(err)
	}
	methods := strings.Fields(string(methodsRaw))
	if want := []string{"initialize", "session/new"}; !reflect.DeepEqual(methods, want) {
		t.Fatalf("Grok setup method order = %v, want %v", methods, want)
	}
	if _, err := os.Stat(readyPath); err != nil {
		t.Fatalf("Grok custom session did not reach readiness: %v", err)
	}
}

const grokMethodRecorderScript = `#!/bin/sh
record_requests() {
  while IFS= read -r line; do
    method=$(printf '%s' "$line" | sed -n 's/.*"method":"\([^"]*\)".*/\1/p')
    if [ -n "$method" ]; then
      printf '%s\n' "$method" >> "$MULTICA_GROK_SMOKE_METHODS_PATH"
    fi
    printf '%s\n' "$line"
  done
}
record_responses() {
  while IFS= read -r line; do
    case "$line" in
      *'"id":2'*'"result":'*) : > "$MULTICA_GROK_SMOKE_READY_PATH" ;;
    esac
    printf '%s\n' "$line"
  done
}
record_requests | "$MULTICA_GROK_SMOKE_REAL_PATH" "$@" | record_responses
`
