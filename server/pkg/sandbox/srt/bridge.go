package srt

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

const (
	bridgeFilename             = "bridge.mjs"
	statusOutputLimit          = 64 << 10
	processBoundaryEnvironment = "MULTICA_PROCESS_BOUNDARY_ID"
)

//go:embed bridge.mjs
var embeddedBridge []byte

type bridgeLauncher struct {
	installation          Installation
	bridgePath            string
	bridgeSHA256          string
	runtimeConfig         json.RawMessage
	controlGuard          *controlDirectoryGuard
	allowUnmatchedNetwork bool
	cleanupMarked         func(string, time.Duration) error
	wrapperEnvironment    map[string]string
}

type bridgeLaunchContract struct {
	ModuleURL             string          `json:"moduleURL"`
	Config                json.RawMessage `json:"config"`
	AllowUnmatchedNetwork bool            `json:"allowUnmatchedNetwork"`
	Target                bridgeTarget    `json:"target"`
}

type bridgeTarget struct {
	Executable       string   `json:"executable"`
	ExecutableSHA256 string   `json:"executableSHA256,omitempty"`
	Args             []string `json:"args"`
	Dir              string   `json:"dir"`
	Env              []string `json:"env"`
	BaseEnv          []string `json:"baseEnv"`
}

type bridgeStatus struct {
	Type   string `json:"type"`
	OK     bool   `json:"ok"`
	PID    int    `json:"pid"`
	Error  string `json:"error"`
	Signal string `json:"signal"`
}

func newBridgeLauncher(installation Installation, controlDir string, runtimeConfig json.RawMessage) (agent.RuntimeProcessLauncher, error) {
	return newBridgeLauncherConfigured(installation, controlDir, runtimeConfig, true, func(string, time.Duration) error { return nil })
}

func newBridgeLauncherWithNetworkCallback(installation Installation, controlDir string, runtimeConfig json.RawMessage, allowUnmatchedNetwork bool) (agent.RuntimeProcessLauncher, error) {
	return newBridgeLauncherConfigured(installation, controlDir, runtimeConfig, allowUnmatchedNetwork, cleanupMarkedProcesses)
}

func newBridgeLauncherConfigured(installation Installation, controlDir string, runtimeConfig json.RawMessage, allowUnmatchedNetwork bool, cleanupMarked func(string, time.Duration) error) (agent.RuntimeProcessLauncher, error) {
	return newBridgeLauncherConfiguredWithEnvironment(installation, controlDir, runtimeConfig, allowUnmatchedNetwork, cleanupMarked, nil)
}

func newBridgeLauncherConfiguredWithEnvironment(installation Installation, controlDir string, runtimeConfig json.RawMessage, allowUnmatchedNetwork bool, cleanupMarked func(string, time.Duration) error, wrapperEnvironment map[string]string) (agent.RuntimeProcessLauncher, error) {
	if err := validateSupportedPlatform(runtime.GOOS); err != nil {
		return nil, err
	}
	if err := installation.Revalidate(); err != nil {
		return nil, err
	}
	if !json.Valid(runtimeConfig) {
		return nil, errors.New("anthropic-srt runtime config is not valid JSON")
	}
	canonicalDir, err := canonicalDirectory(controlDir)
	if err != nil {
		return nil, fmt.Errorf("resolve anthropic-srt control directory: %w", err)
	}
	bridgePath, bridgeSHA, err := materializeBridge(canonicalDir)
	if err != nil {
		return nil, err
	}
	installation.Dependencies = cloneExecutableIdentities(installation.Dependencies)
	return &bridgeLauncher{
		installation:          installation,
		bridgePath:            bridgePath,
		bridgeSHA256:          bridgeSHA,
		runtimeConfig:         append(json.RawMessage(nil), runtimeConfig...),
		controlGuard:          &controlDirectoryGuard{path: canonicalDir},
		allowUnmatchedNetwork: allowUnmatchedNetwork,
		cleanupMarked:         cleanupMarked,
		wrapperEnvironment:    cloneEnvironmentMap(wrapperEnvironment),
	}, nil
}

