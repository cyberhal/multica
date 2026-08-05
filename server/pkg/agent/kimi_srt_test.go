package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent/internal/kimicontract"
)

func loadKimiSRTContractFixture(t *testing.T) kimicontract.Fixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "kimi-code-0.32.0-contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := kimicontract.ParseStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func kimiFixtureInitialize(t *testing.T, fixture kimicontract.Fixture) json.RawMessage {
	t.Helper()
	result := map[string]any{
		"protocolVersion": fixture.Initialize.ProtocolVersion,
		"agentInfo": map[string]any{
			"name": fixture.Initialize.AgentName, "version": fixture.Initialize.AgentVersion,
		},
		"agentCapabilities": map[string]any{
			"loadSession":         fixture.Initialize.LoadSession,
			"sessionCapabilities": map[string]any{"resume": map[string]any{}},
		},
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestKimiSRTRuntimePolicyPinsGeneratedContract(t *testing.T) {
	fixture := loadKimiSRTContractFixture(t)
	if fixture.NPM.Package != kimiSRTPackageName || fixture.State.Environment != kimiSRTStateEnv || fixture.Version != kimiSRTSupportedVersion {
		t.Fatalf("fixture identity = package %q state env %q version %q", fixture.NPM.Package, fixture.State.Environment, fixture.Version)
	}
	if len(fixture.Command) != 1 || fixture.Command[0] != "acp" {
		t.Fatalf("fixture command = %#v, want [acp]", fixture.Command)
	}
	generated, err := kimicontract.RenderGo(fixture, "agent")
	if err != nil {
		t.Fatal(err)
	}
	checkedIn, err := os.ReadFile("kimi_srt_contract_generated.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(generated, checkedIn) {
		t.Fatal("generated Kimi production contract is stale")
	}
	legacyEntrypointDigest := "2ee6e2f15d68bffdce532d1c8e50f8d4" + "0e0230090b3a0dd1dbcdb7c29bf532db"
	if kimiSRTNPMExecutableSHA256 == legacyEntrypointDigest {
		t.Fatal("generated production contract retained the legacy npm entrypoint digest")
	}

	home := canonicalKimiTestDir(t)
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	if _, err := ProbeKimiSRTCapability(executablePath); err == nil || !strings.Contains(err.Error(), "admitted") {
		t.Fatalf("production probe accepted caller-authored fixture: %v", err)
	}
	policy, err := NewKimiSRTRuntimePolicy(capability, executablePath, home)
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
	if err := policy.verifyInitialize(kimiFixtureInitialize(t, fixture), true); err != nil {
		t.Fatalf("verify fixture initialize: %v", err)
	}
}

func TestKimiSRTRuntimePolicyFailsClosedBeforeLaunch(t *testing.T) {
	home := canonicalKimiTestDir(t)
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	otherExecutablePath, _ := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, executablePath, home)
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
	noIdentityLauncher, err := SelectRuntimeProcessLauncher(&kimiNoIdentityExternalLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}})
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
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: kimiSRTSupportedVersion, Env: map[string]string{kimiSRTStateEnv: home}, KimiSRTRuntimePolicy: policy},
			want: "explicitly selected",
		},
		{
			name: "selected direct launcher",
			cfg: func() Config {
				selection, selectErr := SelectRuntimeProcessLauncher(NewDirectRuntimeProcessLauncher())
				if selectErr != nil {
					t.Fatal(selectErr)
				}
				return Config{ExecutablePath: executablePath, CLIVersion: kimiSRTSupportedVersion, Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: selection, KimiSRTRuntimePolicy: policy}
			}(),
			want: "external sandbox",
		},
		{
			name: "selected non-direct launcher without external marker",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: kimiSRTSupportedVersion, Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: nonDirectLauncher, KimiSRTRuntimePolicy: policy},
			want: "external sandbox",
		},
		{
			name: "selected launcher returns false marker",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: kimiSRTSupportedVersion, Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: falseMarkerLauncher, KimiSRTRuntimePolicy: policy},
			want: "external sandbox",
		},
		{
			name: "external launcher lacks final identity enforcement",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: kimiSRTSupportedVersion, Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: noIdentityLauncher, KimiSRTRuntimePolicy: policy},
			want: "final-spawn executable identity",
		},
		{
			name: "configured executable differs from probed identity",
			cfg:  Config{ExecutablePath: otherExecutablePath, CLIVersion: kimiSRTSupportedVersion, Env: map[string]string{kimiSRTStateEnv: home}, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "configured executable alias changed",
		},
		{
			name: "missing state owner",
			cfg:  Config{ExecutablePath: executablePath, CLIVersion: kimiSRTSupportedVersion, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "exactly one",
		},
		{
			name: "duplicate state owner",
			cfg: Config{CLIVersion: kimiSRTSupportedVersion, Env: map[string]string{
				kimiSRTStateEnv:  home,
				"kimi_code_home": home,
			}, ExecutablePath: executablePath, RuntimeProcessLauncher: selectedLauncher, KimiSRTRuntimePolicy: policy},
			want: "exactly one",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if rawErr := validateKimiSRTConfig(test.cfg); rawErr == nil || !strings.Contains(rawErr.Error(), test.want) {
				t.Fatalf("internal policy error = %v, want %q", rawErr, test.want)
			}
			if _, boundaryErr := New("kimi", test.cfg); boundaryErr == nil || !strings.Contains(boundaryErr.Error(), "stage=policy class=configuration_rejected") {
				t.Fatalf("New(kimi) error = %v, want stable policy classification", boundaryErr)
			}
		})
	}

	if _, err := NewKimiSRTRuntimePolicy(KimiSRTCapability{}, "kimi", home); err == nil {
		t.Fatal("NewKimiSRTRuntimePolicy accepted an unprobed capability")
	}
	if _, err := New("kimi", Config{RuntimeProcessLauncher: selectedLauncher}); err == nil || !strings.Contains(err.Error(), "legacy Kimi Code") {
		t.Fatalf("legacy Kimi with external launcher error = %v", err)
	}
}

