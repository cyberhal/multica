package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// TerminationMode declares how a launcher stops the complete runtime process
// tree. Providers choose the semantic mode; launchers own the signals.
type TerminationMode string

const (
	TerminationImmediateTreeKill    TerminationMode = "immediate-tree-kill"
	TerminationGracefulThenTreeKill TerminationMode = "graceful-then-tree-kill"
)

// TerminationPolicy is immutable launch-time process lifecycle data.
type TerminationPolicy struct {
	Mode        TerminationMode
	GracePeriod time.Duration
	WaitDelay   time.Duration
}

// Validate rejects ambiguous or unusable termination policies.
func (p TerminationPolicy) Validate() error {
	switch p.Mode {
	case TerminationImmediateTreeKill:
		if p.GracePeriod != 0 {
			return fmt.Errorf("immediate tree kill cannot have grace period %s", p.GracePeriod)
		}
	case TerminationGracefulThenTreeKill:
		if p.GracePeriod <= 0 {
			return fmt.Errorf("graceful tree termination requires a positive grace period")
		}
	default:
		return fmt.Errorf("unknown termination mode %q", p.Mode)
	}
	if p.WaitDelay <= 0 {
		return fmt.Errorf("runtime process wait delay must be positive")
	}
	return nil
}

// RuntimeProcessSpec is the provider-neutral description of one agent runtime
// leader. It deliberately contains no sandbox implementation settings.
type RuntimeProcessSpec struct {
	Executable  string
	Args        []string
	Dir         string
	Env         []string
	Termination TerminationPolicy
}

// RuntimeProcess owns pipes, launch readiness, tree termination, waiting and
// final cleanup without exposing an *exec.Cmd to provider code.
type RuntimeProcess interface {
	StdinPipe() (io.WriteCloser, error)
	StdoutPipe() (io.ReadCloser, error)
	StderrPipe() (io.ReadCloser, error)
	SetStderr(io.Writer) error
	Start(ctx context.Context) error
	Wait() error
	PID() int
	Terminate(ctx context.Context) error
	Finish() error
}

// RuntimeProcessLauncher prepares one process. Callers must defer Finish
// immediately after Prepare succeeds, including when Start later fails.
type RuntimeProcessLauncher interface {
	Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error)
}

// RuntimeProcessLauncherSelection distinguishes the legacy, unselected zero
// value from an explicitly selected launcher. A selected launcher can only be
// constructed through SelectRuntimeProcessLauncher, so selection can never
// silently degrade to direct execution because a nil launcher was supplied.
type RuntimeProcessLauncherSelection struct {
	launcher RuntimeProcessLauncher
	selected bool
}

// SelectRuntimeProcessLauncher records an explicit runtime launcher choice.
func SelectRuntimeProcessLauncher(launcher RuntimeProcessLauncher) (RuntimeProcessLauncherSelection, error) {
	if launcher == nil {
		return RuntimeProcessLauncherSelection{selected: true}, errors.New("selected runtime process launcher is nil")
	}
	return RuntimeProcessLauncherSelection{launcher: launcher, selected: true}, nil
}

func (s RuntimeProcessLauncherSelection) resolve() RuntimeProcessLauncher {
	if s.launcher != nil {
		return s.launcher
	}
	if s.selected {
		return invalidRuntimeProcessLauncher{err: errors.New("selected runtime process launcher is nil")}
	}
	return NewDirectRuntimeProcessLauncher()
}

type invalidRuntimeProcessLauncher struct{ err error }

func (l invalidRuntimeProcessLauncher) Prepare(context.Context, RuntimeProcessSpec) (RuntimeProcess, error) {
	return nil, l.err
}
