package srt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestBridgeTransportPreservesRuntimeProtocol(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}

	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{
  "network": {"allowedDomains": [], "deniedDomains": [], "strictAllowlist": false, "allowLocalBinding": true},
  "filesystem": {"denyRead": [], "allowRead": [], "allowWrite": [], "denyWrite": []}
}`))
	if err != nil {
		t.Fatalf("newBridgeLauncher() error = %v", err)
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	canonicalCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(t.TempDir(), "injected")
	wantArgs := []string{
		"",
		"with spaces",
		"single'quote",
		`double"quote`,
		"Unicode-世界",
		"line one\nline two",
		"$(touch " + sentinel + ")",
		"`touch " + sentinel + "`",
		"semi;colon",
		`back\slash`,
		"--leading-dash",
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: executable,
		Args: append([]string{
			"-test.run=TestSRTBridgeHelperProcess",
			"--",
		}, wantArgs...),
		Dir: cwd,
		Env: append(os.Environ(),
			"GO_WANT_SRT_BRIDGE_HELPER=1",
			"BRIDGE_MARKER=visible",
			"MULTICA_SRT_SHOULD_NOT_LEAK=secret",
			"SRT_DEBUG=true",
		),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 3 * time.Second,
		},
	})
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	defer func() {
		if err := process.Finish(); err != nil {
			t.Errorf("Finish() error = %v", err)
		}
	}()

	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := process.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}

	startCtx, cancelStart := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelStart()
	if err := process.Start(startCtx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	payload := bytes.Repeat([]byte{0x00, 0x01, 0x7f, 0x80, 0xfe, 0xff, '\n', '\r'}, 1<<20)
	stdoutDone := make(chan []byte, 1)
	stderrDone := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(stdout)
		stdoutDone <- data
	}()
	go func() {
		data, _ := io.ReadAll(stderr)
		stderrDone <- data
	}()
	_, writeErr := stdin.Write(payload)
	closeErr := stdin.Close()
	waitErr := process.Wait()
	gotStdout := <-stdoutDone
	gotStderr := <-stderrDone
	if writeErr != nil || closeErr != nil || waitErr != nil {
		t.Fatalf("runtime protocol failed: write=%v close=%v wait=%v stderr=%s", writeErr, closeErr, waitErr, gotStderr)
	}

	if got := gotStdout; !bytes.Equal(got, payload) {
		t.Fatalf("stdout payload changed: got %d bytes, want %d", len(got), len(payload))
	}
	var metadata bridgeHelperMetadata
	if err := json.Unmarshal(bytes.TrimSpace(gotStderr), &metadata); err != nil {
		t.Fatalf("decode helper metadata: %v", err)
	}
	if !equalStrings(metadata.Args, wantArgs) {
		t.Fatalf("argv changed:\n got: %#v\nwant: %#v", metadata.Args, wantArgs)
	}
	if metadata.Cwd != canonicalCwd {
		t.Fatalf("cwd = %q, want %q", metadata.Cwd, canonicalCwd)
	}
	if metadata.Marker != "visible" {
		t.Fatalf("BRIDGE_MARKER = %q, want visible", metadata.Marker)
	}
	if metadata.NoProxy != "localhost,::1" || metadata.NoProxyLower != "localhost,::1" {
		t.Fatalf("inner NO_PROXY split = %q / %q", metadata.NoProxy, metadata.NoProxyLower)
	}
	if metadata.ControlLeak != "" || metadata.DebugLeak != "" {
		t.Fatalf("bridge controls leaked to runtime: %#v", metadata)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("quoted argv executed a sentinel side effect at %q", sentinel)
	}
}

