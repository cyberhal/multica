package srt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
)

var errPolicyCapture = errors.New("capture prepared spec")

type policyCaptureLauncher struct {
	spec agent.RuntimeProcessSpec
}

func (launcher *policyCaptureLauncher) Prepare(_ context.Context, spec agent.RuntimeProcessSpec) (agent.RuntimeProcess, error) {
	launcher.spec = spec
	return nil, errPolicyCapture
}

func TestNewPolicyCompilesLockedBoundary(t *testing.T) {
	paths := mustTaskPaths(t, true)
	policy, err := NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}
	var config runtimePolicyConfig
	if err := json.Unmarshal(policy.config, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Network.AllowedDomains) != 0 || len(config.Network.DeniedDomains) != 0 ||
		config.Network.StrictAllowlist || !config.Network.AllowLocalBinding {
		t.Fatalf("network policy drifted: %#v", config.Network)
	}
	if len(config.Filesystem.DenyRead) != 0 || len(config.Filesystem.AllowRead) != 0 || config.Filesystem.AllowGitConfig {
		t.Fatalf("filesystem read/git policy drifted: %#v", config.Filesystem)
	}
	if got, want := strings.Join(config.Filesystem.AllowWrite, "\x00"), strings.Join(paths.WritableRoots(), "\x00"); got != want {
		t.Fatalf("allowWrite = %#v, want %#v", config.Filesystem.AllowWrite, paths.WritableRoots())
	}
	if got, want := strings.Join(config.Filesystem.DenyWrite, "\x00"), strings.Join(policyDenyWrite(paths), "\x00"); got != want {
		t.Fatalf("denyWrite = %#v, want %#v", config.Filesystem.DenyWrite, policyDenyWrite(paths))
	}
	if slicesContain(config.Filesystem.AllowWrite, paths.ControlDir()) {
		t.Fatalf("ControlDir leaked into allowWrite: %#v", config.Filesystem.AllowWrite)
	}
	for _, forbidden := range []string{
		"filesystem.disabled", "allowAllUnixSockets", "allowAppleEvents", "allowMachLookup",
		"enableWeakerNetworkIsolation", "enableWeakerNestedSandbox",
	} {
		if bytes.Contains(policy.config, []byte(forbidden)) {
			t.Fatalf("compiled policy contains forbidden field %q: %s", forbidden, policy.config)
		}
	}
}

func TestPolicyLauncherOwnsWorkDirHomeAndTemp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
	paths := mustTaskPaths(t, false)
	policy, err := NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := newBridgeLauncher(mustResolveFakeBridgePackage(t), paths.ControlDir(), policy.config)
	if err != nil {
		t.Fatal(err)
	}
	launcher := &policyLauncher{bridge: bridge, paths: paths}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: executable,
		Args:       []string{"-test.run=TestSRTBridgeHelperProcess", "--"},
		Dir:        paths.WorkDir(),
		Env: append(os.Environ(),
			"GO_WANT_SRT_BRIDGE_HELPER=1",
			"HOME=/hostile/home",
			"TMPDIR=/hostile/tmp",
			"CLAUDE_CODE_TMPDIR=/hostile/claude",
			"CLAUDE_TMPDIR=/hostile/legacy",
		),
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
		t.Fatal(err)
	}
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	var metadata bridgeHelperMetadata
	if err := json.Unmarshal(bytes.TrimSpace(stderr.Bytes()), &metadata); err != nil {
		t.Fatalf("decode helper metadata: %v; stderr=%s", err, stderr.String())
	}
	if metadata.Cwd != paths.WorkDir() || metadata.Home != paths.TaskHome() ||
		metadata.TempDir != paths.TaskTemp() || metadata.ClaudeTemp != paths.TaskTemp() || metadata.LegacyTemp != "" {
		t.Fatalf("policy-owned runtime paths drifted: %#v", metadata)
	}

	wrongDir := filepath.Dir(paths.WorkDir())
	_, err = launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: executable,
		Dir:        wrongDir,
		Env:        os.Environ(),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 3 * time.Second,
		},
	})
	if err == nil || !strings.Contains(err.Error(), "is not policy WorkDir") {
		t.Fatalf("Prepare() wrong cwd error = %v", err)
	}
}

