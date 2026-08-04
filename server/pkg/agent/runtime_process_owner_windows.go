//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// windowsDirectProcessOwner assigns the suspended runtime leader to a Job
// Object before any runtime code can execute. KILL_ON_JOB_CLOSE makes the Job
// Object, rather than a best-effort leader PID kill, the descendant owner.
type windowsDirectProcessOwner struct {
	mu          sync.Mutex
	job         windows.Handle
	cleanupOnce sync.Once
	cleanupErr  error
}

// Windows does not expose this Job Object accounting record through x/sys,
// but QueryInformationJobObject uses the documented fixed-width layout. We
// only need ActiveProcesses to positively confirm descendant exit.
type windowsJobBasicAccountingInformation struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

func newDirectProcessOwner() directProcessOwner {
	return &windowsDirectProcessOwner{}
}

func (o *windowsDirectProcessOwner) Start(ctx context.Context, cmd *exec.Cmd) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create runtime Job Object: %w", err)
	}
	o.mu.Lock()
	o.job = job
	o.mu.Unlock()

	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		return errors.Join(fmt.Errorf("configure runtime Job Object: %w", err), o.Cleanup(0))
	}

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := ctx.Err(); err != nil {
		return errors.Join(err, o.Cleanup(0))
	}
	if err := cmd.Start(); err != nil {
		return errors.Join(fmt.Errorf("start suspended runtime leader: %w", err), o.Cleanup(0))
	}

	processHandle, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION,
		false,
		uint32(cmd.Process.Pid),
	)
	if err != nil {
		return o.failStartedProcess(cmd, fmt.Errorf("open suspended runtime leader: %w", err))
	}
	assignErr := windows.AssignProcessToJobObject(job, processHandle)
	closeErr := windows.CloseHandle(processHandle)
	if assignErr != nil {
		return o.failStartedProcess(cmd, errors.Join(fmt.Errorf("assign runtime leader to Job Object: %w", assignErr), closeErr))
	}
	if closeErr != nil {
		return o.failStartedProcess(cmd, fmt.Errorf("close runtime leader handle after Job assignment: %w", closeErr))
	}

	if err := ctx.Err(); err != nil {
		return o.failStartedProcess(cmd, err)
	}
	if err := resumeWindowsProcessThreads(uint32(cmd.Process.Pid)); err != nil {
		return o.failStartedProcess(cmd, fmt.Errorf("resume Job-owned runtime leader: %w", err))
	}
	return nil
}

func (o *windowsDirectProcessOwner) failStartedProcess(cmd *exec.Cmd, cause error) error {
	const cleanupTimeout = 5 * time.Second
	const reapTimeout = cleanupTimeout + time.Second
	cleanupDone := make(chan error, 1)
	go func() {
		cleanupDone <- o.Cleanup(cleanupTimeout)
	}()

	// Job termination is already in flight before this leader-only fallback.
	// The fallback still matters when failure happened before Job assignment.
	killErr := cmd.Process.Kill()
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	deadline := time.NewTimer(reapTimeout)
	defer deadline.Stop()
	var cleanupErr, waitErr error
	for cleanupDone != nil || waitDone != nil {
		select {
		case cleanupErr = <-cleanupDone:
			cleanupDone = nil
		case waitErr = <-waitDone:
			waitDone = nil
		case <-deadline.C:
			var timeoutErr error
			if cleanupDone != nil {
				timeoutErr = errors.Join(timeoutErr, fmt.Errorf("clean failed runtime Job Object within %s", reapTimeout))
			}
			if waitDone != nil {
				timeoutErr = errors.Join(timeoutErr, fmt.Errorf("reap failed runtime leader within %s", reapTimeout))
			}
			return errors.Join(cause, killErr, cleanupErr, waitErr, timeoutErr)
		}
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		waitErr = nil
	}
	return errors.Join(cause, killErr, cleanupErr, waitErr)
}

func resumeWindowsProcessThreads(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot runtime threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	if err := windows.Thread32First(snapshot, &entry); err != nil {
		return fmt.Errorf("enumerate runtime threads: %w", err)
	}
	resumed := 0
	for {
		if entry.OwnerProcessID == pid {
			thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if err != nil {
				return fmt.Errorf("open runtime thread %d: %w", entry.ThreadID, err)
			}
			previous, resumeErr := windows.ResumeThread(thread)
			closeErr := windows.CloseHandle(thread)
			if resumeErr != nil {
				return errors.Join(fmt.Errorf("resume runtime thread %d: %w", entry.ThreadID, resumeErr), closeErr)
			}
			if previous != 1 {
				return errors.Join(fmt.Errorf("runtime thread %d had unexpected suspend count %d", entry.ThreadID, previous), closeErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close runtime thread %d: %w", entry.ThreadID, closeErr)
			}
			resumed++
		}
		entry.Size = uint32(unsafe.Sizeof(windows.ThreadEntry32{}))
		if err := windows.Thread32Next(snapshot, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return fmt.Errorf("enumerate runtime threads: %w", err)
		}
	}
	if resumed == 0 {
		return fmt.Errorf("no suspended thread found for runtime process %d", pid)
	}
	return nil
}

func (o *windowsDirectProcessOwner) Signal(syscall.Signal) error {
	o.mu.Lock()
	job := o.job
	o.mu.Unlock()
	if job == 0 {
		return errors.New("runtime Job Object is not owned")
	}
	if err := windows.TerminateJobObject(job, 1); err != nil {
		return fmt.Errorf("terminate runtime Job Object: %w", err)
	}
	return nil
}

func (o *windowsDirectProcessOwner) Cleanup(timeout time.Duration) error {
	o.cleanupOnce.Do(func() {
		o.mu.Lock()
		job := o.job
		o.job = 0
		o.mu.Unlock()
		if job == 0 {
			return
		}
		terminateErr := windows.TerminateJobObject(job, 1)
		if terminateErr != nil {
			terminateErr = fmt.Errorf("terminate runtime Job Object during cleanup: %w", terminateErr)
		}
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		deadline := time.Now().Add(timeout)
		var confirmErr error
		for terminateErr == nil {
			accounting := windowsJobBasicAccountingInformation{}
			if err := windows.QueryInformationJobObject(
				job,
				windows.JobObjectBasicAccountingInformation,
				uintptr(unsafe.Pointer(&accounting)),
				uint32(unsafe.Sizeof(accounting)),
				nil,
			); err != nil {
				confirmErr = fmt.Errorf("query runtime Job Object cleanup: %w", err)
				break
			}
			if accounting.ActiveProcesses == 0 {
				break
			}
			if time.Now().After(deadline) {
				confirmErr = fmt.Errorf("runtime Job Object retained %d active processes after %s", accounting.ActiveProcesses, timeout)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		closeErr := windows.CloseHandle(job)
		if closeErr != nil {
			closeErr = fmt.Errorf("close runtime Job Object: %w", closeErr)
		}
		o.cleanupErr = errors.Join(terminateErr, confirmErr, closeErr)
	})
	return o.cleanupErr
}