func (l *bridgeLauncher) Prepare(ctx context.Context, spec agent.RuntimeProcessSpec) (agent.RuntimeProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := l.installation.Revalidate(); err != nil {
		return nil, err
	}
	bridgeSHA, err := hashFile(l.bridgePath)
	if err != nil {
		return nil, fmt.Errorf("revalidate anthropic-srt bridge %q: %w", l.bridgePath, err)
	}
	if bridgeSHA != l.bridgeSHA256 {
		return nil, fmt.Errorf("anthropic-srt bridge identity drift at %q", l.bridgePath)
	}
	if err := spec.Termination.Validate(); err != nil {
		return nil, fmt.Errorf("anthropic-srt process termination policy: %w", err)
	}
	executable, err := canonicalFile(spec.Executable)
	if err != nil {
		return nil, fmt.Errorf("resolve anthropic-srt target executable %q: %w", spec.Executable, err)
	}
	executableSHA256 := ""
	if spec.ExecutableIdentity != nil {
		if spec.ExecutableIdentity.CanonicalPath != executable {
			return nil, fmt.Errorf("anthropic-srt target executable identity path %q does not match canonical target %q", spec.ExecutableIdentity.CanonicalPath, executable)
		}
		digest, err := hex.DecodeString(spec.ExecutableIdentity.SHA256)
		if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != spec.ExecutableIdentity.SHA256 {
			return nil, errors.New("anthropic-srt target executable identity requires a lowercase SHA-256 digest")
		}
		executableSHA256 = spec.ExecutableIdentity.SHA256
	}
	dir, err := canonicalDirectory(spec.Dir)
	if err != nil {
		return nil, fmt.Errorf("resolve anthropic-srt target cwd %q: %w", spec.Dir, err)
	}
	boundaryID, err := newProcessBoundaryID()
	if err != nil {
		return nil, err
	}

	controlRead, controlWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create anthropic-srt control pipe: %w", err)
	}
	statusRead, statusWrite, err := os.Pipe()
	if err != nil {
		_ = controlRead.Close()
		_ = controlWrite.Close()
		return nil, fmt.Errorf("create anthropic-srt status pipe: %w", err)
	}
	signalRead, signalWrite, err := os.Pipe()
	if err != nil {
		closeFiles(controlRead, controlWrite, statusRead, statusWrite)
		return nil, fmt.Errorf("create anthropic-srt signal pipe: %w", err)
	}

	targetEnvironment := boundaryProcessEnvironment(spec.Env, boundaryID)
	wrapperEnvironment := trustedBridgeEnvironment(os.Environ(), l.installation.DaemonPath, l.wrapperEnvironment, boundaryID)
	contract := bridgeLaunchContract{
		ModuleURL:             l.installation.ModuleURL,
		Config:                append(json.RawMessage(nil), l.runtimeConfig...),
		AllowUnmatchedNetwork: l.allowUnmatchedNetwork,
		Target: bridgeTarget{
			Executable:       executable,
			ExecutableSHA256: executableSHA256,
			Args:             append([]string{}, spec.Args...),
			Dir:              dir,
			Env:              targetEnvironment,
			BaseEnv:          append([]string(nil), wrapperEnvironment...),
		},
	}
	cmd := exec.Command(l.installation.NodePath, l.bridgePath)
	cmd.Dir = dir
	cmd.Env = wrapperEnvironment
	cmd.ExtraFiles = []*os.File{controlRead, statusWrite, signalRead}
	cmd.WaitDelay = spec.Termination.WaitDelay
	configureBridgeProcess(cmd)
	releaseControl, err := l.controlGuard.acquire()
	if err != nil {
		closeFiles(controlRead, controlWrite, statusRead, statusWrite, signalRead, signalWrite)
		return nil, err
	}
	bridgeSHA, err = hashFile(l.bridgePath)
	if err != nil || bridgeSHA != l.bridgeSHA256 {
		_ = releaseControl()
		closeFiles(controlRead, controlWrite, statusRead, statusWrite, signalRead, signalWrite)
		if err != nil {
			return nil, fmt.Errorf("revalidate locked anthropic-srt bridge: %w", err)
		}
		return nil, fmt.Errorf("anthropic-srt bridge identity drift at %q", l.bridgePath)
	}

	return &bridgeProcess{
		installation:   l.installation,
		bridgePath:     l.bridgePath,
		bridgeSHA256:   l.bridgeSHA256,
		cmd:            cmd,
		contract:       contract,
		termination:    spec.Termination,
		boundaryID:     boundaryID,
		cleanupMarked:  l.cleanupMarked,
		signalTree:     signalBridgeTree,
		snapshotTree:   snapshotBridgeTree,
		signalSnapshot: signalProcessSnapshot,
		controlRead:    controlRead,
		controlWrite:   controlWrite,
		statusRead:     statusRead,
		statusWrite:    statusWrite,
		signalRead:     signalRead,
		signalWrite:    signalWrite,
		statusReader:   bufio.NewReader(io.LimitReader(statusRead, statusOutputLimit+1)),
		releaseControl: releaseControl,
		waitDone:       make(chan struct{}),
	}, nil
}

