package agent

import (
	"context"
	"crypto/sha256"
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
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	if _, err := ProbeKimiSRTCapability(executablePath); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("production probe accepted caller-authored fixture: %v", err)
	}
	policy, err := NewKimiSRTRuntimePolicy(capability, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestExternalCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath: executablePath,
		CLIVersion:     fixture.Version,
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
	if err := policy.verifyInitialize(fixture.Initialize, true); err != nil {
		t.Fatalf("verify fixture initialize: %v", err)
	}
}

func TestKimiSRTRuntimePolicyFailsClosedBeforeLaunch(t *testing.T) {
	home := canonicalKimiTestDir(t)
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	otherExecutablePath, _ := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, home)
	if err != nil {
		t.Fatal(err)
	}
	externalLauncher := &kimiTestExternalCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}}
	selectedLauncher, err := SelectRuntimeProcessLauncher(externalLauncher)
	if err != nil {
		t.Fatal(err)
	}
	nonDirectLauncher, err := SelectRuntimeProcessLauncher(&captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}})
	if err != nil {
		t.Fatal(err)
	}
	falseMarkerLauncher, err := SelectRuntimeProcessLauncher(&kimiFalseExternalLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}})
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
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: "0.30.0", Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "want exact",
		},
		{
			name: "implicit direct launcher",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: "0.29.2", Env: map[string]string{kimiSRTStateEnv: home}, KimiSRTRuntimePolicy: policy},
			want: "explicitly selected",
		},
		{
			name: "selected direct launcher",
			cfg: func() Config {
				selection, selectErr := SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
				if selectErr != nil {
					t.Fatal(selectErr)
				}
				return Config{ExecutablePath: executablePath, CLIVersion: "0.29.2", Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: selection, KimiSRTRuntimePolicy: policy}
			}(),
			want: "external sandbox",
		},
		{
			name: "selected non-direct launcher without external marker",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: "0.29.2", Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: nonDirectLauncher, KimiSRTRuntimePolicy: policy},
			want: "external sandbox",
		},
		{
			name: "selected launcher returns false marker",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: "0.29.2", Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: falseMarkerLauncher, KimiSRTRuntimePolicy: policy},
			want: "external sandbox",
		},
		{
			name: "configured executable differs from probed identity",
			cfg:  Config{ExecutablePath: otherExecutablePath, CLIVersion: "0.29.2", Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "does not match the probed capability",
		},
		{
			name: "missing state owner",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: "0.29.2", RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "exactly one",
		},
		{
			name: "duplicate state owner",
			cfg: Config{CLIVersion: "0.29.2", Env: map[string]string{
				kimiSRTStateEnv:  home,
				"kimi_code_home": home,
			}, ExecutablePath: executablePath, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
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

	if _, err := NewKimiSRTRuntimePolicy(KimiSRTCapability{}, home); err == nil {
		t.Fatal("NewKimiSRTRuntimePolicy accepted an unprobed capability")
	}
	if _, err := New("kimi", Config{RuntimeProcessLauncher: selectedLauncher}); err == nil || !strings.Contains(err.Error(), "legacy Kimi Code") {
		t.Fatalf("legacy Kimi with external launcher error = %v", err)
	}
}

func TestKimiSRTCapabilityRejectsIdentityAndDigestDrift(t *testing.T) {
	for _, test := range []struct {
		name     string
		manifest string
		want     string
	}{
		{name: "package name", manifest: `{"name":"@moonshot-ai/not-kimi","version":"0.29.2","bin":{"kimi":"dist/main.mjs"}}`, want: "exact package"},
		{name: "package prerelease version", manifest: `{"name":"@moonshot-ai/kimi-code","version":"0.29.2-rc.1","bin":{"kimi":"dist/main.mjs"}}`, want: "exact package"},
		{name: "package bin", manifest: `{"name":"@moonshot-ai/kimi-code","version":"0.29.2","bin":{"kimi":"dist/other.mjs"}}`, want: "bin contract"},
		{name: "manifest snapshot", manifest: `{"name":"@moonshot-ai/kimi-code","version":"0.29.2","bin":{"kimi":"dist/main.mjs"},"description":"changed"}`, want: "manifest changed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
			packageRoot := filepath.Dir(filepath.Dir(capability.executablePath))
			if err := os.WriteFile(filepath.Join(packageRoot, "package.json"), []byte(test.manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := capability.revalidate(executablePath); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("revalidate identity drift error = %v, want %q", err, test.want)
			}
		})
	}

	t.Run("oversized manifest", func(t *testing.T) {
		executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
		packageRoot := filepath.Dir(filepath.Dir(capability.executablePath))
		if err := os.WriteFile(filepath.Join(packageRoot, "package.json"), []byte(strings.Repeat(" ", int(kimiSRTManifestMaxBytes+1))), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := capability.revalidate(executablePath); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("revalidate oversized manifest error = %v", err)
		}
	})

	t.Run("executable content", func(t *testing.T) {
		executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
		if err := os.WriteFile(capability.executablePath, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := capability.revalidate(executablePath); err == nil || !strings.Contains(err.Error(), "content") {
			t.Fatalf("revalidate executable drift error = %v", err)
		}
	})
}

func TestKimiSRTRevalidatesExecutableBeforeLauncher(t *testing.T) {
	home := canonicalKimiTestDir(t)
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestExternalCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath:         executablePath,
		CLIVersion:             "0.29.2",
		Env:                    map[string]string{kimiSRTStateEnv: home},
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(capability.executablePath, []byte("#!/bin/sh\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Execute(context.Background(), "must not launch", ExecOptions{}); err == nil || !strings.Contains(err.Error(), "content") {
		t.Fatalf("Execute() error = %v, want executable drift rejection", err)
	}
	if got := len(launcher.specsSnapshot()); got != 0 {
		t.Fatalf("launcher Prepare calls = %d, want 0", got)
	}
}

func TestKimiSRTInitializeCapabilities(t *testing.T) {
	_, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, canonicalKimiTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name          string
		initialize    string
		requireResume bool
		want          string
	}{
		{name: "empty capabilities", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.29.2"},"agentCapabilities":{}}`, want: "loadSession"},
		{name: "load false", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.29.2"},"agentCapabilities":{"loadSession":false}}`, want: "loadSession"},
		{name: "prerelease", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.29.2-rc.1"},"agentCapabilities":{"loadSession":true}}`, want: "want exact"},
		{name: "resume missing", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.29.2"},"agentCapabilities":{"loadSession":true}}`, requireResume: true, want: "sessionCapabilities.resume"},
		{name: "resume wrong type", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.29.2"},"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":true}}}`, requireResume: true, want: "sessionCapabilities.resume"},
		{name: "fresh does not require unused optional methods", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.29.2"},"agentCapabilities":{"loadSession":true}}`},
		{name: "resume supported", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.29.2"},"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":{}}}}`, requireResume: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := policy.verifyInitialize(json.RawMessage(test.initialize), test.requireResume)
			if test.want == "" && err != nil {
				t.Fatal(err)
			}
			if test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("verifyInitialize() error = %v, want %q", err, test.want)
			}
		})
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
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, home)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestExternalCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{prepareErr: errors.New("must not prepare")}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := New("kimi", Config{
		ExecutablePath:         executablePath,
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
	fakePath, capability := newKimiTestCapability(t, []byte(`#!/bin/sh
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
	policy, err := NewKimiSRTRuntimePolicy(capability, home)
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

func (l *kimiTestDelegatingLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }
func (l *kimiTestDelegatingLauncher) EnforcesRuntimeExecutableIdentity() bool       { return true }

type kimiFalseExternalLauncher struct {
	*captureRuntimeProcessLauncher
}

func (l *kimiFalseExternalLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return false }

type kimiTestExternalCaptureLauncher struct {
	*captureRuntimeProcessLauncher
}

func (l *kimiTestExternalCaptureLauncher) IsExternalSandboxRuntimeProcessLauncher() bool {
	return true
}

func (l *kimiTestExternalCaptureLauncher) EnforcesRuntimeExecutableIdentity() bool { return true }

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

func newKimiTestCapability(t *testing.T, executable []byte) (string, KimiSRTCapability) {
	t.Helper()
	root := t.TempDir()
	packageRoot := filepath.Join(root, "node_modules", "@moonshot-ai", "kimi-code")
	distDir := filepath.Join(packageRoot, "dist")
	if err := os.MkdirAll(distDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`{"name":"@moonshot-ai/kimi-code","version":"0.29.2","bin":{"kimi":"dist/main.mjs"}}`)
	if err := os.WriteFile(filepath.Join(packageRoot, "package.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	entrypoint := filepath.Join(distDir, "main.mjs")
	writeTestExecutable(t, entrypoint, executable)
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	executablePath := filepath.Join(binDir, "kimi")
	if err := os.Symlink(entrypoint, executablePath); err != nil {
		t.Fatal(err)
	}
	capability, err := probeKimiSRTCapability(executablePath, sha256.Sum256(executable), int64(len(executable)))
	if err != nil {
		t.Fatal(err)
	}
	return executablePath, capability
}

func (l *kimiTestDelegatingLauncher) Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error) {
	var identity *RuntimeExecutableIdentity
	if spec.ExecutableIdentity != nil {
		copyIdentity := *spec.ExecutableIdentity
		identity = &copyIdentity
	}
	l.mu.Lock()
	l.specs = append(l.specs, RuntimeProcessSpec{
		Executable: spec.Executable, ExecutableIdentity: identity,
		Args: append([]string(nil), spec.Args...), Dir: spec.Dir,
		Env: append([]string(nil), spec.Env...), Termination: spec.Termination,
	})
	l.mu.Unlock()
	return l.delegate.Prepare(ctx, spec)
}

func (l *kimiTestDelegatingLauncher) specsSnapshot() []RuntimeProcessSpec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]RuntimeProcessSpec(nil), l.specs...)
}
