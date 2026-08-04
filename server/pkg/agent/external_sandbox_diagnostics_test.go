package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestExternalSandboxStderrDiagnosticsAreContentFree(t *testing.T) {
	t.Parallel()

	const canary = "prompt=do-not-disclose token=tok_canary https://example.test/api?secret=query_canary /arbitrary/private/canary.txt"
	acpWrite := func(provider string) func(*slog.Logger) (string, string) {
		return func(logger *slog.Logger) (string, string) {
			sniffer := newACPProviderErrorSniffer(provider)
			sink := newACPProviderStderrSink(logger, "["+provider+":stderr] ", sniffer, true)
			_, _ = sink.Write([]byte("❌ API call failed after 3 retries: Error: " + canary + "\n"))
			status, diagnostic := promoteACPResultOnProviderErrorSuppressed("completed", "", "", sniffer)
			if status != "failed" {
				t.Fatalf("status = %q, want failed", status)
			}
			return diagnostic, sniffer.terminalMessage()
		}
	}
	for _, test := range []struct {
		name  string
		write func(*slog.Logger) (string, string)
	}{
		{
			name: "Codex stderr tail",
			write: func(_ *slog.Logger) (string, string) {
				stderr := newStderrTail(&bytes.Buffer{}, codexStderrTailBytes)
				_, _ = stderr.Write([]byte(canary))
				return withCodexRuntimeStderr("codex exited unsuccessfully", stderr, true), stderr.Tail()
			},
		},
		{
			name: "Codex timeout stderr tail",
			write: func(_ *slog.Logger) (string, string) {
				diagnostic := buildCodexTimeoutDiagnosticError(codexTimeoutDiagnostic{
					Kind:    codexTimeoutSemanticInactivity,
					Timeout: time.Second,
				}, canary, true)
				return diagnostic, canary
			},
		},
		{
			name: "stream-json tail",
			write: func(logger *slog.Logger) (string, string) {
				stderr := newRuntimeStderrTail(logger, "[claude:stderr] ", true, agentStderrTailBytes)
				_, _ = stderr.Write([]byte(canary))
				return withRuntimeStderr("claude exited unsuccessfully", "claude", stderr, true), stderr.Tail()
			},
		},
		{
			name:  "Kimi ACP provider error",
			write: acpWrite("kimi"),
		},
		{
			name:  "Grok ACP provider error",
			write: acpWrite("grok"),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			diagnostic, inMemory := test.write(logger)
			if !strings.Contains(inMemory, canary) {
				t.Fatalf("in-memory classification lost the provider detail: %q", inMemory)
			}
			if !strings.Contains(diagnostic, "suppressed by external sandbox policy") {
				t.Fatalf("diagnostic = %q, want stable suppression class", diagnostic)
			}
			for _, disclosed := range []string{"do-not-disclose", "tok_canary", "query_canary", "/arbitrary/private/canary.txt"} {
				if strings.Contains(diagnostic, disclosed) {
					t.Errorf("diagnostic disclosed %q: %q", disclosed, diagnostic)
				}
				if strings.Contains(logs.String(), disclosed) {
					t.Errorf("daemon log disclosed %q: %q", disclosed, logs.String())
				}
			}
		})
	}
}

func TestLegacyStderrDiagnosticsRetainExistingDisclosure(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	stderr := newRuntimeStderrTail(logger, "[claude:stderr] ", false, agentStderrTailBytes)
	_, _ = stderr.Write([]byte("legacy diagnostic\n"))
	diagnostic := withRuntimeStderr("claude exited unsuccessfully", "claude", stderr, false)
	if !strings.Contains(diagnostic, "legacy diagnostic") || !strings.Contains(logs.String(), "legacy diagnostic") {
		t.Fatalf("legacy disclosure changed: diagnostic=%q logs=%q", diagnostic, logs.String())
	}
}