type controlDirectoryGuard struct {
	mu     sync.Mutex
	path   string
	active int
	unlock func() error
}

func (g *controlDirectoryGuard) acquire() (func() error, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active == 0 {
		unlock, err := lockControlDirectory(g.path)
		if err != nil {
			return nil, fmt.Errorf("lock anthropic-srt control directory %q: %w", g.path, err)
		}
		g.unlock = unlock
	}
	g.active++
	var once sync.Once
	var releaseErr error
	return func() error {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.active--
			if g.active == 0 {
				releaseErr = g.unlock()
				g.unlock = nil
			}
		})
		return releaseErr
	}, nil
}

type bridgeProcess struct {
	installation   Installation
	bridgePath     string
	bridgeSHA256   string
	cmd            *exec.Cmd
	contract       bridgeLaunchContract
	termination    agent.TerminationPolicy
	boundaryID     string
	cleanupMarked  func(string, time.Duration) error
	signalTree     func(int, syscall.Signal) error
	snapshotTree   func(int) ([]processIdentity, error)
	signalSnapshot func([]processIdentity, syscall.Signal) error

	controlRead    *os.File
	controlWrite   *os.File
	statusRead     *os.File
	statusWrite    *os.File
	signalRead     *os.File
	signalWrite    *os.File
	statusReader   *bufio.Reader
	releaseControl func() error

	mu            sync.Mutex
	started       bool
	ready         bool
	stderrClaimed bool
	signalMu      sync.Mutex
	statusMu      sync.Mutex
	pipes         []io.Closer
	waitStarted   bool
	waitErr       error
	cleanupErr    error
	waitDone      chan struct{}
	finishOnce    sync.Once
	finishErr     error
}

func (p *bridgeProcess) StdinPipe() (io.WriteCloser, error) {
	pipe, err := p.cmd.StdinPipe()
	if err == nil {
		p.mu.Lock()
		p.pipes = append(p.pipes, pipe)
		p.mu.Unlock()
	}
	return pipe, err
}

func (p *bridgeProcess) StdoutPipe() (io.ReadCloser, error) {
	pipe, err := p.cmd.StdoutPipe()
	if err == nil {
		p.mu.Lock()
		p.pipes = append(p.pipes, pipe)
		p.mu.Unlock()
	}
	return pipe, err
}

func (p *bridgeProcess) StderrPipe() (io.ReadCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stderrClaimed {
		return nil, errors.New("anthropic-srt stderr is already configured")
	}
	pipe, err := p.cmd.StderrPipe()
	if err == nil {
		p.stderrClaimed = true
		p.pipes = append(p.pipes, pipe)
	}
	return pipe, err
}

func (p *bridgeProcess) SetStderr(writer io.Writer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return errors.New("anthropic-srt stderr must be configured before Start")
	}
	if p.stderrClaimed {
		return errors.New("anthropic-srt stderr is already configured")
	}
	p.cmd.Stderr = writer
	p.stderrClaimed = true
	return nil
}

