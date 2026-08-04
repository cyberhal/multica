package agent

import (
	"context"
	"encoding/json"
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

type kimi029ContractFixture struct {
	Package           string                `json:"package"`
	Version           string                `json:"version"`
	Command           []string              `json:"command"`
	StateEnv          string                `json:"stateEnv"`
	Initialize        json.RawMessage       `json:"initialize"`
	PermissionOptions []acpPermissionOption `json:"permissionOptions"`
}

func loadKimi029ContractFixture(t *testing.T) kimi029ContractFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "kimi-code-0.29.2-contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture kimi029ContractFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func TestKimiSRTRuntimePolicyPins029Contract(t *testing.T) {
	fixture := loadKimi029ContractFixture(t)
	if fixture.Package != "@moonshot-ai/kimi-code" || fixture.StateEnv != kimiSRTStateEnv {
		t.Fatalf("fixture identity = package %q state env %q", fixture.Package, fixture.StateEnv)
	}
	if len(fixture.Command) != 1 || fixture.Command[0] != "acp" {
		t.Fatalf("fixture command = %#v, want [acp]", fixture.Command)
	}

	home := canonicalKimiTestDir(t)
	policy, err := NewKimiSRTRuntimePolicy(fixture.Version, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		CLIVersion: fixture.Version,
		Env: map[string]string{
			kimiSRTStateEnv: home,
		},
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := backend.(*kimiBackend); !ok {
		t.Fatalf("New(kimi) = %T", backend)
	}
	if err := policy.verifyInitialize(fixture.Initialize); err != nil {
		t.Fatalf("verify fixture initialize: %v", err)
	}
}

func TestKimiSRTRuntimePolicyFailsClosedBeforeLaunch(t *testing.T) {
	home := canonicalKimiTestDir(t)
	policy, err := NewKimiSRTRuntimePolicy("0.29.2", home)
	if err != nil {
		t.Fatal(err)
	}
	selectedLauncher, err := SelectRuntimeProcessLauncher(&captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{
			name: "unsupported version",
			cfg:  Config{CLIVersion: "0.30.0", Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "version changed",
		},
		{
			name: "implicit direct launcher",
			cfg:  Config{CLIVersion: "0.29.2", Env: map[string]string{kimiSRTStateEnv: home}, KimiSRTRuntimePolicy: policy},
			want: "explicitly selected",
		},
		{
			name: "selected direct launcher",
			cfg: func() Config {
				selection, selectErr := SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
				if selectErr != nil {
					t.Fatal(selectErr)
				}
				return Config{CLIVersion: "0.29.2", Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: selection, KimiSRTRuntimePolicy: policy}
			}(),
			want: "direct runtime",
		},
		{
			name: "missing state owner",
			cfg:  Config{CLIVersion: "0.29.2", RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "exactly one",
		},
		{
			name: "duplicate state owner",
			cfg: Config{CLIVersion: "0.29.2", Env: map[string]string{
				kimiSRTStateEnv:  home,
				"kimi_code_home": home,
			}, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "exactly one",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := New("kimi", test.cfg); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("New(kimi) error = %v, want %q", err, test.want)
			}
		})
	}

	for _, version := range []string{"", "0.28.9", "0.29.0", "0.29.3", "0.30.0", "1.29.0"} {
		if _, err := NewKimiSRTRuntimePolicy(version, home); err == nil {
			t.Fatalf("NewKimiSRTRuntimePolicy(%q) succeeded", version)
		}
	}
}

func TestKimi029PermissionSelectorRecognizesOnlyPinnedShape(t *testing.T) {
	fixture := loadKimi029ContractFixture(t)
	params, err := json.Marshal(map[string]any{"options": fixture.PermissionOptions})
	if err != nil {
		t.Fatal(err)
	}
	optionID, grant, ok := selectKimi029PermissionOption(params)
	if optionID != "approve_once" || !grant || !ok {
		t.Fatalf("selectKimi029PermissionOption() = (%q, %v, %v)", optionID, grant, ok)
	}

	tests := []struct {
		name      string
		params    string
		wantID    string
		wantGrant bool
		wantOK    bool
	}{
		{
			name:      "unknown allow with canonical reject denies",
			params:    `{"options":[{"optionId":"future_allow","kind":"allow_once"},{"optionId":"reject","kind":"reject_once"}]}`,
			wantID:    "reject",
			wantGrant: false,
			wantOK:    true,
		},
		{
			name:   "unknown allow without canonical reject errors",
			params: `{"options":[{"optionId":"future_allow","kind":"allow_once"}]}`,
		},
		{
			name:   "recognized id with wrong kind errors",
			params: `{"options":[{"optionId":"approve_once","kind":"allow_always"}]}`,
		},
		{
			name:   "plan choice is not guessed",
			params: `{"options":[{"optionId":"plan_opt_0","kind":"allow_once"},{"optionId":"plan_revise","kind":"reject_once"}]}`,
		},
		{name: "malformed", params: `{"options":"not-an-array"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			optionID, grant, ok := selectKimi029PermissionOption(json.RawMessage(test.params))
			if optionID != test.wantID || grant != test.wantGrant || ok != test.wantOK {
				t.Fatalf("selectKimi029PermissionOption() = (%q, %v, %v), want (%q, %v, %v)", optionID, grant, ok, test.wantID, test.wantGrant, test.wantOK)
			}
		})
	}
}

func TestKimiSRTRejectsCustomArgsBeforePreparingProcess(t *testing.T) {
	home := canonicalKimiTestDir(t)
	policy, err := NewKimiSRTRuntimePolicy("0.29.2", home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &captureRuntimeProcessLauncher{prepareErr: errors.New("must not prepare")}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath:         filepath.Join(t.TempDir(), "missing-kimi"),
		CLIVersion:             "0.29.2",
		Env:                    map[string]string{kimiSRTStateEnv: home},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(context.Background(), "prompt", ExecOptions{CustomArgs: []string{"--yolo"}, Timeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "does not accept custom_args") {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := len(launcher.specsSnapshot()); got != 0 {
		t.Fatalf("launcher Prepare calls = %d, want 0", got)
	}
}

func TestKimiSRTInitializeMismatchFailsBeforeSession(t *testing.T) {
	home := canonicalKimiTestDir(t)
	fakePath := filepath.Join(t.TempDir(), "kimi")
	writeTestExecutable(t, fakePath, []byte(`#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"Other Agent","version":"0.29.2"}}}\n' "$id"
      ;;
    *)
      printf '%s\n' "$line" >> "$KIMI_UNEXPECTED_FRAMES"
      ;;
  esac
done
`))
	unexpected := filepath.Join(t.TempDir(), "unexpected.jsonl")
	policy, err := NewKimiSRTRuntimePolicy("0.29.2", home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestDelegatingLauncher{delegate: NewDirectRuntimeProcessLauncher()}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath: fakePath,
		CLIVersion:     "0.29.2",
		Env: map[string]string{
			kimiSRTStateEnv:          home,
			"KIMI_UNEXPECTED_FRAMES": unexpected,
		},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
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
	if result.Status != "failed" || !strings.Contains(result.Error, "agentInfo.name") {
		t.Fatalf("Result = %+v", result)
	}
	if raw, readErr := os.ReadFile(unexpected); readErr == nil && len(strings.TrimSpace(string(raw))) != 0 {
		t.Fatalf("frames after initialize = %q", raw)
	} else if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
}

type kimiTestDelegatingLauncher struct {
	delegate RuntimeProcessLauncher

	mu    sync.Mutex
	specs []RuntimeProcessSpec
}

func canonicalKimiTestDir(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func (l *kimiTestDelegatingLauncher) Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error) {
	l.mu.Lock()
	l.specs = append(l.specs, RuntimeProcessSpec{
		Executable: spec.Executable, Args: append([]string(nil), spec.Args...),
		Dir: spec.Dir, Env: append([]string(nil), spec.Env...), Termination: spec.Termination,
	})
	l.mu.Unlock()
	return l.delegate.Prepare(ctx, spec)
}

func (l *kimiTestDelegatingLauncher) specsSnapshot() []RuntimeProcessSpec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]RuntimeProcessSpec(nil), l.specs...)
}
