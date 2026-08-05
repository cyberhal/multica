package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGrokSRTRuntimePolicyRequiresPinnedGenerationAndExternalLauncher(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "grok")
	writeTestExecutable(t, executable, []byte(fakeGrokACPScript()))
	home := filepath.Join(t.TempDir(), "grok-home")
	if _, err := ProbeGrokSRTCapability(context.Background(), executable, "not-a-version", home); err == nil {
		t.Fatal("ProbeGrokSRTCapability accepted an unparseable Grok version")
	}
	for _, version := range []string{"0.2.117", "0.2.1180", "0.2.118-rc.1"} {
		if _, err := ProbeGrokSRTCapability(context.Background(), executable, version, home); err == nil {
			t.Fatalf("ProbeGrokSRTCapability accepted unverified Grok generation %q", version)
		}
	}
	if _, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", "."); err == nil {
		t.Fatal("ProbeGrokSRTCapability accepted a relative GROK_HOME")
	}
	policy, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", home)
	if err != nil {
		t.Fatalf("ProbeGrokSRTCapability() error = %v", err)
	}
	baseConfig := Config{ExecutablePath: executable, CLIVersion: "0.2.118", GrokRuntimePolicy: policy}
	if _, err := New("grok", baseConfig); err == nil {
		t.Fatal("New(grok) accepted SRT policy without an explicitly selected launcher")
	}
	direct, err := SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
	if err != nil {
		t.Fatal(err)
	}
	baseConfig.RuntimeProcessLauncher = direct
	if _, err := New("grok", baseConfig); err == nil {
		t.Fatal("New(grok) accepted the direct launcher for SRT policy")
	}
	external := &externalGrokCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{}}
	externalSelection, err := SelectRuntimeProcessLauncher(external)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New("grok", Config{ExecutablePath: executable, RuntimeProcessLauncher: externalSelection}); err == nil {
		t.Fatal("New(grok) accepted an external sandbox launcher under legacy policy")
	}
}

func TestGrokSRTCapabilityBindsExecutableAndInitializeGeneration(t *testing.T) {
	executable, _ := installGrokSRTExecutable(t)
	home := filepath.Join(t.TempDir(), "grok-home")
	policy, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &externalGrokCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	for _, response := range []string{
		`{}`,
		`{"protocolVersion":1}`,
		`{"protocolVersion":1,"_meta":{"agentVersion":"0.2.119"}}`,
		`{"protocolVersion":2,"_meta":{"agentVersion":"0.2.118"}}`,
	} {
		if err := policy.verifyInitialize([]byte(response)); err == nil {
			t.Fatalf("Grok SRT accepted unsupported initialize capability %s", response)
		}
	}

	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, append(data, []byte("\n# executable drift\n")...), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := New("grok", Config{
		ExecutablePath: executable, CLIVersion: "0.2.118", RuntimeProcessLauncher: selection, GrokRuntimePolicy: policy,
	}); err == nil {
		t.Fatal("New(grok) accepted executable drift after capability probe")
	}
}

func TestGrokSRTCapabilityRejectsExecutableCommandSurfaceDrift(t *testing.T) {
	home := filepath.Join(t.TempDir(), "grok-home")
	for _, tt := range []struct {
		name   string
		script string
	}{
		{
			name: "reported version",
			script: `#!/bin/sh
if [ "$1" = "--version" ]; then echo 'grok 0.2.119'; exit 0; fi
exit 0
`,
		},
		{
			name: "stdio route",
			script: `#!/bin/sh
if [ "$1" = "--version" ]; then echo 'grok 0.2.118'; exit 0; fi
echo 'unrelated help'
`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "grok")
			writeTestExecutable(t, executable, []byte(tt.script))
			if _, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", home); err == nil {
				t.Fatal("ProbeGrokSRTCapability accepted executable command-surface drift")
			}
		})
	}
}

func TestGrokSRTLaunchBoundaryFailuresAreContentFree(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantStage string
		configure func(*captureRuntimeProcessLauncher, *captureRuntimeProcess, *ExecOptions, error)
	}{
		{
			name: "prepare", wantStage: "process preparation",
			configure: func(launcher *captureRuntimeProcessLauncher, _ *captureRuntimeProcess, _ *ExecOptions, canary error) {
				launcher.prepareErr = canary
			},
		},
		{
			name: "stdout pipe", wantStage: "stdout setup",
			configure: func(_ *captureRuntimeProcessLauncher, process *captureRuntimeProcess, _ *ExecOptions, canary error) {
				process.stdoutErr = canary
			},
		},
		{
			name: "stdin pipe", wantStage: "stdin setup",
			configure: func(_ *captureRuntimeProcessLauncher, process *captureRuntimeProcess, _ *ExecOptions, canary error) {
				process.stdinErr = canary
			},
		},
		{
			name: "stderr pipe", wantStage: "stderr setup",
			configure: func(_ *captureRuntimeProcessLauncher, process *captureRuntimeProcess, _ *ExecOptions, canary error) {
				process.stderrErr = canary
			},
		},
		{
			name: "readiness", wantStage: "runtime readiness",
			configure: func(_ *captureRuntimeProcessLauncher, _ *captureRuntimeProcess, opts *ExecOptions, canary error) {
				opts.OnRuntimeReady = func() error { return canary }
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executable, _ := installGrokSRTExecutable(t)
			policy, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", filepath.Join(t.TempDir(), "grok-home"))
			if err != nil {
				t.Fatal(err)
			}
			process := &captureRuntimeProcess{}
			capture := &captureRuntimeProcessLauncher{process: process}
			launcher := &externalGrokCaptureLauncher{captureRuntimeProcessLauncher: capture}
			selection, err := SelectRuntimeProcessLauncher(launcher)
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			backend, err := New("grok", Config{
				ExecutablePath:         executable,
				CLIVersion:             "0.2.118",
				Logger:                 slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
				RuntimeProcessLauncher: selection,
				GrokRuntimePolicy:      policy,
			})
			if err != nil {
				t.Fatal(err)
			}
			canary := errors.New(tc.name + "-canary /private/external-srt-path")
			opts := ExecOptions{Timeout: time.Second}
			tc.configure(capture, process, &opts, canary)
			_, err = backend.Execute(context.Background(), "prompt", opts)
			if err == nil || !strings.Contains(err.Error(), "grok external SRT "+tc.wantStage+" failed") {
				t.Fatalf("Execute() error = %v, want content-free %s classification", err, tc.wantStage)
			}
			diagnostics := err.Error() + "\n" + logs.String()
			for _, forbidden := range []string{tc.name + "-canary", "/private/external-srt-path", executable} {
				if strings.Contains(diagnostics, forbidden) {
					t.Fatalf("external diagnostics disclosed %q: %s", forbidden, diagnostics)
				}
			}
		})
	}
}