func (p *bridgeProcess) Start(ctx context.Context) error {
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return errors.New("anthropic-srt process Start called more than once")
	}
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		p.closeControlFiles()
		return err
	}
	p.started = true
	p.mu.Unlock()

	if err := p.revalidateLaunchIdentity(); err != nil {
		p.closeControlFiles()
		return err
	}
	if err := p.cmd.Start(); err != nil {
		p.closeControlFiles()
		return fmt.Errorf("start anthropic-srt bridge: %w", err)
	}
	_ = p.controlRead.Close()
	_ = p.statusWrite.Close()
	_ = p.signalRead.Close()

	writeDone := make(chan error, 1)
	go func() {
		encoder := json.NewEncoder(p.controlWrite)
		err := encoder.Encode(p.contract)
		if closeErr := p.controlWrite.Close(); err == nil {
			err = closeErr
		}
		writeDone <- err
	}()

	statusDone := make(chan struct {
		status bridgeStatus
		err    error
	}, 1)
	go func() {
		status, err := p.readStatusFrame()
		statusDone <- struct {
			status bridgeStatus
			err    error
		}{status: status, err: err}
	}()

	select {
	case err := <-writeDone:
		if err != nil {
			_ = p.terminateUnready()
			return fmt.Errorf("write anthropic-srt launch contract: %w", err)
		}
		select {
		case result := <-statusDone:
			return p.acceptStatus(result.status, result.err)
		case <-ctx.Done():
			_ = p.terminateUnready()
			return fmt.Errorf("wait for anthropic-srt bridge readiness: %w", ctx.Err())
		}
	case result := <-statusDone:
		if result.err != nil {
			_ = p.terminateUnready()
			return fmt.Errorf("read anthropic-srt bridge readiness: %w", result.err)
		}
		if err := <-writeDone; err != nil {
			_ = p.terminateUnready()
			return fmt.Errorf("write anthropic-srt launch contract: %w", err)
		}
		return p.acceptStatus(result.status, nil)
	case <-ctx.Done():
		_ = p.terminateUnready()
		return fmt.Errorf("wait for anthropic-srt bridge readiness: %w", ctx.Err())
	}
}

func (p *bridgeProcess) revalidateLaunchIdentity() error {
	if err := p.installation.Revalidate(); err != nil {
		return fmt.Errorf("revalidate anthropic-srt immediately before launch: %w", err)
	}
	digest, err := hashFile(p.bridgePath)
	if err != nil {
		return fmt.Errorf("revalidate anthropic-srt bridge immediately before launch: %w", err)
	}
	if digest != p.bridgeSHA256 {
		return fmt.Errorf("anthropic-srt bridge identity drift at %q", p.bridgePath)
	}
	return nil
}

func (p *bridgeProcess) acceptStatus(status bridgeStatus, readErr error) error {
	if readErr != nil {
		_ = p.terminateUnready()
		return fmt.Errorf("read anthropic-srt bridge readiness: %w", readErr)
	}
	if !status.OK {
		_ = p.terminateUnready()
		return fmt.Errorf("anthropic-srt bridge initialization failed: %s", sanitizeBridgeError(status.Error))
	}
	if status.Type != "ready" {
		_ = p.terminateUnready()
		return fmt.Errorf("anthropic-srt bridge returned unexpected readiness frame %q", status.Type)
	}
	if status.PID <= 0 {
		_ = p.terminateUnready()
		return errors.New("anthropic-srt bridge returned invalid target pid")
	}
	p.mu.Lock()
	p.ready = true
	p.mu.Unlock()
	return nil
}

func (p *bridgeProcess) Wait() error {
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()
	if !started {
		return errors.New("anthropic-srt process Wait called before Start")
	}
	p.startWait()
	<-p.waitDone
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func (p *bridgeProcess) startWait() {
	p.mu.Lock()
	if p.waitStarted {
		p.mu.Unlock()
		return
	}
	p.waitStarted = true
	p.mu.Unlock()
	go func() {
		err := p.cmd.Wait()
		var cleanupErr error
		if p.cmd.Process != nil {
			cleanupErr = p.cleanupMarked(p.boundaryID, p.termination.WaitDelay)
			err = errors.Join(err, cleanupErr)
		}
		p.mu.Lock()
		p.waitErr = err
		p.cleanupErr = cleanupErr
		p.mu.Unlock()
		close(p.waitDone)
	}()
}

func (p *bridgeProcess) PID() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *bridgeProcess) Terminate(ctx context.Context) error {
	return p.terminate(ctx)
}

