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
	"sync"
	"testing"
	"time"
)

func TestSelectRuntimeProcessLauncherRejectsNil(t *testing.T) {
	selection, err := SelectRuntimeProcessLauncher(nil)
	if err == nil || !strings.Contains(err.Error(), "selected runtime process launcher is nil") {
		t.Fatalf("SelectRuntimeProcessLauncher(nil) error = %v", err)
	}
	if selection.launcher != nil {
		t.Fatal("nil selection unexpectedly retained a launcher")
	}
	if !selection.selected {
		t.Fatal("nil selection lost explicit-selection state")
	}
	if _, prepareErr := selection.resolve().Prepare(context.Background(), RuntimeProcessSpec{}); prepareErr == nil {
		t.Fatal("ignored selection error silently resolved to direct execution")
	}
}

func TestRuntimeProcessLauncherExternalSandboxMarkerIsExplicit(t *testing.T) {
	direct, err := SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
	if err != nil {
		t.Fatal(err)
	}
	if direct.isExternalSandbox() {
		t.Fatal("direct launcher was promoted to an external sandbox")
	}
	launcher := &markedExternalRuntimeProcessLauncher{RuntimeProcessLauncher: &captureRuntimeProcessLauncher{}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	if !selection.isExternalSandbox() || selection.resolve() != launcher {
		t.Fatalf("external-sandbox marker = %#v, want selected marked launcher", selection)
	}
}

func TestDirectRuntimeProcessLauncherStdioAndFinish(t *testing.T) {
	launcher := NewDirectRuntimeProcessLauncher()
	process, err := launcher.Prepare(context.Background(), RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `read line; printf 'out:%s' "$line"; printf 'err:%s' "$line" >&2`},
		Env:        os.Environ(),
		Termination: TerminationPolicy{
			Mode:      TerminationImmediateTreeKill,
			WaitDelay: time.Second,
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
		t.Fatalf("StdinPipe() error = %v", err)
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe() error = %v", err)
	}
	var stderr bytes.Buffer
	if err := process.SetStderr(&stderr); err != nil {
		t.Fatalf("SetStderr() error = %v", err)
	}
	if err := process.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if process.PID() <= 0 {
		t.Fatalf("PID() = %d", process.PID())
	}
	if _, err := io.WriteString(stdin, "hello\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	output, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if err := process.Wait(); err != nil {
		t.Fatalf("Wait() error = %v", err)
	}
	if got, want := string(output), "out:hello"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := stderr.String(), "err:hello"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

func TestDirectRuntimeProcessCancelledStartConsumesCall(t *testing.T) {
	launcher := NewDirectRuntimeProcessLauncher()
	process, err := launcher.Prepare(context.Background(), RuntimeProcessSpec{
		Executable: "must-not-start",
		Termination: TerminationPolicy{
			Mode:      TerminationImmediateTreeKill,
			WaitDelay: time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := process.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("first Start() error = %v, want context.Canceled", err)
	}
	if err := process.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("second Start() error = %v, want once-only rejection", err)
	}
	if err := process.SetStderr(io.Discard); err == nil || !strings.Contains(err.Error(), "before Start") {
		t.Fatalf("SetStderr() after consumed Start error = %v", err)
	}
	if err := process.Finish(); err != nil {
		t.Fatalf("Finish() after cancelled Start = %v", err)
	}
}

func TestProviderRuntimeLaunchSpecsUseSelectedLauncher(t *testing.T) {
	executableName, resolvedExecutable := installCaptureExecutable(t)
	startErr := errors.New("capture start stopped launch")

	tests := []struct {
		name       string
		agentType  string
		opts       ExecOptions
		wantArgs   []string
		wantPolicy TerminationPolicy
	}{
		{
			name:      "claude",
			agentType: "claude",
			opts:      ExecOptions{Cwd: "/tmp/claude-cwd", Model: "claude-test", Timeout: time.Second},
			wantArgs: []string{
				"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose",
				"--permission-mode", "bypassPermissions", "--disallowedTools", "AskUserQuestion", "--model", "claude-test",
			},
			wantPolicy: TerminationPolicy{Mode: TerminationGracefulThenTreeKill, GracePeriod: claudeTerminateGrace(), WaitDelay: 10 * time.Second},
		},
		{
			name:       "codex",
			agentType:  "codex",
			opts:       ExecOptions{Cwd: "/tmp/codex-cwd", Timeout: time.Second},
			wantArgs:   []string{"app-server", "--listen", "stdio://"},
			wantPolicy: TerminationPolicy{Mode: TerminationImmediateTreeKill, WaitDelay: codexProcessWaitDelay()},
		},
		{
			name:       "kimi",
			agentType:  "kimi",
			opts:       ExecOptions{Cwd: "/tmp/kimi-cwd", Timeout: time.Second},
			wantArgs:   []string{"acp"},
			wantPolicy: TerminationPolicy{Mode: TerminationImmediateTreeKill, WaitDelay: 10 * time.Second},
		},
		{
			name:       "grok",
			agentType:  "grok",
			opts:       ExecOptions{Cwd: "/tmp/grok-cwd", Timeout: time.Second},
			wantArgs:   []string{"--no-auto-update", "agent", "--always-approve", "stdio"},
			wantPolicy: TerminationPolicy{Mode: TerminationImmediateTreeKill, WaitDelay: 10 * time.Second},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			process := &captureRuntimeProcess{startErr: startErr}
			launcher := &captureRuntimeProcessLauncher{process: process}
			selection, err := SelectRuntimeProcessLauncher(launcher)
			if err != nil {
				t.Fatalf("SelectRuntimeProcessLauncher() error = %v", err)
			}
			backend, err := New(tt.agentType, Config{
				ExecutablePath:         executableName,
				Env:                    map[string]string{"MULTICA_CAPTURE": tt.name, "PATH": "/child/path/must/not/resolve"},
				Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
				RuntimeProcessLauncher: selection,
			})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			if _, err := backend.Execute(context.Background(), "prompt", tt.opts); !errors.Is(err, startErr) {
				t.Fatalf("Execute() error = %v, want %v", err, startErr)
			}

			specs := launcher.specsSnapshot()
			if len(specs) != 1 {
				t.Fatalf("Prepare() specs = %d, want 1", len(specs))
			}
			spec := specs[0]
			if spec.Executable != resolvedExecutable {
				t.Fatalf("Executable = %q, want resolved path %q", spec.Executable, resolvedExecutable)
			}
			if !reflect.DeepEqual(spec.Args, tt.wantArgs) {
				t.Fatalf("Args = %#v, want %#v", spec.Args, tt.wantArgs)
			}
			if spec.Dir != tt.opts.Cwd {
				t.Fatalf("Dir = %q, want %q", spec.Dir, tt.opts.Cwd)
			}
			if !envHasNonEmpty(spec.Env, "MULTICA_CAPTURE") {
				t.Fatalf("Env does not contain selected provider marker: %#v", spec.Env)
			}
			if spec.Termination != tt.wantPolicy {
				t.Fatalf("Termination = %#v, want %#v", spec.Termination, tt.wantPolicy)
			}
			if !process.finished {
				t.Fatal("Finish() was not called after Start() failed")
			}
		})
	}
}

func TestProviderPrepareFailureDoesNotFallBackToDirectLaunch(t *testing.T) {
	executableName, _ := installCaptureExecutable(t)
	prepareErr := errors.New("selected launcher prepare failed")
	launcher := &captureRuntimeProcessLauncher{prepareErr: prepareErr}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatalf("SelectRuntimeProcessLauncher() error = %v", err)
	}
	for _, agentType := range []string{"claude", "codex", "kimi", "grok"} {
		t.Run(agentType, func(t *testing.T) {
			backend, err := New(agentType, Config{
				ExecutablePath:         executableName,
				Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
				RuntimeProcessLauncher: selection,
			})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			if _, err := backend.Execute(context.Background(), "prompt", ExecOptions{Timeout: time.Second}); !errors.Is(err, prepareErr) {
				t.Fatalf("Execute() error = %v, want %v", err, prepareErr)
			}
		})
	}
}

func TestProviderStartFailureIncludesFinishFailure(t *testing.T) {
	executableName, _ := installCaptureExecutable(t)
	startErr := errors.New("selected process start failed")
	finishErr := errors.New("selected process finish failed")
	for _, agentType := range []string{"claude", "codex", "kimi", "grok"} {
		t.Run(agentType, func(t *testing.T) {
			process := &captureRuntimeProcess{startErr: startErr, finishErr: finishErr}
			selection, err := SelectRuntimeProcessLauncher(&captureRuntimeProcessLauncher{process: process})
			if err != nil {
				t.Fatal(err)
			}
			backend, err := New(agentType, Config{
				ExecutablePath:         executableName,
				Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
				RuntimeProcessLauncher: selection,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = backend.Execute(context.Background(), "prompt", ExecOptions{Timeout: time.Second})
			if !errors.Is(err, startErr) || !errors.Is(err, finishErr) {
				t.Fatalf("Execute() error = %v, want start and finish failures", err)
			}
		})
	}
}

func TestACPEarlyProtocolFailureIncludesFinishFailure(t *testing.T) {
	executableName, _ := installCaptureExecutable(t)
	finishErr := errors.New("selected early finish failed")
	for _, agentType := range []string{"kimi", "grok"} {
		t.Run(agentType, func(t *testing.T) {
			process := &captureRuntimeProcess{finishErr: finishErr}
			selection, err := SelectRuntimeProcessLauncher(&captureRuntimeProcessLauncher{process: process})
			if err != nil {
				t.Fatal(err)
			}
			backend, err := New(agentType, Config{
				ExecutablePath:         executableName,
				Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
				RuntimeProcessLauncher: selection,
			})
			if err != nil {
				t.Fatal(err)
			}
			session, err := backend.Execute(context.Background(), "prompt", ExecOptions{Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				for range session.Messages {
				}
			}()
			result := <-session.Result
			if result.Status != "failed" || !strings.Contains(result.Error, "initialize failed") || !strings.Contains(result.Error, finishErr.Error()) {
				t.Fatalf("Result = %+v, want protocol and cleanup failures", result)
			}
		})
	}
}

func installCaptureExecutable(t *testing.T) (string, string) {
	t.Helper()
	const name = "captured-agent"
	path := t.TempDir() + string(os.PathSeparator) + name
	writeTestExecutable(t, path, []byte("#!/bin/sh\nexit 0\n"))
	t.Setenv("PATH", filepath.Dir(path))
	return name, path
}

type captureRuntimeProcessLauncher struct {
	mu         sync.Mutex
	specs      []RuntimeProcessSpec
	process    RuntimeProcess
	prepareErr error
}

type markedExternalRuntimeProcessLauncher struct{ RuntimeProcessLauncher }

func (*markedExternalRuntimeProcessLauncher) IsExternalSandboxRuntimeProcessLauncher() bool {
	return true
}

func (l *captureRuntimeProcessLauncher) Prepare(_ context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error) {
	l.mu.Lock()
	var executableIdentity *RuntimeExecutableIdentity
	if spec.ExecutableIdentity != nil {
		identity := *spec.ExecutableIdentity
		executableIdentity = &identity
	}
	l.specs = append(l.specs, RuntimeProcessSpec{
		Executable:         spec.Executable,
		ExecutableIdentity: executableIdentity,
		Args:               append([]string(nil), spec.Args...),
		Dir:                spec.Dir,
		Env:                append([]string(nil), spec.Env...),
		Termination:        spec.Termination,
	})
	l.mu.Unlock()
	if l.prepareErr != nil {
		return nil, l.prepareErr
	}
	return l.process, nil
}

func (l *captureRuntimeProcessLauncher) specsSnapshot() []RuntimeProcessSpec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]RuntimeProcessSpec(nil), l.specs...)
}

type captureRuntimeProcess struct {
	mu           sync.Mutex
	stdinErr     error
	stdoutErr    error
	stderrErr    error
	startErr     error
	waitErr      error
	terminateErr error
	finishErr    error
	finished     bool
	waits        int
	terminates   int
	finishes     int
}

func (p *captureRuntimeProcess) StdinPipe() (io.WriteCloser, error) {
	if p.stdinErr != nil {
		return nil, p.stdinErr
	}
	return nopWriteCloser{Writer: io.Discard}, nil
}

func (p *captureRuntimeProcess) StdoutPipe() (io.ReadCloser, error) {
	if p.stdoutErr != nil {
		return nil, p.stdoutErr
	}
	return io.NopCloser(strings.NewReader("")), nil
}

func (p *captureRuntimeProcess) StderrPipe() (io.ReadCloser, error) {
	if p.stderrErr != nil {
		return nil, p.stderrErr
	}
	return io.NopCloser(strings.NewReader("")), nil
}

func (p *captureRuntimeProcess) SetStderr(io.Writer) error   { return nil }
func (p *captureRuntimeProcess) Start(context.Context) error { return p.startErr }
func (p *captureRuntimeProcess) Wait() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waits++
	return p.waitErr
}
func (p *captureRuntimeProcess) PID() int { return 0 }
func (p *captureRuntimeProcess) Terminate(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.terminates++
	return p.terminateErr
}
func (p *captureRuntimeProcess) Finish() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finished = true
	p.finishes++
	return p.finishErr
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
