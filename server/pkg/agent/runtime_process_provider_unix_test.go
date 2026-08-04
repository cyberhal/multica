//go:build unix

package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSelectedIdentityLauncherSuccessfulProviderProtocols(t *testing.T) {
	for _, agentType := range []string{"claude", "codex", "kimi", "grok"} {
		t.Run(agentType, func(t *testing.T) {
			result, calls := executeObservedProvider(t, agentType, nil)
			if result.Status != "completed" {
				t.Fatalf("Result = %+v, want completed", result)
			}
			if calls.waits == 0 || calls.finishes == 0 {
				t.Fatalf("lifecycle calls = %+v, want Wait and Finish", calls)
			}
			if (agentType == "kimi" || agentType == "grok") && calls.terminates == 0 {
				t.Fatalf("lifecycle calls = %+v, want ACP Terminate", calls)
			}
		})
	}
}

func TestSelectedIdentityLauncherFinishFailurePrecedesProviderResult(t *testing.T) {
	finishErr := errors.New("identity launcher finish failed")
	for _, agentType := range []string{"claude", "codex", "kimi", "grok"} {
		t.Run(agentType, func(t *testing.T) {
			result, calls := executeObservedProvider(t, agentType, finishErr)
			if result.Status != "failed" || !strings.Contains(result.Error, finishErr.Error()) {
				t.Fatalf("Result = %+v, want cleanup failure", result)
			}
			if calls.finishes == 0 {
				t.Fatalf("Result arrived before Finish: %+v", calls)
			}
		})
	}
}

func TestSelectedIdentityLauncherTerminateFailureFailsACPResult(t *testing.T) {
	terminateErr := errors.New("identity launcher terminate failed")
	for _, agentType := range []string{"kimi", "grok"} {
		t.Run(agentType, func(t *testing.T) {
			fakePath := writeSuccessfulProviderExecutable(t, agentType)
			launcher := &observedRuntimeProcessLauncher{
				delegate:     NewDirectRuntimeProcessLauncher(),
				terminateErr: terminateErr,
			}
			result := executeProviderWithObservedLauncher(t, agentType, fakePath, launcher)
			if result.Status != "failed" || !strings.Contains(result.Error, terminateErr.Error()) {
				t.Fatalf("Result = %+v, want terminate failure", result)
			}
		})
	}
}

func TestRuntimeReadyFailureStopsBeforeProviderInputAndFinishesProcess(t *testing.T) {
	callbackErr := errors.New("task start transition failed")
	for _, agentType := range []string{"claude", "kimi", "grok"} {
		t.Run(agentType, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "provider-read-input")
			fakePath := filepath.Join(t.TempDir(), agentType)
			writeTestExecutable(t, fakePath, []byte(`#!/bin/sh
if IFS= read -r _; then
  printf '%s' read > "$READ_MARKER"
fi
sleep 30
`))
			launcher := &observedRuntimeProcessLauncher{delegate: NewDirectRuntimeProcessLauncher()}
			selection, err := SelectRuntimeProcessLauncher(launcher)
			if err != nil {
				t.Fatal(err)
			}
			backend, err := New(agentType, Config{
				ExecutablePath:         fakePath,
				Env:                    map[string]string{"READ_MARKER": marker},
				Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
				RuntimeProcessLauncher: selection,
			})
			if err != nil {
				t.Fatal(err)
			}
			callbackCalls := 0
			_, err = backend.Execute(context.Background(), "prompt", ExecOptions{
				Timeout: time.Second,
				OnRuntimeReady: func() error {
					callbackCalls++
					if calls := launcher.callsSnapshot(); calls.starts != 1 {
						t.Fatalf("lifecycle calls at readiness = %+v, want one successful Start", calls)
					}
					return callbackErr
				},
			})
			if err == nil || !strings.Contains(err.Error(), callbackErr.Error()) {
				t.Fatalf("Execute error = %v, want readiness failure", err)
			}
			if callbackCalls != 1 {
				t.Fatalf("readiness callback calls = %d, want 1", callbackCalls)
			}
			calls := launcher.callsSnapshot()
			if calls.finishes != 1 {
				t.Fatalf("lifecycle calls = %+v, want Finish before return", calls)
			}
			if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
				t.Fatalf("provider consumed input before readiness failure: %v", statErr)
			}
		})
	}
}

func TestSelectedIdentityLauncherCodexForcedTerminateFailureFailsResult(t *testing.T) {
	codexGracefulShutdownTimeoutNanos.Store(int64(50 * time.Millisecond))
	t.Cleanup(func() { codexGracefulShutdownTimeoutNanos.Store(0) })
	terminateErr := errors.New("identity launcher codex terminate failed")
	fakePath := filepath.Join(t.TempDir(), "codex")
	writeTestExecutable(t, fakePath, []byte(`#!/bin/sh
IFS= read -r _
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'
IFS= read -r _
IFS= read -r _
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr-launcher"}}}'
IFS= read -r _
printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-launcher","turn":{"id":"turn-launcher","status":"completed"}}}'
sleep 30
`))
	launcher := &observedRuntimeProcessLauncher{
		delegate:     NewDirectRuntimeProcessLauncher(),
		terminateErr: terminateErr,
	}
	result := executeProviderWithObservedLauncher(t, "codex", fakePath, launcher)
	if result.Status != "failed" || !strings.Contains(result.Error, terminateErr.Error()) {
		t.Fatalf("Result = %+v, want forced terminate failure", result)
	}
}