func (p *bridgeProcess) terminate(ctx context.Context) error {
	p.mu.Lock()
	started := p.started
	ready := p.ready
	bridgePID := 0
	if p.cmd.Process != nil {
		bridgePID = p.cmd.Process.Pid
	}
	p.mu.Unlock()
	if !started || bridgePID == 0 {
		return nil
	}
	p.startWait()
	select {
	case <-p.waitDone:
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.cleanupErr
	default:
	}

	if !ready {
		signalErr := p.signalTree(bridgePID, syscall.SIGKILL)
		waitErr := waitForDoneTimeout(p.waitDone, p.termination.WaitDelay)
		return errors.Join(signalErr, waitErr)
	}

	var cleanupErrors []error
	switch p.termination.Mode {
	case agent.TerminationImmediateTreeKill:
		if err := p.killReadyTree(bridgePID); err != nil {
			cleanupErrors = append(cleanupErrors, err)
		}
	case agent.TerminationGracefulThenTreeKill:
		gracefulDelivered := true
		gracefulSignalErr := p.signalTarget(syscall.SIGTERM)
		if gracefulSignalErr != nil {
			gracefulDelivered = false
		}
		if gracefulDelivered {
			grace := time.NewTimer(p.termination.GracePeriod)
			select {
			case <-p.waitDone:
				if !grace.Stop() {
					<-grace.C
				}
				return errors.Join(cleanupErrors...)
			case <-grace.C:
			case <-ctx.Done():
				if !grace.Stop() {
					select {
					case <-grace.C:
					default:
					}
				}
			}
		}
		killErr := p.killReadyTree(bridgePID)
		if killErr != nil {
			cleanupErrors = append(cleanupErrors, killErr)
		}
		if gracefulSignalErr != nil && !(killErr == nil && isSignalChannelClosed(gracefulSignalErr)) {
			cleanupErrors = append(cleanupErrors, gracefulSignalErr)
		}
	}

	if err := waitForDone(ctx, p.waitDone); err == nil {
		return errors.Join(cleanupErrors...)
	} else {
		cleanupErrors = append(cleanupErrors, err)
	}
	if err := p.signalTree(bridgePID, syscall.SIGKILL); err != nil {
		cleanupErrors = append(cleanupErrors, err)
	}
	if err := waitForDoneTimeout(p.waitDone, p.termination.WaitDelay); err != nil {
		cleanupErrors = append(cleanupErrors, err)
	}
	return errors.Join(cleanupErrors...)
}

func (p *bridgeProcess) killReadyTree(bridgePID int) error {
	// Snapshot before signaling the target leader. A detached descendant can
	// otherwise be reparented between the inner private-group KILL and the
	// daemon's later PPID walk.
	pids, snapshotErr := p.snapshotTree(bridgePID)
	targetErr := p.signalTarget(syscall.SIGKILL)
	// Kill the identity-checked pre-signal descendants immediately. The outer
	// bridge stays alive so SandboxManager can observe wrapper exit and remove
	// its sockets. Delaying signals to bare PIDs risks killing unrelated
	// processes after PID reuse.
	descendants := make([]processIdentity, 0, len(pids))
	for _, process := range pids {
		if process.PID != bridgePID {
			descendants = append(descendants, process)
		}
	}
	snapshotSignalErr := p.signalSnapshot(descendants, syscall.SIGKILL)
	// Give the bridge a bounded opportunity to observe target exit and run
	// SandboxManager cleanup. Killing the outer group immediately strands SRT
	// proxy sockets even though every process is gone.
	cleanupWindow := min(p.termination.WaitDelay, time.Second)
	cleanupTimer := time.NewTimer(cleanupWindow)
	cleanedNaturally := false
	select {
	case <-p.waitDone:
		cleanedNaturally = true
		if !cleanupTimer.Stop() {
			<-cleanupTimer.C
		}
	case <-cleanupTimer.C:
	}
	var treeErr error
	if !cleanedNaturally {
		treeErr = p.signalTree(bridgePID, syscall.SIGKILL)
	}
	// A real SRT wrapper may close the forwarded acknowledgement channel as
	// soon as SIGKILL takes effect. A successful pre-KILL host snapshot still
	// gives the daemon a complete cleanup set; only suppress those expected
	// channel-close diagnostics, not protocol errors.
	if snapshotErr == nil && isSignalChannelClosed(targetErr) {
		targetErr = nil
	}
	return errors.Join(snapshotErr, targetErr, snapshotSignalErr, treeErr)
}