func TestTargetEnvironmentIsAppliedOnlyInsideWrappedSupervisor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	unsandboxedMarker := filepath.Join(t.TempDir(), "node-options-ran")
	requireModule := filepath.Join(t.TempDir(), "host-injection.cjs")
	if err := os.WriteFile(requireModule, []byte(`require('node:fs').writeFileSync(`+strconv.Quote(unsandboxedMarker)+`, 'unsafe')`), 0o600); err != nil {
		t.Fatal(err)
	}
	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{
  "network": {"allowedDomains": [], "deniedDomains": [], "strictAllowlist": false, "allowLocalBinding": true},
  "filesystem": {"denyRead": [], "allowRead": [], "allowWrite": [], "denyWrite": []}
}`))
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(t.TempDir(), "target-only-bin")
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: executable,
		Args:       []string{"-test.run=TestSRTBridgeHelperProcess", "--"},
		Dir:        t.TempDir(),
		Env: mergeBridgeEnvironment(os.Environ(), map[string]string{
			"GO_WANT_SRT_BRIDGE_HELPER": "1",
			"PATH":                      targetPath,
			"NODE_OPTIONS":              "--require=" + requireModule,
		}),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 3 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Finish() })
	var stderr bytes.Buffer
	if err := process.SetStderr(&stderr); err != nil {
		t.Fatal(err)
	}
	if err := process.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v; stderr=%s", err, stderr.String())
	}
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(unsandboxedMarker); !os.IsNotExist(err) {
		t.Fatalf("target NODE_OPTIONS executed in the host bridge: %v", err)
	}
	var metadata bridgeHelperMetadata
	if err := json.Unmarshal(bytes.TrimSpace(stderr.Bytes()), &metadata); err != nil {
		t.Fatalf("decode helper metadata: %v; stderr=%s", err, stderr.String())
	}
	if metadata.Path != targetPath || metadata.NodeOptions != "--require="+requireModule {
		t.Fatalf("target environment was not preserved inside the wrapper: %#v", metadata)
	}
}

func TestBoundaryProcessEnvironmentCannotBeOverridden(t *testing.T) {
	got := boundaryProcessEnvironment([]string{
		"PATH=/usr/bin",
		processBoundaryEnvironment + "=hostile",
		"BROKEN",
	}, "daemon-owned")
	markerCount := 0
	for _, entry := range got {
		if strings.HasPrefix(entry, processBoundaryEnvironment+"=") {
			markerCount++
			if entry != processBoundaryEnvironment+"=daemon-owned" {
				t.Fatalf("process boundary marker = %q", entry)
			}
		}
	}
	if markerCount != 1 {
		t.Fatalf("process boundary marker count = %d, env=%v", markerCount, got)
	}
}

func TestBridgeTransportPreservesExitStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	for _, exitCode := range []int{1, 42} {
		t.Run(strconv.Itoa(exitCode), func(t *testing.T) {
			installation := mustResolveFakeBridgePackage(t)
			launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{
  "network": {"allowedDomains": [], "deniedDomains": [], "strictAllowlist": false, "allowLocalBinding": true},
  "filesystem": {"denyRead": [], "allowRead": [], "allowWrite": [], "denyWrite": []}
}`))
			if err != nil {
				t.Fatal(err)
			}
			process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
				Executable: "/bin/sh",
				Args:       []string{"-c", "exit " + strconv.Itoa(exitCode)},
				Dir:        t.TempDir(),
				Env:        os.Environ(),
				Termination: agent.TerminationPolicy{
					Mode:      agent.TerminationImmediateTreeKill,
					WaitDelay: 3 * time.Second,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer process.Finish()
			if err := process.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			err = process.Wait()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("Wait() error = %T %v, want *exec.ExitError", err, err)
			}
			status, ok := exitErr.Sys().(syscall.WaitStatus)
			if !ok || status.ExitStatus() != exitCode || status.Signaled() {
				t.Fatalf("WaitStatus = %#v, want exit %d", exitErr.Sys(), exitCode)
			}
		})
	}
}

func TestBridgeTransportPreservesSignalStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}

	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{
  "network": {"allowedDomains": [], "deniedDomains": [], "strictAllowlist": false, "allowLocalBinding": true},
  "filesystem": {"denyRead": [], "allowRead": [], "allowWrite": [], "denyWrite": []}
}`))
	if err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", "kill -TERM $$"},
		Dir:        t.TempDir(),
		Env:        os.Environ(),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 3 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer process.Finish()
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	err = process.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Wait() error = %T %v, want *exec.ExitError", err, err)
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("WaitStatus = %#v, want SIGTERM", exitErr.Sys())
	}
}

func TestBridgeInitializationFailureNeverLaunchesTargetOrLeaksDiagnostics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}

	const canary = "https://user:secret@example.test/path?token=bridge-canary"
	module := `export const SandboxRuntimeConfigSchema = {parse: (value) => value};
