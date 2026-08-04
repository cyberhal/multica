package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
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
	Executable         string
	ExecutableIdentity *RuntimeExecutableIdentity
	Args               []string
	Dir                string
	Env                []string
	Termination        TerminationPolicy
}

// RuntimeExecutableIdentity pins the canonical path and SHA-256 digest that
// an outer launcher must verify at its final target-spawn boundary.
type RuntimeExecutableIdentity struct {
	CanonicalPath string
	SHA256        string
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

// ExternalSandboxRuntimeProcessLauncher marks a launcher whose process is
// prepared behind an already-verified external OS sandbox. The marker keeps
// security-sensitive provider policies from accepting the direct launcher by
// accident while leaving RuntimeProcessLauncher usable by legacy providers.
type ExternalSandboxRuntimeProcessLauncher interface {
	RuntimeProcessLauncher
	IsExternalSandboxRuntimeProcessLauncher() bool
}

// RuntimeExecutableIdentityLauncher proves that executable identities in a
// RuntimeProcessSpec are enforced at the launcher's final target spawn.
type RuntimeExecutableIdentityLauncher interface {
	EnforcesRuntimeExecutableIdentity() bool
}

// ExternalSandboxRuntimeBinding is the task identity compiled into one outer
// sandbox policy. Provider state must bind to the same WorkDir and ControlDir.
type ExternalSandboxRuntimeBinding struct {
	WorkDir    string
	ControlDir string
}

// TaskBoundExternalSandboxRuntimeProcessLauncher exposes only the task path
// identity needed by provider adapters; sandbox implementation stays private.
type TaskBoundExternalSandboxRuntimeProcessLauncher interface {
	ExternalSandboxRuntimeBinding() ExternalSandboxRuntimeBinding
}

// runtimeProcessCleanup makes provider lifecycle failures part of the task
// outcome. Providers still decide when protocol shutdown/termination happens;
// this helper only accumulates launcher-owned lifecycle errors and guarantees
// Finish runs before a Result becomes observable.
type runtimeProcessCleanup struct {
	provider string
	process  RuntimeProcess

	mu         sync.Mutex
	err        error
	finishOnce sync.Once
}

func newRuntimeProcessCleanup(provider string, process RuntimeProcess) *runtimeProcessCleanup {
	return &runtimeProcessCleanup{provider: provider, process: process}
}

func (c *runtimeProcessCleanup) Record(operation string, err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	c.err = errors.Join(c.err, fmt.Errorf("%s: %w", operation, err))
	c.mu.Unlock()
}

func (c *runtimeProcessCleanup) Finish() error {
	c.finishOnce.Do(func() {
		c.Record("finish", c.process.Finish())
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *runtimeProcessCleanup) Apply(result Result) Result {
	if err := c.Finish(); err != nil {
		result.Status = "failed"
		cleanupMessage := fmt.Sprintf("%s runtime cleanup failed: %v", c.provider, err)
		if strings.TrimSpace(result.Error) == "" {
			result.Error = cleanupMessage
		} else {
			result.Error += "; " + cleanupMessage
		}
		// Retry markers assume the prior runtime is positively gone. A cleanup
		// failure invalidates that evidence even if the protocol failure itself
		// would otherwise have been replay-safe.
		result.ResumeRejected = false
		result.codexInitializeRetrySafe = false
		result.codexStartupRefreshRetrySafe = false
	}
	return result
}

func finishRuntimeProcessOnReturn(cleanup *runtimeProcessCleanup, resultErr error) error {
	if cleanupErr := cleanup.Finish(); cleanupErr != nil {
		return errors.Join(resultErr, fmt.Errorf("%s runtime cleanup failed: %w", cleanup.provider, cleanupErr))
	}
	return resultErr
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
	if launcher == nil || isNilRuntimeProcessLauncher(launcher) {
		return RuntimeProcessLauncherSelection{selected: true}, errors.New("selected runtime process launcher is nil")
	}
	return RuntimeProcessLauncherSelection{launcher: launcher, selected: true}, nil
}

func isNilRuntimeProcessLauncher(launcher RuntimeProcessLauncher) bool {
	value := reflect.ValueOf(launcher)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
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

func (s RuntimeProcessLauncherSelection) isExternalSandbox() bool {
	launcher, ok := s.launcher.(ExternalSandboxRuntimeProcessLauncher)
	return ok && launcher.IsExternalSandboxRuntimeProcessLauncher()
}

func (s RuntimeProcessLauncherSelection) enforcesRuntimeExecutableIdentity() bool {
	launcher, ok := s.launcher.(RuntimeExecutableIdentityLauncher)
	return ok && launcher.EnforcesRuntimeExecutableIdentity()
}

func (s RuntimeProcessLauncherSelection) externalSandboxRuntimeBinding() (ExternalSandboxRuntimeBinding, bool) {
	launcher, ok := s.launcher.(TaskBoundExternalSandboxRuntimeProcessLauncher)
	if !ok {
		return ExternalSandboxRuntimeBinding{}, false
	}
	return launcher.ExternalSandboxRuntimeBinding(), true
}

type invalidRuntimeProcessLauncher struct{ err error }

func (l invalidRuntimeProcessLauncher) Prepare(context.Context, RuntimeProcessSpec) (RuntimeProcess, error) {
	return nil, l.err
}
