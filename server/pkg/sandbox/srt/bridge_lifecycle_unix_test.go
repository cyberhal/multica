//go:build !windows

package srt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestBridgeReadinessWaitsForActualTargetSpawn(t *testing.T) {
	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: target,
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
	var diagnostics bytes.Buffer
	if err := process.SetStderr(&diagnostics); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	err = process.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "target spawn failed") {
		t.Fatalf("Start() error = %v, want target spawn failure before readiness; stderr=%q", err, diagnostics.String())
	}
}

func TestBridgeControlDirectoryIsLockedForPreparedProcess(t *testing.T) {
	installation := mustResolveFakeBridgePackage(t)
	controlDir := t.TempDir()
	before, err := os.Stat(controlDir)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := newBridgeLauncher(installation, controlDir, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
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
	info, err := os.Stat(controlDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o500 {
		t.Fatalf("locked control directory mode = %o, want 500", got)
	}
	if err := os.WriteFile(filepath.Join(controlDir, "replacement"), []byte("x"), 0o600); err == nil {
		t.Fatal("write into locked control directory succeeded")
	}
	if err := os.Rename(filepath.Join(controlDir, bridgeFilename), filepath.Join(controlDir, "replaced.mjs")); err == nil {
		t.Fatal("replace locked bridge succeeded")
	}
	if err := process.Finish(); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(controlDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != before.Mode().Perm() {
		t.Fatalf("released control directory mode = %o, want original %o", got, before.Mode().Perm())
	}
}

func TestBridgeNormalExitCleansBackgroundProcessGroup(t *testing.T) {
	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "background.pid")
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `sleep 30 & printf '%d' "$!" > "$1"`, "multica", pidFile},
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
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	pid := readPIDFile(t, pidFile)
	if !waitForProcessExit(pid, 3*time.Second) {
		t.Fatalf("background pid %d survived normal runtime exit", pid)
	}
}

func TestBridgeCanceledGraceStillForcesTreeKill(t *testing.T) {
	if err := exec.Command("/bin/ps", "-axo", "pid=,ppid=").Run(); err != nil {
		t.Skipf("host sandbox does not permit process-tree enumeration: %v", err)
	}
	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "background.pid")
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `trap '' TERM; sleep 30 & printf '%d' "$!" > "$1"; wait`, "multica", pidFile},
		Dir:        t.TempDir(),
		Env:        os.Environ(),
		Termination: agent.TerminationPolicy{
			Mode:        agent.TerminationGracefulThenTreeKill,
			GracePeriod: 5 * time.Second,
			WaitDelay:   3 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Finish() })
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	pid := waitForPIDFile(t, pidFile, 3*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	terminateErr := process.Terminate(ctx)
	if elapsed := time.Since(started); elapsed >= 5*time.Second {
		t.Fatalf("canceled termination waited full grace period: %v", elapsed)
	}
	if !waitForProcessExit(pid, 3*time.Second) {
		output, _ := exec.Command("/bin/ps", "-o", "pid=,ppid=,pgid=,state=,command=", "-p", strconv.Itoa(pid)).CombinedOutput()
		t.Fatalf("background pid %d survived canceled graceful termination: terminate=%v ps=%q", pid, terminateErr, output)
	}
}

func TestBridgeGraceTimeoutEscalatesToTreeKill(t *testing.T) {
	if err := exec.Command("/bin/ps", "-axo", "pid=,ppid=").Run(); err != nil {
		t.Skipf("host sandbox does not permit process-tree enumeration: %v", err)
	}
	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "background.pid")
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `trap '' TERM; sleep 30 & printf '%d' "$!" > "$1"; wait`, "multica", pidFile},
		Dir:        t.TempDir(),
		Env:        os.Environ(),
		Termination: agent.TerminationPolicy{
			Mode:        agent.TerminationGracefulThenTreeKill,
			GracePeriod: 100 * time.Millisecond,
			WaitDelay:   3 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Finish() })
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	pid := waitForPIDFile(t, pidFile, 3*time.Second)
	started := time.Now()
	if err := process.Terminate(context.Background()); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	if elapsed < 100*time.Millisecond || elapsed >= 3*time.Second {
		t.Fatalf("grace escalation elapsed = %v, want >=100ms and <3s", elapsed)
	}
	if !waitForProcessExit(pid, 3*time.Second) {
		t.Fatalf("background pid %d survived grace-timeout escalation", pid)
	}
}

func TestBridgePrivateTargetKillSurvivesEnumerationFailure(t *testing.T) {
	installation := mustResolveFakeBridgePackage(t)
	launcher, err := newBridgeLauncher(installation, t.TempDir(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "background.pid")
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `trap '' TERM; sleep 30 & printf '%d' "$!" > "$1"; wait`, "multica", pidFile},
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
	bridge, ok := process.(*bridgeProcess)
	if !ok {
		t.Fatalf("prepared process type = %T, want *bridgeProcess", process)
	}
	bridge.snapshotTree = func(_ int) ([]processIdentity, error) {
		return nil, errors.New("fixture process enumeration failed")
	}
	t.Cleanup(func() { _ = process.Finish() })
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	pid := waitForPIDFile(t, pidFile, 3*time.Second)
	err = process.Terminate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "fixture process enumeration failed") {
		t.Fatalf("Terminate() error = %v, want preserved enumeration diagnostic", err)
	}
	if !waitForProcessExit(pid, 3*time.Second) {
		t.Fatalf("private target pid %d survived enumeration failure fallback", pid)
	}
}

func TestSignalProcessIdentityRejectsPIDReuse(t *testing.T) {
	identity, exists, err := currentProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("current process identity was not found")
	}
	if err := signalProcessIdentity(identity, syscall.Signal(0)); err != nil {
		t.Fatalf("matching process identity rejected: %v", err)
	}
	identity.Started += "-reused"
	if err := signalProcessIdentity(identity, syscall.SIGKILL); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("reused process identity error = %v", err)
	}
}

func waitForPIDFile(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			pid, parseErr := strconv.Atoi(string(data))
			if parseErr != nil {
				t.Fatalf("parse pid file %q: %v", path, parseErr)
			}
			return pid
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for pid file %q", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func waitForProcessExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}