export const SandboxManager = {
  initialize: async () => { throw new Error('` + canary + `'); },
  wrapWithSandboxArgv: async (command) => ({argv: ['/bin/bash', '-c', command], env: process.env}),
  checkDependencies: () => ({errors: [], warnings: []}),
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
`
	installation := mustResolveFakePackageWithModule(t, module)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{
  "network": {"allowedDomains": [], "deniedDomains": [], "strictAllowlist": false, "allowLocalBinding": true},
  "filesystem": {"denyRead": [], "allowRead": [], "allowWrite": [], "denyWrite": []}
}`))
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "launched")
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nprintf launched >\"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: target,
		Args:       []string{marker},
		Dir:        t.TempDir(),
		Env:        os.Environ(),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 3 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer process.Finish()
	var diagnostics bytes.Buffer
	if err := process.SetStderr(&diagnostics); err != nil {
		t.Fatal(err)
	}
	err = process.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "bridge initialization failed") {
		t.Fatalf("Start() error = %v, want sanitized initialization rejection", err)
	}
	if strings.Contains(err.Error(), canary) || strings.Contains(diagnostics.String(), canary) {
		t.Fatalf("bridge diagnostics leaked canary: error=%v stderr=%q", err, diagnostics.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("target launched despite bridge initialization failure: stat error %v", err)
	}
}

