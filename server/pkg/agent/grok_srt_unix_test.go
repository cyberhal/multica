//go:build unix

package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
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
	wantOrder := []string{"start", "terminate", "wait", "finish"}
	if len(calls.order) < len(wantOrder) {
		t.Fatalf("launcher lifecycle order = %v, want prefix %v", calls.order, wantOrder)
	}
	for index, want := range wantOrder {
		if calls.order[index] != want {
			t.Fatalf("launcher lifecycle order = %v, want prefix %v", calls.order, wantOrder)
		}
	}
}

func TestGrokSRTInitializeMismatchStopsBeforeAuthenticationAndCleansUp(t *testing.T) {
	tempDir := t.TempDir()
	fakePath := filepath.Join(tempDir, "grok")
	requestsFile := filepath.Join(tempDir, "requests.jsonl")
	script := strings.ReplaceAll(
		fakeGrokACPScript(),
		`"_meta":{"agentVersion":"0.2.118"}`,
		`"_meta":{"agentVersion":"0.2.119"}`,
	)
	writeTestExecutable(t, fakePath, []byte(script))

	launcher := &externalGrokObservedLauncher{observedRuntimeProcessLauncher: &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tempDir, "grok-home")
	policy, err := ProbeGrokSRTCapability(context.Background(), fakePath, "0.2.118", home)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("grok", Config{
		ExecutablePath: fakePath,
		CLIVersion:     "0.2.118",
		Env: map[string]string{
			"GROK_HOME":          home,
			"GROK_REQUESTS_FILE": requestsFile,
		},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		GrokRuntimePolicy:      policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := backend.Execute(context.Background(), "must-not-run", ExecOptions{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	result := <-session.Result
	if result.Status != "failed" || !strings.Contains(result.Error, "agentVersion") {
		t.Fatalf("Result = %+v, want initialize capability failure", result)
	}
	raw, err := os.ReadFile(requestsFile)
	if err != nil {
		t.Fatal(err)
	}
	requests := string(raw)
	if !strings.Contains(requests, `"method":"initialize"`) {
		t.Fatalf("initialize was not sent: %s", requests)
	}
	for _, forbidden := range []string{`"method":"authenticate"`, `"method":"session/`, `"method":"session/prompt"`} {
		if strings.Contains(requests, forbidden) {
			t.Fatalf("request %s was sent after initialize mismatch: %s", forbidden, requests)
		}
	}
	if calls := launcher.callsSnapshot(); calls.finishes == 0 {
		t.Fatalf("launcher lifecycle = %+v, want Finish after initialize mismatch", calls)
	}
}

type externalGrokObservedLauncher struct {
	*observedRuntimeProcessLauncher
}

func (*externalGrokObservedLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
func (*externalGrokObservedLauncher) EnforcesRuntimeExecutableIdentity() bool       { return true }