func isSignalChannelClosed(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.EPIPE)
}

func (p *bridgeProcess) signalTarget(signal syscall.Signal) error {
	p.signalMu.Lock()
	defer p.signalMu.Unlock()
	if p.signalWrite == nil {
		return errors.New("anthropic-srt target signal channel is unavailable")
	}
	signalName := ""
	switch signal {
	case syscall.SIGINT:
		signalName = "SIGINT"
	case syscall.SIGTERM:
		signalName = "SIGTERM"
	case syscall.SIGKILL:
		signalName = "SIGKILL"
	default:
		return fmt.Errorf("unsupported anthropic-srt target signal %d", signal)
	}
	if _, err := fmt.Fprintf(p.signalWrite, "%s\n", signalName); err != nil {
		return fmt.Errorf("signal anthropic-srt target: %w", err)
	}
	ackDone := make(chan struct {
		status bridgeStatus
		err    error
	}, 1)
	go func() {
		status, err := p.readStatusFrame()
		ackDone <- struct {
			status bridgeStatus
			err    error
		}{status: status, err: err}
	}()
	select {
	case result := <-ackDone:
		if result.err != nil {
			return fmt.Errorf("read anthropic-srt target signal acknowledgement: %w", result.err)
		}
		if result.status.Type != "signal" || result.status.Signal != signalName {
			return fmt.Errorf("anthropic-srt target returned unexpected signal acknowledgement")
		}
	case <-time.After(p.termination.WaitDelay):
		return fmt.Errorf("timed out waiting for anthropic-srt target %s acknowledgement", signalName)
	}
	return nil
}

func (p *bridgeProcess) terminateUnready() error {
	p.mu.Lock()
	pid := 0
	if p.cmd.Process != nil {
		pid = p.cmd.Process.Pid
	}
	p.mu.Unlock()
	if pid <= 0 {
		return nil
	}
	p.startWait()
	signalErr := p.signalTree(pid, syscall.SIGKILL)
	select {
	case <-p.waitDone:
		return signalErr
	case <-time.After(p.termination.WaitDelay):
		return errors.Join(signalErr, errors.New("timed out reaping anthropic-srt bridge before readiness"))
	}
}

func (p *bridgeProcess) Finish() error {
	p.finishOnce.Do(func() {
		p.mu.Lock()
		started := p.started
		p.mu.Unlock()
		if !started {
			p.closeControlFiles()
			p.closeRuntimePipes()
			p.finishErr = p.releaseControlDirectory()
			return
		}
		deadline := p.termination.WaitDelay + p.termination.GracePeriod
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		if err := p.Terminate(ctx); err != nil {
			p.finishErr = err
		}
		p.closeControlFiles()
		p.closeRuntimePipes()
		if p.finishErr == nil {
			p.finishErr = p.releaseControlDirectory()
		}
	})
	return p.finishErr
}

func (p *bridgeProcess) releaseControlDirectory() error {
	if p.releaseControl == nil {
		return nil
	}
	return p.releaseControl()
}

func (p *bridgeProcess) closeRuntimePipes() {
	p.mu.Lock()
	pipes := append([]io.Closer(nil), p.pipes...)
	p.pipes = nil
	p.mu.Unlock()
	for _, pipe := range pipes {
		_ = pipe.Close()
	}
}

func (p *bridgeProcess) closeControlFiles() {
	closeFiles(p.controlRead, p.controlWrite, p.statusRead, p.statusWrite, p.signalRead, p.signalWrite)
}

func closeFiles(files ...*os.File) {
	for _, file := range files {
		if file != nil {
			_ = file.Close()
		}
	}
}