func TestBridgeRejectsTargetExecutableDriftAtFinalSpawnBoundary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	launcher, err := newBridgeLauncher(mustResolveFakeBridgePackage(t), t.TempDir(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "launched")
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nprintf original >\"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := hashFile(target)
	if err != nil {
		t.Fatal(err)
	}
	canonicalTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: target,
		ExecutableIdentity: &agent.RuntimeExecutableIdentity{
			CanonicalPath: canonicalTarget,
			SHA256:        digest,
		},
		Args: []string{marker},
		Dir:  t.TempDir(),
		Env:  os.Environ(),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 3 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer process.Finish()
	if err := os.WriteFile(target, []byte("#!/bin/sh\nprintf replaced >\"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = process.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "initialization failed") {
		t.Fatalf("Start() error = %v, want final target identity rejection", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("drifted target launched: %v", err)
	}
}

func TestBridgeImportAndWrapFailuresNeverLaunchTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	const canary = "https://user:secret@example.test/path?token=pre-readiness-canary"
	tests := []struct {
		name   string
		module string
	}{
		{
			name: "import",
			module: `if (process.argv[1]?.endsWith('bridge.mjs')) throw new Error('` + canary + `');
export const SandboxRuntimeConfigSchema = {parse: (value) => value};
export const SandboxManager = {
  initialize: async () => {},
  wrapWithSandboxArgv: async (command) => ({argv: ['/bin/bash', '-c', command], env: process.env}),
  checkDependencies: () => ({errors: [], warnings: []}),
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
`,
		},
		{
			name: "wrap",
			module: `export const SandboxRuntimeConfigSchema = {parse: (value) => value};
export const SandboxManager = {
  initialize: async () => {},
  wrapWithSandboxArgv: async () => { throw new Error('` + canary + `'); },
  checkDependencies: () => ({errors: [], warnings: []}),
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			installation := mustResolveFakePackageWithModule(t, test.module)
			launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "launched")
			process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
				Executable: "/bin/sh",
				Args:       []string{"-c", `printf launched > "$1"`, "multica", marker},
				Dir:        t.TempDir(),
				Env:        os.Environ(),
				Termination: agent.TerminationPolicy{
					Mode:      agent.TerminationImmediateTreeKill,
					WaitDelay: 3 * time.Second,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer process.Finish()
			var diagnostics bytes.Buffer
			if err := process.SetStderr(&diagnostics); err != nil {
				t.Fatal(err)
			}
			err = process.Start(context.Background())
			if err == nil || !strings.Contains(err.Error(), "bridge initialization failed") {
				t.Fatalf("Start() error = %v, want pre-readiness failure", err)
			}
			if strings.Contains(err.Error(), canary) || strings.Contains(diagnostics.String(), canary) {
				t.Fatalf("diagnostics leaked canary: error=%v stderr=%q", err, diagnostics.String())
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("target launched despite %s failure: %v", test.name, err)
			}
		})
	}
}

func TestConcurrentBridgesKeepModuleStateIndependent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	module := `import fs from 'node:fs';
let fixture = '';
let cleanupMarker = '';
export const SandboxRuntimeConfigSchema = {parse: (value) => value};
export const SandboxManager = {
  initialize: async (config, callback) => {
    fixture = config.fixture;
    cleanupMarker = config.cleanup;
    if (!await callback({host: '127.0.0.1', port: 4317})) throw new Error('callback rejected');
  },
  wrapWithSandboxArgv: async (command) => ({
    argv: ['/bin/bash', '-c', command],
    env: {...process.env, FIXTURE_CONFIG: fixture},
  }),
  checkDependencies: () => ({errors: [], warnings: []}),
  cleanupAfterCommand: () => fs.writeFileSync(cleanupMarker, fixture),
  reset: async () => {},
};
`
	installation := mustResolveFakePackageWithModule(t, module)
	type run struct {
		id      string
		cwd     string
		cleanup string
		output  string
		err     error
	}
	runs := []*run{
		{id: "alpha", cwd: t.TempDir(), cleanup: filepath.Join(t.TempDir(), "cleanup")},
		{id: "beta", cwd: t.TempDir(), cleanup: filepath.Join(t.TempDir(), "cleanup")},
	}

	var group sync.WaitGroup
	for _, current := range runs {
		group.Add(1)
		go func() {
			defer group.Done()
			launcher, err := newBridgeLauncher(
				installation,
				t.TempDir(),
				json.RawMessage(`{"fixture":`+strconv.Quote(current.id)+`,"cleanup":`+strconv.Quote(current.cleanup)+`}`),
			)
			if err != nil {
				current.err = err
				return
			}
			process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
				Executable: "/bin/sh",
				Args:       []string{"-c", `printf '%s|%s|%s' "$FIXTURE_CONFIG" "$TASK_MARKER" "$PWD"`},
				Dir:        current.cwd,
				Env: append(os.Environ(),
					"TASK_MARKER="+current.id,
				),
				Termination: agent.TerminationPolicy{
					Mode:      agent.TerminationImmediateTreeKill,
					WaitDelay: 3 * time.Second,
				},
			})
			if err != nil {
				current.err = err
				return
			}
			defer process.Finish()
			stdout, err := process.StdoutPipe()
			if err != nil {
				current.err = err
				return
			}
			if err := process.SetStderr(io.Discard); err != nil {
				current.err = err
				return
			}
			if err := process.Start(context.Background()); err != nil {
				current.err = err
				return
			}
			data, readErr := io.ReadAll(stdout)
			waitErr := process.Wait()
			if readErr != nil {
				current.err = readErr
				return
			}
			if waitErr != nil {
				current.err = waitErr
				return
			}
			current.output = string(data)
		}()
	}
	group.Wait()

	for _, current := range runs {
		if current.err != nil {
			t.Fatalf("bridge %s failed: %v", current.id, current.err)
		}
		canonicalCwd, err := filepath.EvalSymlinks(current.cwd)
		if err != nil {
			t.Fatal(err)
		}
		want := current.id + "|" + current.id + "|" + canonicalCwd
		if current.output != want {
			t.Fatalf("bridge %s output = %q, want %q", current.id, current.output, want)
		}
		cleanup, err := os.ReadFile(current.cleanup)
		if err != nil {
			t.Fatalf("bridge %s cleanup marker: %v", current.id, err)
		}
		if string(cleanup) != current.id {
			t.Fatalf("bridge %s cleanup state = %q", current.id, cleanup)
		}
	}
}

func TestBridgeStderrConfigurationIsMutuallyExclusive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{
  "network": {"allowedDomains": [], "deniedDomains": [], "strictAllowlist": false, "allowLocalBinding": true},
  "filesystem": {"denyRead": [], "allowRead": [], "allowWrite": [], "denyWrite": []}
}`))
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(t *testing.T) agent.RuntimeProcess {
		t.Helper()
		process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
			Executable: "/bin/sh",
			Args:       []string{"-c", "exit 0"},
			Dir:        t.TempDir(),
			Env:        os.Environ(),
			Termination: agent.TerminationPolicy{
				Mode:      agent.TerminationImmediateTreeKill,
				WaitDelay: 3 * time.Second,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = process.Finish() })
		return process
	}

	t.Run("writer then pipe", func(t *testing.T) {
		process := prepare(t)
		if err := process.SetStderr(io.Discard); err != nil {
			t.Fatal(err)
		}
		if _, err := process.StderrPipe(); err == nil {
			t.Fatal("StderrPipe() succeeded after SetStderr()")
		}
	})
	t.Run("pipe then writer", func(t *testing.T) {
		process := prepare(t)
		pipe, err := process.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()
		if err := process.SetStderr(io.Discard); err == nil {
			t.Fatal("SetStderr() succeeded after StderrPipe()")
		}
	})
}

