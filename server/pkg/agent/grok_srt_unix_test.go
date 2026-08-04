//go:build unix

package agent

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGrokSRTSelectedLauncherPreservesResumeAndLateMessages(t *testing.T) {
	fakePath := filepath.Join(t.TempDir(), "grok")
	writeTestExecutable(t, fakePath, []byte(fakeGrokACPScript()))

	launcher := &externalGrokObservedLauncher{observedRuntimeProcessLauncher: &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ProbeGrokSRTCapability(context.Background(), fakePath, "grok 0.2.118", filepath.Join(t.TempDir(), "grok-home"))
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("grok", Config{
		ExecutablePath: fakePath,
		CLIVersion:     "grok 0.2.118",
		Env: map[string]string{
			"GROK_AUTH_METHODS": "api",
			"GROK_LATE_CHUNK":   "1",
			"XAI_API_KEY":       "test-key",
		},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		GrokRuntimePolicy:      policy,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "continue", ExecOptions{
		ResumeSessionID:           "ses-existing",
		Timeout:                   5 * time.Second,
		HandshakeTimeout:          time.Second,
		SemanticInactivityTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	var messageText strings.Builder
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for message := range session.Messages {
			if message.Type == MessageText {
				messageText.WriteString(message.Content)
			}
		}
	}()
	result := <-session.Result
	<-drained
	if result.Status != "completed" || result.SessionID != "ses-existing" {
		t.Fatalf("Result = %+v, want completed resumed session", result)
	}
	if !strings.Contains(messageText.String(), "tail") {
		t.Fatalf("messages = %q, want late ACP notification", messageText.String())
	}
	calls := launcher.callsSnapshot()
	if calls.waits == 0 || calls.terminates == 0 || calls.finishes == 0 {
		t.Fatalf("launcher lifecycle = %+v, want Wait, Terminate, and Finish", calls)
	}
	wantOrder := []string{"terminate", "wait", "finish"}
	if len(calls.order) < len(wantOrder) {
		t.Fatalf("launcher lifecycle order = %v, want prefix %v", calls.order, wantOrder)
	}
	for index, want := range wantOrder {
		if calls.order[index] != want {
			t.Fatalf("launcher lifecycle order = %v, want prefix %v", calls.order, wantOrder)
		}
	}
}

type externalGrokObservedLauncher struct {
	*observedRuntimeProcessLauncher
}

func (*externalGrokObservedLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