func TestPolicyLauncherPinsTargetIdentityWhenProviderDoesNot(t *testing.T) {
	paths := mustTaskPaths(t, false)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bridge := &policyCaptureLauncher{}
	launcher := &policyLauncher{bridge: bridge, paths: paths}
	_, err = launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: executable,
		Dir:        paths.WorkDir(),
	})
	if !errors.Is(err, errPolicyCapture) {
		t.Fatalf("Prepare() error = %v, want capture sentinel", err)
	}
	if bridge.spec.ExecutableIdentity == nil {
		t.Fatal("policy launcher did not pin target executable identity")
	}
	wantPath, err := canonicalFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	wantDigest, err := hashFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if bridge.spec.Executable != wantPath || bridge.spec.ExecutableIdentity.CanonicalPath != wantPath || bridge.spec.ExecutableIdentity.SHA256 != wantDigest {
		t.Fatalf("pinned target identity = executable %q identity %#v, want %q / %s", bridge.spec.Executable, bridge.spec.ExecutableIdentity, wantPath, wantDigest)
	}
}

func TestNewPolicyRejectsZeroTaskPaths(t *testing.T) {
	if _, err := NewPolicy(tasksandbox.TaskPaths{}); err == nil {
		t.Fatal("NewPolicy() accepted zero TaskPaths")
	}
}

func TestDaemonPATHCannotOverlapWritableTaskRoots(t *testing.T) {
	paths := mustTaskPaths(t, true)
	nestedBin := filepath.Join(paths.WorkDir(), "bin")
	if err := os.Mkdir(nestedBin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, daemonPath := range []string{
		paths.WorkDir(),
		filepath.Dir(paths.WorkDir()),
		nestedBin,
	} {
		installation := Installation{DaemonPath: daemonPath}
		if err := validateInstallationIsolation(installation, paths); err == nil || !strings.Contains(err.Error(), "overlaps writable task root") {
			t.Fatalf("validateInstallationIsolation(%q) error = %v", daemonPath, err)
		}
	}
	safe := t.TempDir()
	if err := validateInstallationIsolation(Installation{DaemonPath: safe}, paths); err != nil {
		t.Fatalf("safe daemon PATH rejected: %v", err)
	}
}

func TestInstallationIsolationRejectsDependencySymlinkIntoWritableRoot(t *testing.T) {
	paths := mustTaskPaths(t, true)
	target := filepath.Join(paths.WorkDir(), "hostile-env")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	safeBin := t.TempDir()
	symlink := filepath.Join(safeBin, "env")
	if err := os.Symlink(target, symlink); err != nil {
		t.Fatal(err)
	}
	canonicalTarget, err := filepath.EvalSymlinks(symlink)
	if err != nil {
		t.Fatal(err)
	}
	installation := Installation{
		DaemonPath: safeBin,
		Dependencies: map[string]ExecutableIdentity{
			"env": {Path: canonicalTarget, SHA256: "fixture"},
		},
	}
	err = validateInstallationIsolation(installation, paths)
	if err == nil || !strings.Contains(err.Error(), "overlaps writable task root") {
		t.Fatalf("dependency symlink target isolation error = %v", err)
	}
}

func TestDaemonPATHIsolationRejectsCaseVariantAncestor(t *testing.T) {
	parent := t.TempDir()
	dependencyRoot := filepath.Join(parent, "TrustedCaseRoot")
	writableRoot := filepath.Join(dependencyRoot, "work")
	if err := os.MkdirAll(writableRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	caseVariant := filepath.Join(parent, "trustedcaseroot")
	variantInfo, err := os.Stat(caseVariant)
	if os.IsNotExist(err) {
		t.Skip("filesystem is case-sensitive")
	}
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Stat(dependencyRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(variantInfo, rootInfo) {
		t.Skip("case variant does not resolve to the same directory")
	}
	overlap, err := filesystemPathsOverlap(caseVariant, writableRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !overlap {
		t.Fatal("case-variant daemon PATH ancestor was not detected")
	}
}

func mustTaskPaths(t *testing.T, withIssue bool) tasksandbox.TaskPaths {
	t.Helper()
	root := t.TempDir()
	makeDir := func(name string) string {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return canonical
	}
	issue := ""
	if withIssue {
		issue = makeDir("issue-state")
	}
	paths, err := tasksandbox.NewTaskPaths(tasksandbox.TaskPathInput{
		WorkDir: makeDir("work"), TaskHome: makeDir("home"), TaskTemp: makeDir("temp"),
		ControlDir: makeDir("control"), TaskStateDir: makeDir("task-state"), IssueStateDir: issue,
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func slicesContain(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
