//go:build !windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// unixDirectProcessOwner keeps a marker process as the process-group leader.
// The runtime leader joins that already-existing group. The marker ignores
// SIGTERM and is never reaped until the final SIGKILL scrub has completed, so
// the numeric PGID cannot be reused after the runtime leader exits.
type unixDirectProcessOwner struct {
	mu          sync.Mutex
	marker      *exec.Cmd
	pgid        int
	hardKilled  bool
	cleanupOnce sync.Once
	cleanupErr  error
}

func newDirectProcessOwner() directProcessOwner {
	return &unixDirectProcessOwner{}
}

func (o *unixDirectProcessOwner) Start(ctx context.Context, cmd *exec.Cmd) error {
	const sleepPath = "/bin/sleep"
	sleepInfo, err := os.Stat(sleepPath)
	if err != nil {
		return fmt.Errorf("inspect process-group marker executable: %w", err)
	}
	if sleepInfo.Mode()&0o111 == 0 {
		return fmt.Errorf("process-group marker executable %q is not executable", sleepPath)
	}

	// POSIX preserves ignored signal dispositions across exec. Using a tiny
	// shell only to install SIG_IGN and immediately exec sleep gives us a
	// single, non-spinning marker that survives the graceful TERM phase.
	readyReader, readyWriter, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create process-group marker readiness pipe: %w", err)
	}
	marker := exec.Command("/bin/sh", "-c", `trap '' TERM; printf . >&3; exec 3>&-; exec "$1" 2147483647`, "multica-runtime-process-marker", sleepPath)
	marker.ExtraFiles = []*os.File{readyWriter}
	configureProcessGroup(marker)
	if err := marker.Start(); err != nil {
		_ = readyReader.Close()
		_ = readyWriter.Close()
		return fmt.Errorf("start process-group marker: %w", err)
	}
	_ = readyWriter.Close()

	o.mu.Lock()
	o.marker = marker
	o.pgid = marker.Process.Pid
	o.mu.Unlock()

	ready := make(chan error, 1)
	go func() {
		var markerReady [1]byte
		_, err := io.ReadFull(readyReader, markerReady[:])
		if err == nil && markerReady[0] != '.' {
			err = fmt.Errorf("unexpected marker readiness byte %q", markerReady[0])
		}
		ready <- err
	}()
	select {
	case err := <-ready:
		_ = readyReader.Close()
		if err != nil {
			return errors.Join(fmt.Errorf("process-group marker did not become ready: %w", err), o.Cleanup(250*time.Millisecond))
		}
	case <-time.After(time.Second):
		_ = readyReader.Close()
		return errors.Join(errors.New("process-group marker readiness timed out"), o.Cleanup(250*time.Millisecond))
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, o.Cleanup(250*time.Millisecond))
	}

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = marker.Process.Pid
	if err := cmd.Start(); err != nil {
		cleanupErr := o.Cleanup(250 * time.Millisecond)
		return errors.Join(fmt.Errorf("start runtime leader: %w", err), cleanupErr)
	}
	return nil
}

func (o *unixDirectProcessOwner) Signal(sig syscall.Signal) error {
	o.mu.Lock()
	pgid := o.pgid
	o.mu.Unlock()
	if pgid == 0 {
		return errors.New("runtime process group is not owned")
	}
	if err := syscall.Kill(-pgid, sig); err != nil {
		return fmt.Errorf("signal runtime process group %d: %w", pgid, err)
	}
	if sig == syscall.SIGKILL {
		o.mu.Lock()
		o.hardKilled = true
		o.mu.Unlock()
	}
	return nil
}

func (o *unixDirectProcessOwner) Cleanup(timeout time.Duration) error {
	o.cleanupOnce.Do(func() {
		o.mu.Lock()
		marker := o.marker
		pgid := o.pgid
		hardKilled := o.hardKilled
		o.mu.Unlock()
		if marker == nil || pgid == 0 {
			return
		}

		// Keep the marker unreaped while actively scrubbing the stable group.
		// The second pass closes the narrow fork-vs-signal race without ever
		// signalling a naked numeric PGID after its owner has been reaped.
		firstErr := syscall.Kill(-pgid, syscall.SIGKILL)
		scrubDelay := 10 * time.Millisecond
		if timeout > 0 && timeout < scrubDelay {
			scrubDelay = timeout
		}
		if scrubDelay > 0 {
			time.Sleep(scrubDelay)
		}
		secondErr := syscall.Kill(-pgid, syscall.SIGKILL)
		if errors.Is(secondErr, syscall.ESRCH) || errors.Is(secondErr, syscall.EPERM) {
			secondErr = nil
		}

		waitDone := make(chan error, 1)
		go func() { waitDone <- marker.Wait() }()
		var waitErr error
		if timeout <= 0 {
			waitErr = <-waitDone
		} else {
			select {
			case waitErr = <-waitDone:
			case <-time.After(timeout):
				waitErr = fmt.Errorf("process-group marker %d was not reaped within %s", pgid, timeout)
			}
		}
		// SIGKILL is the marker's expected exit. Only syscall/timeout failures
		// are cleanup failures; exec.ExitError from marker.Wait is not.
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			waitErr = nil
		}
		if firstErr != nil && !(hardKilled && (errors.Is(firstErr, syscall.ESRCH) || errors.Is(firstErr, syscall.EPERM))) {
			firstErr = fmt.Errorf("scrub runtime process group %d: %w", pgid, firstErr)
		} else {
			firstErr = nil
		}
		if secondErr != nil {
			secondErr = fmt.Errorf("rescrub runtime process group %d: %w", pgid, secondErr)
		}
		o.cleanupErr = errors.Join(firstErr, secondErr, waitErr)
	})
	return o.cleanupErr
}
