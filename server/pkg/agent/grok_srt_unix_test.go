//go:build unix

package agent

import (
	"bytes"
	"context"
	"fmt"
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
	if result.Status != "failed" || !strings.Contains(result.Error, "grok external SRT ACP capability verification failed") {
		t.Fatalf("Result = %+v, want content-free initialize capability failure", result)
	}
	if strings.Contains(result.Error, "agentVersion") || strings.Contains(result.Error, "0.2.119") {
		t.Fatalf("Result disclosed external initialize detail: %+v", result)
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

func TestGrokSRTProtocolFailuresAreContentFree(t *testing.T) {
	for _, tc := range []struct {
		name      string
		envKey    string
		opts      ExecOptions
		wantStage string
	}{
		{name: "initialize", envKey: "GROK_INITIALIZE_FAIL", wantStage: "ACP initialize"},
		{name: "session", envKey: "GROK_SESSION_FAIL", wantStage: "ACP session"},
		{name: "set model", envKey: "GROK_SET_MODEL_FAIL", opts: ExecOptions{Model: "grok-4.5"}, wantStage: "ACP set_model"},
		{name: "prompt", envKey: "GROK_PROMPT_FAIL", wantStage: "ACP prompt"},
		{name: "process exit", envKey: "GROK_PROCESS_FAIL", wantStage: "ACP initialize"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			fakePath := filepath.Join(tempDir, "grok")
			writeTestExecutable(t, fakePath, []byte(fakeGrokACPScript()))
			policy, err := ProbeGrokSRTCapability(context.Background(), fakePath, "0.2.118", filepath.Join(tempDir, "grok-home"))
			if err != nil {
				t.Fatal(err)
			}
			launcher := &externalGrokObservedLauncher{observedRuntimeProcessLauncher: &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}}
			selection, err := SelectRuntimeProcessLauncher(launcher)
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			backend, err := New("grok", Config{
				ExecutablePath: fakePath,
				CLIVersion:     "0.2.118",
				Env: map[string]string{
					"GROK_AUTH_METHODS": "custom",
					tc.envKey:           "1",
				},
				Logger:                 slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
				RuntimeProcessLauncher: selection,
				GrokRuntimePolicy:      policy,
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.opts.Timeout = 5 * time.Second
			session, err := backend.Execute(context.Background(), "prompt-canary-input", tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				for range session.Messages {
				}
			}()
			result := <-session.Result
			if result.Status != "failed" || !strings.Contains(result.Error, "grok external SRT "+tc.wantStage+" failed") {
				t.Fatalf("Result = %+v, want content-free %s classification", result, tc.wantStage)
			}
			diagnostics := result.Error + "\n" + logs.String()
			for _, canary := range []string{
				"initialize-canary", "initialize-data-canary",
				"session-canary", "session-data-canary",
				"set-model-canary", "set-model-data-canary",
				"prompt-canary", "prompt-data-canary",
				"process-stderr-canary", "/private/provider/path",
			} {
				if strings.Contains(diagnostics, canary) {
					t.Fatalf("external diagnostics disclosed %q: %s", canary, diagnostics)
				}
			}
		})
	}
}

func TestGrokSRTAgentRequestsDoNotLeakUntrustedDiagnostics(t *testing.T) {
	tempDir := t.TempDir()
	fakePath := filepath.Join(tempDir, "grok")
	writeTestExecutable(t, fakePath, []byte(fakeGrokACPScript()))
	policy, err := ProbeGrokSRTCapability(context.Background(), fakePath, "0.2.118", filepath.Join(tempDir, "grok-home"))
	if err != nil {
		t.Fatal(err)
	}
	launcher := &externalGrokObservedLauncher{observedRuntimeProcessLauncher: &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	const canary = "untrusted-option-and-method-canary"
	var logs bytes.Buffer
	backend, err := New("grok", Config{
		ExecutablePath: fakePath,
		CLIVersion:     "0.2.118",
		Env: map[string]string{
			"GROK_AUTH_METHODS":         "custom",
			"GROK_AGENT_REQUEST_CANARY": canary,
		},
		Logger:                 slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		RuntimeProcessLauncher: selection,
		GrokRuntimePolicy:      policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := backend.Execute(context.Background(), "prompt", ExecOptions{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	result := <-session.Result
	if result.Status != "completed" {
		t.Fatalf("Result = %+v", result)
	}
	diagnostics := result.Error + "\n" + logs.String()
	if strings.Contains(diagnostics, canary) {
		t.Fatalf("external-SRT diagnostics disclosed provider-controlled method/option id: %s", diagnostics)
	}
}

func TestGrokSRTCleanupFailuresAreContentFree(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*observedRuntimeProcessLauncher, error)
	}{
		{
			name: "terminate",
			configure: func(launcher *observedRuntimeProcessLauncher, canary error) {
				launcher.terminateErr = canary
			},
		},
		{
			name: "finish",
			configure: func(launcher *observedRuntimeProcessLauncher, canary error) {
				launcher.finishErr = canary
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			fakePath := filepath.Join(tempDir, "grok")
			writeTestExecutable(t, fakePath, []byte(fakeGrokACPScript()))
			policy, err := ProbeGrokSRTCapability(context.Background(), fakePath, "0.2.118", filepath.Join(tempDir, "grok-home"))
			if err != nil {
				t.Fatal(err)
			}
			observed := &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}
			canary := fmt.Errorf("%s-cleanup-canary /private/external-cleanup-path", tc.name)
			tc.configure(observed, canary)
			launcher := &externalGrokObservedLauncher{observedRuntimeProcessLauncher: observed}
			selection, err := SelectRuntimeProcessLauncher(launcher)
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			backend, err := New("grok", Config{
				ExecutablePath:         fakePath,
				CLIVersion:             "0.2.118",
				Env:                    map[string]string{"GROK_AUTH_METHODS": "custom"},
				Logger:                 slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
				RuntimeProcessLauncher: selection,
				GrokRuntimePolicy:      policy,
			})
			if err != nil {
				t.Fatal(err)
			}
			session, err := backend.Execute(context.Background(), "prompt", ExecOptions{Timeout: 5 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				for range session.Messages {
				}
			}()
			result := <-session.Result
			if result.Status != "failed" || !strings.Contains(result.Error, "grok external SRT process cleanup failed") {
				t.Fatalf("Result = %+v, want content-free cleanup classification", result)
			}
			diagnostics := result.Error + "\n" + logs.String()
			for _, forbidden := range []string{tc.name + "-cleanup-canary", "/private/external-cleanup-path", fakePath} {
				if strings.Contains(diagnostics, forbidden) {
					t.Fatalf("cleanup diagnostics disclosed %q: %s", forbidden, diagnostics)
				}
			}
		})
	}
}

type externalGrokObservedLauncher struct {
	*observedRuntimeProcessLauncher
}

func (*externalGrokObservedLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
func (*externalGrokObservedLauncher) EnforcesRuntimeExecutableIdentity() bool       { return true }