func TestKimiSRTCapabilityRejectsIdentityAndDigestDrift(t *testing.T) {
	oldVersion := "0.29" + ".2"
	for _, test := range []struct {
		name     string
		manifest string
		want     string
	}{
		{name: "package name", manifest: `{"name":"@moonshot-ai/not-kimi","version":"0.32.0","bin":{"kimi":"dist/main.mjs"}}`, want: "exact package"},
		{name: "old package version", manifest: `{"name":"@moonshot-ai/kimi-code","version":"` + oldVersion + `","bin":{"kimi":"dist/main.mjs"}}`, want: "exact package"},
		{name: "package prerelease version", manifest: `{"name":"@moonshot-ai/kimi-code","version":"0.32.0-rc.1","bin":{"kimi":"dist/main.mjs"}}`, want: "exact package"},
		{name: "package build version", manifest: `{"name":"@moonshot-ai/kimi-code","version":"0.32.0+local","bin":{"kimi":"dist/main.mjs"}}`, want: "exact package"},
		{name: "package bin", manifest: `{"name":"@moonshot-ai/kimi-code","version":"0.32.0","bin":{"kimi":"dist/other.mjs"}}`, want: "bin contract"},
	} {
		t.Run(test.name, func(t *testing.T) {
			executablePath, contract := writeKimiNPMTestArtifact(t, []byte("#!/bin/sh\nexit 0\n"), []byte(test.manifest))
			if _, err := probeKimiSRTCapability(executablePath, kimiSRTTestPlatform, []kimiSRTArtifactContract{contract}); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("probe manifest shape error = %v, want %q", err, test.want)
			}
		})
	}

	t.Run("manifest snapshot", func(t *testing.T) {
		executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
		if err := os.WriteFile(capability.packageManifestPath, []byte(`{"name":"@moonshot-ai/kimi-code","version":"0.32.0","bin":{"kimi":"dist/main.mjs"},"description":"changed"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := capability.revalidate(executablePath); err == nil || !strings.Contains(err.Error(), "manifest") {
			t.Fatalf("revalidate manifest snapshot error = %v", err)
		}
	})

	t.Run("manifest symlink", func(t *testing.T) {
		executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
		realManifest := capability.packageManifestPath + ".real"
		if err := os.Rename(capability.packageManifestPath, realManifest); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realManifest, capability.packageManifestPath); err != nil {
			t.Fatal(err)
		}
		if _, err := capability.revalidate(executablePath); err == nil || !strings.Contains(err.Error(), "non-symlink") {
			t.Fatalf("revalidate manifest symlink error = %v", err)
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

func TestKimiSRTCapabilityAdmitsClosedNativeAndNPMVariants(t *testing.T) {
	nativeAlias, nativeCapability := newKimiNativeTestCapability(t, []byte("native-kimi"))
	_, npmCapability := newKimiTestCapability(t, []byte("npm-kimi"))
	for name, capability := range map[string]KimiSRTCapability{"native": nativeCapability, "npm": npmCapability} {
		t.Run(name+" final identity", func(t *testing.T) {
			identity := capability.runtimeExecutableIdentity()
			if identity == nil || identity.CanonicalPath != capability.executablePath || identity.SHA256 != hex.EncodeToString(capability.executableDigest[:]) {
				t.Fatalf("runtime identity = %#v", identity)
			}
		})
	}
	if nativeCapability.distribution != kimiSRTDistributionNative || npmCapability.distribution != kimiSRTDistributionNPM {
		t.Fatalf("distribution variants = native:%d npm:%d", nativeCapability.distribution, npmCapability.distribution)
	}

	t.Run("unsupported platform", func(t *testing.T) {
		if _, err := productionKimiSRTArtifactContracts("windows/amd64"); err == nil || !strings.Contains(err.Error(), "does not support") {
			t.Fatalf("unsupported platform error = %v", err)
		}
	})
	t.Run("wrong tuple", func(t *testing.T) {
		if _, err := probeKimiSRTCapability(nativeAlias, "other/tuple", []kimiSRTArtifactContract{nativeCapability.artifactContract()}); err == nil || !strings.Contains(err.Error(), "platform") {
			t.Fatalf("wrong tuple error = %v", err)
		}
	})
	t.Run("native size drift", func(t *testing.T) {
		if err := os.WriteFile(nativeCapability.executablePath, []byte("native-kimi!"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := nativeCapability.revalidate(nativeAlias); err == nil || !strings.Contains(err.Error(), "size") {
			t.Fatalf("native size drift error = %v", err)
		}
	})
	t.Run("native content drift", func(t *testing.T) {
		alias, capability := newKimiNativeTestCapability(t, []byte("native-byte"))
		if err := os.WriteFile(capability.executablePath, []byte("native-bite"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := capability.revalidate(alias); err == nil || !strings.Contains(err.Error(), "content") {
			t.Fatalf("native content drift error = %v", err)
		}
	})
	t.Run("native alias swap", func(t *testing.T) {
		alias, capability := newKimiNativeTestCapability(t, []byte("native-alias"))
		_, other := newKimiNativeTestCapability(t, []byte("native-alias"))
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other.executablePath, alias); err != nil {
			t.Fatal(err)
		}
		if _, err := capability.revalidate(alias); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("native alias swap error = %v", err)
		}
	})
	t.Run("npm package-root swap", func(t *testing.T) {
		alias, capability := newKimiTestCapability(t, []byte("npm-alias"))
		otherAlias, _ := newKimiTestCapability(t, []byte("npm-alias"))
		if _, err := capability.revalidate(otherAlias); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("npm package-root swap error = %v", err)
		}
		if _, err := capability.revalidate(alias); err != nil {
			t.Fatalf("original npm alias no longer validates: %v", err)
		}
	})
	t.Run("npm same-path atomic package-root replacement", func(t *testing.T) {
		alias, capability := newKimiTestCapability(t, []byte("npm-same-path"))
		_, replacement := newKimiTestCapability(t, []byte("npm-same-path"))
		oldRoot := capability.packageRoot + ".old"
		if err := os.Rename(capability.packageRoot, oldRoot); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement.packageRoot, capability.packageRoot); err != nil {
			t.Fatal(err)
		}
		if _, err := capability.revalidate(alias); err == nil || !strings.Contains(err.Error(), "artifact changed") {
			t.Fatalf("same-path package-root replacement error = %v", err)
		}
	})
}

func TestKimiSRTRevalidatesExecutableBeforeLauncher(t *testing.T) {
	home := canonicalKimiTestDir(t)
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, executablePath, home)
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
		CLIVersion:             kimiSRTSupportedVersion,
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
	if _, err := backend.Execute(context.Background(), "must not launch", ExecOptions{}); err == nil || !strings.Contains(err.Error(), "stage=setup class=executable_revalidation") {
		t.Fatalf("Execute() error = %v, want executable drift rejection", err)
	}
	if got := len(launcher.specsSnapshot()); got != 0 {
		t.Fatalf("launcher Prepare calls = %d, want 0", got)
	}
}

func TestKimiSRTConfiguredAliasDriftFailsInProductionPolicyPath(t *testing.T) {
	home := canonicalKimiTestDir(t)
	alias, capability := newKimiTestCapability(t, []byte("same-admitted-bytes"))
	_, replacement := newKimiTestCapability(t, []byte("same-admitted-bytes"))
	policy, err := NewKimiSRTRuntimePolicy(capability, alias, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement.executablePath, alias); err != nil {
		t.Fatal(err)
	}
	launcher := &kimiTestExternalCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{process: &captureRuntimeProcess{}}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	_, err = New("kimi", Config{
		ExecutablePath:         alias,
		CLIVersion:             kimiSRTSupportedVersion,
		Env:                    map[string]string{kimiSRTStateEnv: home},
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err == nil || !strings.Contains(err.Error(), "stage=policy class=configuration_rejected") {
		t.Fatalf("New(kimi) alias drift error = %v, want content-free policy classification", err)
	}
	for _, forbidden := range []string{alias, replacement.executablePath, "does not match the probed capability"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Fatalf("alias drift diagnostic disclosed %q: %v", forbidden, err)
		}
	}
}

func TestKimiSRTSetupBoundaryIsContentFree(t *testing.T) {
	home := canonicalKimiTestDir(t)
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, executablePath, home)
	if err != nil {
		t.Fatal(err)
	}
	const canary = "provider-output-canary manifest-canary /private/kimi/setup-path"
	launcher := &kimiTestExternalCaptureLauncher{captureRuntimeProcessLauncher: &captureRuntimeProcessLauncher{prepareErr: errors.New(canary)}}
	selection, err := SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	backend, err := New("kimi", Config{
		ExecutablePath:         executablePath,
		CLIVersion:             kimiSRTSupportedVersion,
		Env:                    map[string]string{kimiSRTStateEnv: home},
		Logger:                 slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(context.Background(), "prompt-canary", ExecOptions{Timeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "stage=setup class=process_preparation") {
		t.Fatalf("Execute() error = %v, want stable setup classification", err)
	}
	diagnostics := err.Error() + "\n" + logs.String()
	for _, forbidden := range []string{"provider-output-canary", "manifest-canary", "/private/kimi/setup-path", executablePath} {
		if strings.Contains(diagnostics, forbidden) {
			t.Fatalf("Kimi external-SRT setup diagnostic disclosed %q: %s", forbidden, diagnostics)
		}
	}
}

func TestKimiExternalSRTFinalBoundaryUsesOnlyStableStageAndClass(t *testing.T) {
	cause := errors.New("provider-output-canary manifest-canary /private/kimi/boundary-path")
	for _, test := range []struct {
		stage string
		class string
	}{
		{stage: KimiExternalSRTStageCapability, class: KimiExternalSRTClassIdentityRejected},
		{stage: KimiExternalSRTStageState, class: KimiExternalSRTClassTaskStateUnavailable},
		{stage: KimiExternalSRTStagePolicy, class: KimiExternalSRTClassPolicyRejected},
		{stage: KimiExternalSRTStageSetup, class: "launch_snapshot"},
	} {
		err := SanitizeKimiExternalSRTError(test.stage, test.class, cause)
		want := "stage=" + test.stage + " class=" + test.class
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("SanitizeKimiExternalSRTError() = %v, want %q", err, want)
		}
		if errors.Is(err, cause) {
			t.Fatal("Kimi final boundary retained a raw cause chain")
		}
		for _, forbidden := range []string{"provider-output-canary", "manifest-canary", "/private/kimi/boundary-path"} {
			if strings.Contains(err.Error(), forbidden) {
				t.Fatalf("Kimi final boundary disclosed %q: %v", forbidden, err)
			}
		}
	}
}

func TestKimiSRTInitializeCapabilities(t *testing.T) {
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, executablePath, canonicalKimiTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name          string
		initialize    string
		requireResume bool
		want          string
	}{
		{name: "empty capabilities", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0"},"agentCapabilities":{}}`, want: "loadSession"},
		{name: "load false", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0"},"agentCapabilities":{"loadSession":false}}`, want: "loadSession"},
		{name: "old version", initialize: fmt.Sprintf(`{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":%q},"agentCapabilities":{"loadSession":true}}`, "0.29"+".2"), want: "want exact"},
		{name: "prerelease", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0-rc.1"},"agentCapabilities":{"loadSession":true}}`, want: "want exact"},
		{name: "build metadata", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0+local"},"agentCapabilities":{"loadSession":true}}`, want: "want exact"},
		{name: "resume missing", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0"},"agentCapabilities":{"loadSession":true}}`, requireResume: true, want: "sessionCapabilities.resume"},
		{name: "resume wrong type", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0"},"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":true}}}`, requireResume: true, want: "sessionCapabilities.resume"},
		{name: "fresh does not require unused optional methods", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0"},"agentCapabilities":{"loadSession":true}}`},
		{name: "resume supported", initialize: `{"protocolVersion":1,"agentInfo":{"name":"Kimi Code CLI","version":"0.32.0"},"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":{}}}}`, requireResume: true},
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

func TestKimiSRTPermissionSelectorRecognizesOnlyCanonicalShape(t *testing.T) {
	fixture := loadKimiSRTContractFixture(t)
	options := make([]acpPermissionOption, 0, len(fixture.Permissions.Canonical))
	for _, option := range fixture.Permissions.Canonical {
		options = append(options, acpPermissionOption{OptionID: option.OptionID, Kind: option.Kind})
	}
	params, err := json.Marshal(map[string]any{"options": options})
	if err != nil {
		t.Fatal(err)
	}
	optionID, grant, ok := selectKimiSRTPermissionOption(params)
	if optionID != "approve_once" || !grant || !ok {
		t.Fatalf("selectKimiSRTPermissionOption() = (%q, %v, %v)", optionID, grant, ok)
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
			optionID, grant, ok := selectKimiSRTPermissionOption(json.RawMessage(test.params))
			if optionID != test.wantID || grant != test.wantGrant || ok != test.wantOK {
				t.Fatalf("selectKimiSRTPermissionOption() = (%q, %v, %v), want (%q, %v, %v)", optionID, grant, ok, test.wantID, test.wantGrant, test.wantOK)
			}
		})
	}
}

func TestKimiSRTRejectsCustomArgsBeforePreparingProcess(t *testing.T) {
	home := canonicalKimiTestDir(t)
	executablePath, capability := newKimiTestCapability(t, []byte("#!/bin/sh\nexit 0\n"))
	policy, err := NewKimiSRTRuntimePolicy(capability, executablePath, home)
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
		CLIVersion:             kimiSRTSupportedVersion,
		Env:                    map[string]string{kimiSRTStateEnv: home},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimeProcessLauncher: selection,
		KimiSRTRuntimePolicy:   policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(context.Background(), "prompt", ExecOptions{CustomArgs: []string{"--yolo"}, Timeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "stage=setup class=configuration_rejected") {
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
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"Other Agent","version":"0.32.0"}}}\n' "$id"
      ;;
    *)
      printf '%s\n' "$line" >> "$KIMI_UNEXPECTED_FRAMES"
      ;;
  esac
done
`))
	unexpected := filepath.Join(t.TempDir(), "unexpected.jsonl")
	policy, err := NewKimiSRTRuntimePolicy(capability, fakePath, home)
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
		CLIVersion:     kimiSRTSupportedVersion,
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
	if result.Status != "failed" || !strings.Contains(result.Error, "stage=setup class=initialize_contract") {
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

type kimiNoIdentityExternalLauncher struct {
	*captureRuntimeProcessLauncher
}

func (l *kimiNoIdentityExternalLauncher) IsExternalSandboxRuntimeProcessLauncher() bool {
	return true
}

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

const kimiSRTTestPlatform = "test/arch"

func newKimiTestCapability(t *testing.T, executable []byte) (string, KimiSRTCapability) {
	t.Helper()
	manifest := []byte(`{"name":"@moonshot-ai/kimi-code","version":"0.32.0","bin":{"kimi":"dist/main.mjs"}}`)
	executablePath, contract := writeKimiNPMTestArtifact(t, executable, manifest)
	capability, err := probeKimiSRTCapability(executablePath, kimiSRTTestPlatform, []kimiSRTArtifactContract{contract})
	if err != nil {
		t.Fatal(err)
	}
	return executablePath, capability
}

func writeKimiNPMTestArtifact(t *testing.T, executable, manifest []byte) (string, kimiSRTArtifactContract) {
	t.Helper()
	root := t.TempDir()
	packageRoot := filepath.Join(root, "node_modules", "@moonshot-ai", "kimi-code")
	distDir := filepath.Join(packageRoot, "dist")
	if err := os.MkdirAll(distDir, 0o700); err != nil {
		t.Fatal(err)
	}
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
	return executablePath, kimiSRTArtifactContract{
		distribution: kimiSRTDistributionNPM,
		platform:     kimiSRTTestPlatform, executableSize: int64(len(executable)), executableHash: sha256.Sum256(executable),
		manifestSize: int64(len(manifest)), manifestHash: sha256.Sum256(manifest),
	}
}

func newKimiNativeTestCapability(t *testing.T, executable []byte) (string, KimiSRTCapability) {
	t.Helper()
	root := t.TempDir()
	nativeDir := filepath.Join(root, "native")
	if err := os.Mkdir(nativeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(nativeDir, "kimi")
	writeTestExecutable(t, target, executable)
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	executablePath := filepath.Join(binDir, "kimi")
	if err := os.Symlink(target, executablePath); err != nil {
		t.Fatal(err)
	}
	contract := kimiSRTArtifactContract{
		distribution: kimiSRTDistributionNative,
		platform:     kimiSRTTestPlatform, executableSize: int64(len(executable)), executableHash: sha256.Sum256(executable),
	}
	capability, err := probeKimiSRTCapability(executablePath, kimiSRTTestPlatform, []kimiSRTArtifactContract{contract})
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