func (p *bridgeProcess) readStatusFrame() (bridgeStatus, error) {
	p.statusMu.Lock()
	defer p.statusMu.Unlock()
	line, err := p.statusReader.ReadBytes('\n')
	if err != nil {
		return bridgeStatus{}, err
	}
	if len(line) > statusOutputLimit {
		return bridgeStatus{}, errors.New("anthropic-srt bridge status exceeds 64 KiB")
	}
	var status bridgeStatus
	if err := json.Unmarshal(line, &status); err != nil {
		return bridgeStatus{}, err
	}
	return status, nil
}

func waitForDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func waitForDoneTimeout(done <-chan struct{}, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return errors.New("timed out reaping anthropic-srt process tree")
	}
}

func sanitizeBridgeEnvironment(env []string) []string {
	clean := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || strings.HasPrefix(name, "MULTICA_SRT_") || name == "SRT_DEBUG" {
			continue
		}
		clean = append(clean, entry)
	}
	return clean
}

func boundaryProcessEnvironment(env []string, boundaryID string) []string {
	return mergeBridgeEnvironment(
		sanitizeBridgeEnvironment(env),
		map[string]string{processBoundaryEnvironment: boundaryID},
	)
}

func trustedBridgeEnvironment(daemonEnvironment []string, daemonPath string, policyEnvironment map[string]string, boundaryID string) []string {
	overrides := map[string]string{
		"PATH":                     daemonPath,
		processBoundaryEnvironment: boundaryID,
	}
	for _, name := range []string{"HOME", "TMPDIR", "CLAUDE_CODE_TMPDIR"} {
		if value, ok := policyEnvironment[name]; ok {
			overrides[name] = value
		}
	}
	return mergeBridgeEnvironment(sanitizeBridgeEnvironment(daemonEnvironment), overrides)
}

func mergeBridgeEnvironment(base []string, overrides map[string]string, remove ...string) []string {
	dropped := make(map[string]struct{}, len(remove)+len(overrides))
	for name := range overrides {
		dropped[name] = struct{}{}
	}
	for _, name := range remove {
		dropped[name] = struct{}{}
	}
	result := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		if _, drop := dropped[name]; drop {
			continue
		}
		result = append(result, entry)
	}
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		result = append(result, name+"="+overrides[name])
	}
	return result
}

func cloneEnvironmentMap(environment map[string]string) map[string]string {
	if environment == nil {
		return nil
	}
	clone := make(map[string]string, len(environment))
	for name, value := range environment {
		clone[name] = value
	}
	return clone
}

func newProcessBoundaryID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("create anthropic-srt process boundary identity: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

func sanitizeBridgeError(message string) string {
	message = strings.TrimSpace(message)
	if len(message) > 4096 {
		message = message[:4096]
	}
	if message == "" {
		return "unknown initialization error"
	}
	return message
}

func canonicalDirectory(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("resolved path is not a directory")
	}
	return filepath.Clean(real), nil
}

func materializeBridge(controlDir string) (path, digest string, err error) {
	path = filepath.Join(controlDir, bridgeFilename)
	want := sha256.Sum256(embeddedBridge)
	wantDigest := hex.EncodeToString(want[:])
	if data, readErr := os.ReadFile(path); readErr == nil {
		got := sha256.Sum256(data)
		if hex.EncodeToString(got[:]) != wantDigest {
			return "", "", fmt.Errorf("anthropic-srt bridge at %q has unexpected contents", path)
		}
		if chmodErr := os.Chmod(path, 0o444); chmodErr != nil {
			return "", "", chmodErr
		}
		return path, wantDigest, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return "", "", readErr
	}

	temp, err := os.CreateTemp(controlDir, ".bridge-*.mjs")
	if err != nil {
		return "", "", fmt.Errorf("create anthropic-srt bridge in %q: %w", controlDir, err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if _, err := temp.Write(embeddedBridge); err != nil {
		_ = temp.Close()
		return "", "", err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return "", "", err
	}
	if err := temp.Chmod(0o444); err != nil {
		_ = temp.Close()
		return "", "", err
	}
	if err := temp.Close(); err != nil {
		return "", "", err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return "", "", err
	}
	return path, wantDigest, nil
}