type bridgeHelperMetadata struct {
	Args         []string `json:"args"`
	Cwd          string   `json:"cwd"`
	Marker       string   `json:"marker"`
	NoProxy      string   `json:"no_proxy_upper"`
	NoProxyLower string   `json:"no_proxy_lower"`
	ControlLeak  string   `json:"control_leak"`
	DebugLeak    string   `json:"debug_leak"`
	Home         string   `json:"home"`
	TempDir      string   `json:"tmpdir"`
	ClaudeTemp   string   `json:"claude_tmpdir"`
	LegacyTemp   string   `json:"legacy_claude_tmpdir"`
	Path         string   `json:"path"`
	NodeOptions  string   `json:"node_options"`
}

func TestSRTBridgeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SRT_BRIDGE_HELPER") != "1" {
		return
	}
	separator := -1
	for i, arg := range os.Args {
		if arg == "--" {
			separator = i
			break
		}
	}
	if separator < 0 {
		os.Exit(91)
	}
	cwd, err := os.Getwd()
	if err != nil {
		os.Exit(92)
	}
	metadata := bridgeHelperMetadata{
		Args:         append([]string(nil), os.Args[separator+1:]...),
		Cwd:          cwd,
		Marker:       os.Getenv("BRIDGE_MARKER"),
		NoProxy:      os.Getenv("NO_PROXY"),
		NoProxyLower: os.Getenv("no_proxy"),
		ControlLeak:  os.Getenv("MULTICA_SRT_SHOULD_NOT_LEAK"),
		DebugLeak:    os.Getenv("SRT_DEBUG"),
		Home:         os.Getenv("HOME"),
		TempDir:      os.Getenv("TMPDIR"),
		ClaudeTemp:   os.Getenv("CLAUDE_CODE_TMPDIR"),
		LegacyTemp:   os.Getenv("CLAUDE_TMPDIR"),
		Path:         os.Getenv("PATH"),
		NodeOptions:  os.Getenv("NODE_OPTIONS"),
	}
	if err := json.NewEncoder(os.Stderr).Encode(metadata); err != nil {
		os.Exit(93)
	}
	if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
		os.Exit(94)
	}
	os.Exit(0)
}

func mustResolveFakeBridgePackage(t *testing.T) Installation {
	t.Helper()
	module := `export const SandboxRuntimeConfigSchema = {parse: (value) => value};
export const SandboxManager = {
  initialize: async () => {},
  wrapWithSandboxArgv: async (command) => ({argv: ['/bin/bash', '-c', command], env: process.env}),
  checkDependencies: () => ({errors: [], warnings: []}),
  cleanupAfterCommand: () => {},
  reset: async () => {},
};
`
	return mustResolveFakePackageWithModule(t, module)
}

func mustResolveFakePackageWithModule(t *testing.T, module string) Installation {
	t.Helper()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("repository test environment does not provide Node.js")
	}
	binDir := t.TempDir()
	packageRoot := filepath.Join(t.TempDir(), "lib", "node_modules", "@anthropic-ai", "sandbox-runtime")
	mustWriteSupportedPackage(t, packageRoot)
	if err := os.WriteFile(filepath.Join(packageRoot, "dist", "index.js"), []byte(module), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, nodePath, filepath.Join(binDir, "node"))
	mustSymlink(t, filepath.Join(packageRoot, "dist", "cli.js"), filepath.Join(binDir, "srt"))
	mustWriteFakePlatformDependencies(t, binDir)
	installation, err := NewInstallationResolver().Resolve(context.Background(), binDir)
	if err != nil {
		t.Fatalf("resolve fake bridge package: %v", err)
	}
	return installation
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
