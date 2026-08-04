package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type directRuntimeProcessLauncher struct{}

func (directRuntimeProcessLauncher) directRuntimeProcessLauncher() {}

// NewDirectRuntimeProcessLauncher returns the compatibility launcher used by
// callers that have not selected a sandbox runtime.
func NewDirectRuntimeProcessLauncher() RuntimeProcessLauncher {
	return directRuntimeProcessLauncher{}
}

func (directRuntimeProcessLauncher) Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := spec.Termination.Validate(); err != nil {
		return nil, fmt.Errorf("direct process termination policy: %w", err)
	}
	if spec.Executable == "" {
		return nil, errors.New("direct process executable is empty")
	}

	cmd := exec.Command(spec.Executable, spec.Args...)
	hideAgentWindow(cmd)
	cmd.Dir = spec.Dir
	cmd.Env = append([]string(nil), spec.Env...)
	cmd.WaitDelay = spec.Termination.WaitDelay
	return &directRuntimeProcess{
		cmd:         cmd,
		termination: spec.Termination,
		waitDone:    make(chan struct{}),
		owner:       newDirectProcessOwner(),
	}, nil
}

// directProcessOwner is the platform-specific stable identity for the whole
// runtime process tree. Unix owns a marker-led process group; Windows owns a
// Job Object. In both cases Start must fail before the runtime can execute if
// descendant ownership cannot be established.
type directProcessOwner interface {
	Start(context.Context, *exec.Cmd) error
	Signal(syscall.Signal) error
	Cleanup(time.Duration) error
}

type directRuntimeProcess struct {
	cmd         *exec.Cmd
	termination TerminationPolicy

	mu            sync.Mutex
	terminateMu   sync.Mutex
	startCalled   bool
	started       bool
	terminating   bool
	stderrClaimed bool
	pipes         []io.Closer
	waitStarted   bool
	waitErr       error
	cleanupErr    error
	cleanupOnce   sync.Once
	waitDone      chan struct{}
	finishOnce    sync.Once
	finishErr     error
	owner         directProcessOwner
}

func (p *directRuntimeProcess) StdinPipe() (io.WriteCloser, error) {
	pipe, err := p.cmd.StdinPipe()
	if err == nil {
		p.trackPipe(pipe)
	}
	return pipe, err
}

func (p *directRuntimeProcess) StdoutPipe() (io.ReadCloser, error) {
	pipe, err := p.cmd.StdoutPipe()
	if err == nil {
		p.trackPipe(pipe)
	}
	return pipe, err
}

func (p *directRuntimeProcess) StderrPipe() (io.ReadCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stderrClaimed {
		return nil, errors.New("direct process stderr is already configured")
	}
	pipe, err := p.cmd.StderrPipe()
	if err == nil {
		p.stderrClaimed = true
		p.pipes = append(p.pipes, pipe)
	}
	return pipe, err
}

func (p *directRuntimeProcess) SetStderr(writer io.Writer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.startCalled {
		return errors.New("direct process stderr must be configured before Start")
	}
	if p.stderrClaimed {
		return errors.New("direct process stderr is already configured")
	}
	p.cmd.Stderr = writer
	p.stderrClaimed = true
	return nil
}

func (p *directRuntimeProcess) Start(ctx context.Context) error {
	p.mu.Lock()
	if p.startCalled {
		p.mu.Unlock()
		return errors.New("direct process Start called more than once")
	}
	p.startCalled = true
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	p.mu.Unlock()
	if err := p.owner.Start(ctx, p.cmd); err != nil {
		return fmt.Errorf("start direct process: %w", err)
	}
	p.mu.Lock()
	p.started = true
	p.mu.Unlock()
	return nil
}

func (p *directRuntimeProcess) Wait() error {
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()
	if !started {
		return errors.New("direct process Wait called before Start")
	}
	p.startWait()
	<-p.waitDone
	p.mu.Lock()
	defer p.mu.Unlock()
	return errors.Join(p.waitErr, p.cleanupErr)
}

func (p *directRuntimeProcess) PID() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *directRuntimeProcess) Terminate(ctx context.Context) error {
	p.terminateMu.Lock()
	defer p.terminateMu.Unlock()
	p.mu.Lock()
	started := p.started
	p.terminating = true
	p.mu.Unlock()
	if !started {
		return nil
	}
	p.startWait()
	select {
	case <-p.waitDone:
		return p.cleanupAfterWait()
	default:
	}

	switch p.termination.Mode {
	case TerminationImmediateTreeKill:
		signalErr := p.owner.Signal(syscall.SIGKILL)
		return errors.Join(signalErr, p.waitAndConfirmCleanup(ctx))
	case TerminationGracefulThenTreeKill:
		signalErr := p.owner.Signal(syscall.SIGTERM)
		graceTimer := time.NewTimer(p.termination.GracePeriod)
		defer graceTimer.Stop()
		select {
		case <-p.waitDone:
			return errors.Join(signalErr, p.cleanupAfterWait())
		case <-graceTimer.C:
		case <-ctx.Done():
		}
		signalErr = errors.Join(signalErr, p.owner.Signal(syscall.SIGKILL))
		return errors.Join(signalErr, p.waitAndConfirmCleanup(ctx))
	}
	return nil
}

func (p *directRuntimeProcess) Finish() error {
	p.finishOnce.Do(func() {
		p.mu.Lock()
		started := p.started
		p.mu.Unlock()
		if started {
			deadline := p.termination.GracePeriod + p.termination.WaitDelay
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			p.finishErr = errors.Join(p.Terminate(ctx), p.cleanupOwner())
			cancel()
		} else {
			p.finishErr = p.cleanupOwner()
		}
		p.closePipes()
	})
	return p.finishErr
}

func (p *directRuntimeProcess) startWait() {
	p.mu.Lock()
	if p.waitStarted {
		p.mu.Unlock()
		return
	}
	p.waitStarted = true
	p.mu.Unlock()
	go func() {
		waitErr := p.cmd.Wait()
		p.mu.Lock()
		terminating := p.terminating
		p.mu.Unlock()
		if !terminating {
			p.cleanupOwner()
		}
		p.mu.Lock()
		p.waitErr = waitErr
		p.mu.Unlock()
		close(p.waitDone)
	}()
}

func (p *directRuntimeProcess) waitAndConfirmCleanup(ctx context.Context) error {
	select {
	case <-p.waitDone:
		return p.cleanupAfterWait()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *directRuntimeProcess) cleanupAfterWait() error {
	return p.cleanupOwner()
}

func (p *directRuntimeProcess) cleanupOwner() error {
	p.cleanupOnce.Do(func() {
		cleanupErr := p.owner.Cleanup(p.termination.WaitDelay)
		p.mu.Lock()
		p.cleanupErr = cleanupErr
		p.mu.Unlock()
	})
	p.mu.Lock()
	result := p.cleanupErr
	p.mu.Unlock()
	return result
}

func (p *directRuntimeProcess) trackPipe(pipe io.Closer) {
	p.mu.Lock()
	p.pipes = append(p.pipes, pipe)
	p.mu.Unlock()
}

func (p *directRuntimeProcess) closePipes() {
	p.mu.Lock()
	pipes := append([]io.Closer(nil), p.pipes...)
	p.pipes = nil
	p.mu.Unlock()
	for _, pipe := range pipes {
		_ = pipe.Close()
	}
}