func executeObservedProvider(t *testing.T, agentType string, finishErr error) (Result, observedLifecycleCalls) {
	t.Helper()
	fakePath := writeSuccessfulProviderExecutable(t, agentType)
	launcher := &observedRuntimeProcessLauncher{
		delegate:  NewDirectRuntimeProcessLauncher(),
		finishErr: finishErr,
	}
	result := executeProviderWithObservedLauncher(t, agentType, fakePath, launcher)
	return result, launcher.callsSnapshot()
}

func executeProviderWithObservedLauncher(t *testing.T, agentType, fakePath string, launcher *observedRuntimeProcessLauncher) Result {
	t.Helper()
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New(agentType, Config{
		ExecutablePath:         fakePath,
		Env:                    map[string]string{"IS_SANDBOX": "1"},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt", ExecOptions{
		Timeout:                   5 * time.Second,
		HandshakeTimeout:          time.Second,
		SemanticInactivityTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	select {
	case result := <-session.Result:
		return result
	case <-ctx.Done():
		t.Fatalf("provider result timed out: %v", ctx.Err())
		return Result{}
	}
}

func writeSuccessfulProviderExecutable(t *testing.T, agentType string) string {
	t.Helper()
	var script string
	switch agentType {
	case "claude":
		script = `#!/bin/sh
IFS= read -r _
printf '%s\n' '{"type":"system","subtype":"init","session_id":"sess-launcher"}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"sess-launcher","result":"done"}'
`
	case "codex":
		script = `#!/bin/sh
if [ "$1" = "--version" ]; then echo "codex-cli launcher-test"; exit 0; fi
IFS= read -r _
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'
IFS= read -r _
IFS= read -r _
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr-launcher"}}}'
IFS= read -r _
printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr-launcher","turnId":"turn-launcher","item":{"type":"agentMessage","id":"msg-launcher","text":"done"}}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-launcher","turn":{"id":"turn-launcher","status":"completed"}}}'
`
	case "kimi":
		script = `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{}}}\n' "$id" ;;
    *'"method":"session/new"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses-launcher"}}\n' "$id" ;;
    *'"method":"session/prompt"'*)
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-launcher","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done"}}}}\n'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      exit 0 ;;
  esac
done
`
	case "grok":
		script = fakeGrokACPScript()
	default:
		t.Fatalf("unknown provider %q", agentType)
	}
	path := filepath.Join(t.TempDir(), agentType)
	writeTestExecutable(t, path, []byte(script))
	return path
}

type observedRuntimeProcessLauncher struct {
	delegate     RuntimeProcessLauncher
	finishErr    error
	terminateErr error

	mu      sync.Mutex
	process *observedRuntimeProcess
}

func (l *observedRuntimeProcessLauncher) Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error) {
	process, err := l.delegate.Prepare(ctx, spec)
	if err != nil {
		return nil, err
	}
	observed := &observedRuntimeProcess{RuntimeProcess: process, finishErr: l.finishErr, terminateErr: l.terminateErr}
	l.mu.Lock()
	l.process = observed
	l.mu.Unlock()
	return observed, nil
}

func (l *observedRuntimeProcessLauncher) callsSnapshot() observedLifecycleCalls {
	l.mu.Lock()
	process := l.process
	l.mu.Unlock()
	if process == nil {
		return observedLifecycleCalls{}
	}
	return process.callsSnapshot()
}

type observedLifecycleCalls struct {
	starts     int
	waits      int
	terminates int
	finishes   int
	order      []string
}

type observedRuntimeProcess struct {
	RuntimeProcess
	finishErr    error
	terminateErr error

	mu    sync.Mutex
	calls observedLifecycleCalls
}

func (p *observedRuntimeProcess) Start(ctx context.Context) error {
	err := p.RuntimeProcess.Start(ctx)
	if err == nil {
		p.mu.Lock()
		p.calls.starts++
		p.calls.order = append(p.calls.order, "start")
		p.mu.Unlock()
	}
	return err
}

func (p *observedRuntimeProcess) Wait() error {
	p.mu.Lock()
	p.calls.waits++
	p.calls.order = append(p.calls.order, "wait")
	p.mu.Unlock()
	return p.RuntimeProcess.Wait()
}

func (p *observedRuntimeProcess) Terminate(ctx context.Context) error {
	p.mu.Lock()
	p.calls.terminates++
	p.calls.order = append(p.calls.order, "terminate")
	p.mu.Unlock()
	return errors.Join(p.RuntimeProcess.Terminate(ctx), p.terminateErr)
}

func (p *observedRuntimeProcess) Finish() error {
	p.mu.Lock()
	p.calls.finishes++
	p.calls.order = append(p.calls.order, "finish")
	p.mu.Unlock()
	return errors.Join(p.RuntimeProcess.Finish(), p.finishErr)
}

func (p *observedRuntimeProcess) callsSnapshot() observedLifecycleCalls {
	p.mu.Lock()
	defer p.mu.Unlock()
	snapshot := p.calls
	snapshot.order = append([]string(nil), p.calls.order...)
	return snapshot
}
