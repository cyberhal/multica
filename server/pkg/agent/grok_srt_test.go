package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGrokSRTRuntimePolicyRequiresPinnedGenerationAndExternalLauncher(t *testing.T) {
	home := filepath.Join(t.TempDir(), "grok-home")
	if _, err := NewGrokSRTRuntimePolicy("not-a-version", home); err == nil {
		t.Fatal("NewGrokSRTRuntimePolicy accepted an unparseable Grok version")
	}
	if _, err := NewGrokSRTRuntimePolicy("0.2.117", home); err == nil {
		t.Fatal("NewGrokSRTRuntimePolicy accepted an unverified Grok generation")
	}
	if _, err := NewGrokSRTRuntimePolicy("0.2.118", "."); err == nil {
		t.Fatal("NewGrokSRTRuntimePolicy accepted a relative GROK_HOME")
	}
	policy, err := NewGrokSRTRuntimePolicy("0.2.118", home)
	if err != nil {
		t.Fatalf("NewGrokSRTRuntimePolicy() error = %v", err)
	}
	if _, err := New("grok", Config{GrokRuntimePolicy: policy}); err == nil {
		t.Fatal("New(grok) accepted SRT policy without an explicitly selected launcher")
	}
	direct, err := SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New("grok", Config{GrokRuntimePolicy: policy, RuntimeProcessLauncher: direct}); err == nil {
		t.Fatal("New(grok) accepted the direct launcher for SRT policy")
	}
}

func TestGrokSRTRuntimePinsInnerPolicyStateAndLocalLeader(t *testing.T) {
	executable, resolvedExecutable := installCaptureExecutable(t)
	startErr := errors.New("stop after launch capture")
	process := &captureRuntimeProcess{startErr: startErr}
	launcher := &captureRuntimeProcessLauncher{process: process}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "grok-home")
	policy, err := NewGrokSRTRuntimePolicy("0.2.118", home)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("grok", Config{
		ExecutablePath: executable,
		Env: map[string]string{
			"GROK_HOME":    "/attacker/home",
			"GROK_SANDBOX": "strict",
			"grok_home":    "/attacker/case-alias",
		},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		GrokRuntimePolicy:      policy,
	})
	if err != nil {
		t.Fatalf("New(grok) error = %v", err)
	}
	_, err = backend.Execute(context.Background(), "prompt", ExecOptions{
		Cwd:        "/tmp/grok-cwd",
		Timeout:    time.Second,
		ExtraArgs:  []string{"--disable-web-search"},
		CustomArgs: []string{"--rules", "keep this"},
	})
	if !errors.Is(err, startErr) {
		t.Fatalf("Execute() error = %v, want %v", err, startErr)
	}
	specs := launcher.specsSnapshot()
	if len(specs) != 1 {
		t.Fatalf("launcher specs = %d, want 1", len(specs))
	}
	spec := specs[0]
	if spec.Executable != resolvedExecutable {
		t.Fatalf("Executable = %q, want %q", spec.Executable, resolvedExecutable)
	}
	wantArgs := []string{
		"--no-auto-update", "--sandbox", "off", "agent", "--always-approve", "--no-leader",
		"--disable-web-search", "--rules", "keep this", "stdio",
	}
	if !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("Args = %#v, want %#v", spec.Args, wantArgs)
	}
	if got, ok := lastEnvValue(spec.Env, "GROK_HOME"); !ok || got != home {
		t.Fatalf("GROK_HOME = %q, %v; want %q", got, ok, home)
	}
	if got, ok := lastEnvValue(spec.Env, "GROK_SANDBOX"); !ok || got != "off" {
		t.Fatalf("GROK_SANDBOX = %q, %v; want off", got, ok)
	}
	for _, key := range []string{"GROK_HOME", "GROK_SANDBOX"} {
		if count := countEnvKey(spec.Env, key); count != 1 {
			t.Fatalf("%s entries = %d, want exactly one managed value", key, count)
		}
	}
	for _, forbidden := range []string{"--no-subagents", "--leader"} {
		for _, arg := range spec.Args {
			if arg == forbidden {
				t.Fatalf("Args include %q; async subagents must remain available under the local in-process leader", forbidden)
			}
		}
	}
}

func TestGrokSRTRuntimeRejectsSecurityOwnerArgsBeforeLaunch(t *testing.T) {
	executable, _ := installCaptureExecutable(t)
	policy, err := NewGrokSRTRuntimePolicy("0.2.118", filepath.Join(t.TempDir(), "grok-home"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		extra  []string
		custom []string
	}{
		{name: "fixed sandbox", extra: []string{"--sandbox", "workspace"}},
		{name: "custom leader", custom: []string{"--leader"}},
		{name: "custom approval", custom: []string{"--permission-mode=bypassPermissions"}},
		{name: "custom plugin", custom: []string{"--plugin-dir", "/tmp/plugin"}},
		{name: "custom sandbox inline", custom: []string{"--sandbox=off"}},
		{name: "argument sentinel", custom: []string{"--", "stdio"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			launcher := &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}
			selection, selectErr := SelectRuntimeProcessLauncher(launcher)
			if selectErr != nil {
				t.Fatal(selectErr)
			}
			backend, newErr := New("grok", Config{
				ExecutablePath: executable, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				RuntimeProcessLauncher: selection, GrokRuntimePolicy: policy,
			})
			if newErr != nil {
				t.Fatal(newErr)
			}
			if _, executeErr := backend.Execute(context.Background(), "prompt", ExecOptions{Timeout: time.Second, ExtraArgs: tt.extra, CustomArgs: tt.custom}); executeErr == nil {
				t.Fatal("Execute accepted an SRT security-owner argument")
			}
			if got := len(launcher.specsSnapshot()); got != 0 {
				t.Fatalf("launcher was prepared %d times, want 0", got)
			}
		})
	}
}

func lastEnvValue(env []string, key string) (string, bool) {
	for index := len(env) - 1; index >= 0; index-- {
		name, value, ok := strings.Cut(env[index], "=")
		if ok && strings.EqualFold(name, key) {
			return value, true
		}
	}
	return "", false
}

func countEnvKey(env []string, key string) int {
	count := 0
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, key) {
			count++
		}
	}
	return count
}