func TestGrokSRTPolicyValidationBoundaryIsContentFree(t *testing.T) {
	for _, stage := range []string{"new", "execute"} {
		t.Run(stage, func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "grok-policy-path-canary")
			writeTestExecutable(t, executable, []byte(fakeGrokACPScript()))
			policy, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", filepath.Join(t.TempDir(), "grok-home"))
			if err != nil {
				t.Fatal(err)
			}
			launcher := &externalGrokCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}}
			selection, err := SelectRuntimeProcessLauncher(launcher)
			if err != nil {
				t.Fatal(err)
			}
			cfg := Config{
				ExecutablePath:         executable,
				CLIVersion:             "0.2.118",
				Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
				RuntimeProcessLauncher: selection,
				GrokRuntimePolicy:      policy,
			}
			var backend Backend
			if stage == "execute" {
				backend, err = New("grok", cfg)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(executable); err != nil {
				t.Fatal(err)
			}
			if stage == "new" {
				_, err = New("grok", cfg)
			} else {
				_, err = backend.Execute(context.Background(), "prompt", ExecOptions{Timeout: time.Second})
			}
			if err == nil || !strings.Contains(err.Error(), "grok external SRT "+GrokExternalSRTStagePolicyValidation+" failed") {
				t.Fatalf("%s error = %v, want content-free policy classification", stage, err)
			}
			for _, forbidden := range []string{"grok-policy-path-canary", executable, "executable not found"} {
				if strings.Contains(err.Error(), forbidden) {
					t.Fatalf("%s error disclosed %q: %v", stage, forbidden, err)
				}
			}
		})
	}
}

func TestGrokSRTRuntimePinsInnerPolicyStateAndLocalLeader(t *testing.T) {
	executable, resolvedExecutable := installGrokSRTExecutable(t)
	startErr := errors.New("stop after launch capture")
	process := &captureRuntimeProcess{startErr: startErr}
	launcher := &externalGrokCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: process}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "grok-home")
	policy, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", home)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("grok", Config{
		ExecutablePath: executable,
		CLIVersion:     "0.2.118",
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
	if err == nil || !strings.Contains(err.Error(), "grok external SRT process start failed") {
		t.Fatalf("Execute() error = %v, want content-free process-start classification", err)
	}
	if strings.Contains(err.Error(), startErr.Error()) {
		t.Fatalf("Execute() error disclosed external process detail: %v", err)
	}
	specs := launcher.specsSnapshot()
	if len(specs) != 1 {
		t.Fatalf("launcher specs = %d, want 1", len(specs))
	}
	spec := specs[0]
	if spec.Executable != resolvedExecutable {
		t.Fatalf("Executable = %q, want %q", spec.Executable, resolvedExecutable)
	}
	wantIdentity := policy.runtimeExecutableIdentity()
	if spec.ExecutableIdentity == nil || *spec.ExecutableIdentity != *wantIdentity {
		t.Fatalf("ExecutableIdentity = %#v, want %#v", spec.ExecutableIdentity, wantIdentity)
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
	executable, _ := installGrokSRTExecutable(t)
	policy, err := ProbeGrokSRTCapability(context.Background(), executable, "0.2.118", filepath.Join(t.TempDir(), "grok-home"))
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
		{name: "short help", custom: []string{"-h"}},
		{name: "long help", custom: []string{"--help"}},
		{name: "help command", custom: []string{"help"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			launcher := &externalGrokCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}}
			selection, selectErr := SelectRuntimeProcessLauncher(launcher)
			if selectErr != nil {
				t.Fatal(selectErr)
			}
			backend, newErr := New("grok", Config{
				ExecutablePath: executable, CLIVersion: "0.2.118", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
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

type externalGrokCaptureLauncher struct {
	*captureRuntimeProcessLauncher
}

func (*externalGrokCaptureLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
func (*externalGrokCaptureLauncher) EnforcesRuntimeExecutableIdentity() bool       { return true }

func installGrokSRTExecutable(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grok")
	writeTestExecutable(t, path, []byte(fakeGrokACPScript()))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, resolved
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
