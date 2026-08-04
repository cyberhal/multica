//go:build unix

package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDirectRuntimeProcessNormalExitScrubsDescendantsBeforeMarkerReap(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	launcher := NewDirectRuntimeProcessLauncher()
	process, err := launcher.Prepare(context.Background(), RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args: []string{
			"-c",
			`sleep 30 >/dev/null 2>&1 & echo $! > "$1"; exit 0`,
			"multica-runtime-leader",
			pidFile,
		},
		Env: os.Environ(),
		Termination: TerminationPolicy{
			Mode:      TerminationImmediateTreeKill,
			WaitDelay: time.Second,
		},
	})
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	direct := process.(*directRuntimeProcess)
	if err := process.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	leaderPID := process.PID()
	owner := direct.owner.(*unixDirectProcessOwner)
	owner.mu.Lock()
	markerPID := owner.pgid
	owner.mu.Unlock()
	if markerPID <= 0 || markerPID == leaderPID {
		t.Fatalf("stable marker PGID = %d, runtime leader PID = %d", markerPID, leaderPID)
	}

	if err := process.Wait(); err != nil {
		t.Fatalf("Wait() error = %v", err)
	}
	if err := process.Finish(); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read descendant pid: %v", err)
	}
	descendantPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse descendant pid: %v", err)
	}
	waitProcessGone(t, descendantPID)
	if owner.marker.ProcessState == nil {
		t.Fatal("process-group marker was not reaped after final scrub")
	}
}

func TestDirectRuntimeProcessMarkerIgnoresGracefulTerm(t *testing.T) {
	launcher := NewDirectRuntimeProcessLauncher()
	process, err := launcher.Prepare(context.Background(), RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `trap 'exit 0' TERM; while :; do sleep 1; done`},
		Env:        os.Environ(),
		Termination: TerminationPolicy{
			Mode:        TerminationGracefulThenTreeKill,
			GracePeriod: 100 * time.Millisecond,
			WaitDelay:   time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	owner := process.(*directRuntimeProcess).owner.(*unixDirectProcessOwner)
	if err := owner.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("Signal(SIGTERM) error = %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	owner.mu.Lock()
	markerPID := owner.pgid
	markerState := owner.marker.ProcessState
	owner.mu.Unlock()
	if markerState != nil {
		t.Fatal("marker exited during graceful TERM phase")
	}
	if err := syscall.Kill(markerPID, 0); err != nil {
		t.Fatalf("marker does not retain PGID after TERM: %v", err)
	}
	_ = process.Wait() // SIGTERM may be reported as the leader's exit status.
	if err := process.Finish(); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
}

func TestDirectRuntimeProcessStartFailureIsOnceOnlyAndReapsMarker(t *testing.T) {
	launcher := NewDirectRuntimeProcessLauncher()
	process, err := launcher.Prepare(context.Background(), RuntimeProcessSpec{
		Executable: filepath.Join(t.TempDir(), "missing-runtime"),
		Env:        os.Environ(),
		Termination: TerminationPolicy{
			Mode:      TerminationImmediateTreeKill,
			WaitDelay: time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "start runtime leader") {
		t.Fatalf("first Start() error = %v", err)
	}
	if err := process.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("second Start() error = %v", err)
	}
	owner := process.(*directRuntimeProcess).owner.(*unixDirectProcessOwner)
	if owner.marker == nil || owner.marker.ProcessState == nil {
		t.Fatal("failed Start did not reap the process-group marker")
	}
	if err := process.Finish(); err != nil {
		t.Fatalf("Finish() after failed Start = %v", err)
	}
}

func TestDirectRuntimeProcessFinishCleansOwnerAfterTerminateTimeout(t *testing.T) {
	owner := &timeoutDirectProcessOwner{}
	process := &directRuntimeProcess{
		cmd:         exec.Command("/bin/sh", "-c", "sleep 30"),
		termination: TerminationPolicy{Mode: TerminationImmediateTreeKill, WaitDelay: 25 * time.Millisecond},
		waitDone:    make(chan struct{}),
		owner:       owner,
	}
	if err := process.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	finishErr := process.Finish()
	if finishErr == nil || !strings.Contains(finishErr.Error(), "injected signal failure") {
		t.Fatalf("Finish() error = %v", finishErr)
	}
	if owner.cleanupCalls != 1 {
		t.Fatalf("owner Cleanup calls = %d, want 1", owner.cleanupCalls)
	}
	_ = process.Wait()
}

type timeoutDirectProcessOwner struct {
	cmd          *exec.Cmd
	cleanupCalls int
}

func (o *timeoutDirectProcessOwner) Start(_ context.Context, cmd *exec.Cmd) error {
	o.cmd = cmd
	return cmd.Start()
}

func (*timeoutDirectProcessOwner) Signal(syscall.Signal) error {
	return errors.New("injected signal failure")
}

func (o *timeoutDirectProcessOwner) Cleanup(time.Duration) error {
	o.cleanupCalls++
	return o.cmd.Process.Kill()
}
