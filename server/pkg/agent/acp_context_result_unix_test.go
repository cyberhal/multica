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

func TestACPSetupContextEndClassification(t *testing.T) {
	for _, agentType := range []string{"grok", "kimi"} {
		for _, end := range []string{"deadline", "cancel"} {
			t.Run(agentType+"/"+end, func(t *testing.T) {
				tempDir := t.TempDir()
				readyPath := filepath.Join(tempDir, "initialize-requested")
				fakePath := filepath.Join(tempDir, agentType)
				writeTestExecutable(t, fakePath, []byte(`#!/bin/sh
IFS= read -r _
: > "$ACP_SETUP_READY"
sleep 30
`))
				backend, err := New(agentType, Config{
					ExecutablePath: fakePath,
					Env:            map[string]string{"ACP_SETUP_READY": readyPath},
					Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
				})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				timeout := 5 * time.Second
				wantStatus := "aborted"
				if end == "deadline" {
					timeout = 250 * time.Millisecond
					wantStatus = "timeout"
				}
				session, err := backend.Execute(ctx, "prompt", ExecOptions{Timeout: timeout})
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					for range session.Messages {
					}
				}()
				if end == "cancel" {
					deadline := time.Now().Add(3 * time.Second)
					for {
						if _, err := os.Stat(readyPath); err == nil {
							break
						}
						if time.Now().After(deadline) {
							t.Fatal("fake ACP runtime did not receive initialize")
						}
						time.Sleep(10 * time.Millisecond)
					}
					cancel()
				}
				select {
				case result := <-session.Result:
					if result.Status != wantStatus {
						t.Fatalf("Result = %+v, want status %q", result, wantStatus)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("setup context end did not produce a cleaned result")
				}
			})
		}
	}
}
