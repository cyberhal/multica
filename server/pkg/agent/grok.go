package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// grokBlockedArgs are flags/subcommands hardcoded by the daemon that must not
// be overridden by user-configured custom_args. `agent` + `stdio` select the
// ACP transport; `--always-approve` is daemon-owned so headless Multica runs
// do not block on interactive permission prompts. Switching into
// headless/serve/leader/print modes would break the daemon↔grok ACP contract.
// Model / thinking are managed via session/set_model and --effort.
var grokBlockedArgs = map[string]blockedArgMode{
	"agent":                    blockedStandalone,
	"stdio":                    blockedStandalone,
	"headless":                 blockedStandalone,
	"serve":                    blockedStandalone,
	"leader":                   blockedStandalone,
	"--always-approve":         blockedStandalone,
	"--yolo":                   blockedStandalone,
	"--no-auto-update":         blockedStandalone,
	"--no-alt-screen":          blockedStandalone,
	"-p":                       blockedStandalone,
	"--print":                  blockedStandalone,
	"--single":                 blockedWithValue,
	"--output-format":          blockedWithValue,
	"--permission-mode":        blockedWithValue,
	"-m":                       blockedWithValue,
	"--model":                  blockedWithValue,
	"--reasoning-effort":       blockedWithValue,
	"--effort":                 blockedWithValue,
	"-r":                       blockedWithValue,
	"--resume":                 blockedWithValue,
	"-c":                       blockedStandalone,
	"--continue":               blockedStandalone,
	"-s":                       blockedWithValue,
	"--session-id":             blockedWithValue,
	"--system-prompt-override": blockedWithValue,
	"--cwd":                    blockedWithValue,
	"-w":                       blockedOptionalValue,
	"--worktree":               blockedOptionalValue,
	"--ref":                    blockedWithValue,
	"--fork-session":           blockedStandalone,
}

// grokBackend implements Backend by spawning
// `grok --no-auto-update agent --always-approve [--effort <level>] stdio`
// and communicating via the standard ACP (Agent Client Protocol) JSON-RPC 2.0
// transport over stdin/stdout.
//
// This targets xAI's Grok Build CLI (the `grok` binary). Grok Build exposes
// ACP via `grok agent stdio` (flags such as --always-approve and
// --effort belong on the `agent` command, before the transport
// subcommand). We reuse hermesClient (same as traecli/kimi/kiro/qoder) with
// provider-specific launch args and tool-name normalization.
//
// Capability notes: we attempt session/load on resume and session/set_model
// when a model is requested; if a particular Grok Build version lacks those
// methods, the run fails with a clear error rather than silently continuing
// on the wrong session/model. Real initialize (0.2.x) advertises
// loadSession:true and mcpCapabilities {http, …}.
type grokBackend struct {
	cfg Config
}

var (
	grokReaderDrainGrace      = 2 * time.Second
	grokNotificationQuietTime = 250 * time.Millisecond
)

// grokMessageStream serializes sends and the final close so a late stdout
// reader cannot send on a closed channel. Mirrors traecli/qoder.
type grokMessageStream struct {
	ch     chan Message
	mu     sync.Mutex
	closed bool
}

func newGrokMessageStream(size int) *grokMessageStream {
	return &grokMessageStream{ch: make(chan Message, size)}
}

func (s *grokMessageStream) send(msg Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	trySend(s.ch, msg)
}

func (s *grokMessageStream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	close(s.ch)
}

func (b *grokBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (session *Session, retErr error) {
	externalSandbox := b.cfg.GrokRuntimePolicy.externalSRT()
	if err := b.cfg.GrokRuntimePolicy.validate(b.cfg); err != nil {
		return nil, grokRuntimeBoundaryError(externalSandbox, GrokExternalSRTStagePolicyValidation, err)
	}
	execPath := b.cfg.ExecutablePath
	if execPath == "" {
		execPath = "grok"
	}
	resolvedExecPath, err := exec.LookPath(execPath)
	if err != nil {
		return nil, grokRuntimeBoundaryError(externalSandbox, "executable lookup", fmt.Errorf("grok executable not found at %q: %w", execPath, err))
	}
	if externalSandbox {
		resolvedExecPath = b.cfg.GrokRuntimePolicy.executablePath
	}

	// Translate the agent's mcp_config (Claude-style object of objects) into
	// the array shape ACP session/new and session/load expect. Fail closed on
	// malformed JSON so the launch surfaces the real error instead of silently
	// dropping every MCP server.
	mcpLogger := b.cfg.Logger
	if externalSandbox {
		// MCP names and parse details are task configuration. Keep them out of
		// daemon logs when the provider is behind the external SRT boundary.
		mcpLogger = nil
	}
	mcpServers, err := buildACPMcpServers(opts.McpConfig, mcpLogger)
	if err != nil {
		return nil, grokRuntimeBoundaryError(externalSandbox, "MCP configuration", fmt.Errorf("grok: invalid mcp_config: %w", err))
	}

	timeout := opts.Timeout
	runCtx, cancel := runContext(ctx, timeout)

	// Flags on `grok agent` come before the transport subcommand (`stdio`).
	// Thinking is a process-level flag on the agent command; model is set
	// after session create via session/set_model (ACP).
	//
	// `--no-auto-update` is a *global* flag (before the `agent` subcommand):
	// xAI recommends it for headless/ACP/CI runs so a background update check
	// never interferes with an unattended daemon task. It is daemon-owned
	// (grokBlockedArgs) so user custom_args cannot double it or strip it.
	grokArgs := []string{"--no-auto-update"}
	if externalSandbox {
		if err := validateGrokSRTArgs(opts.ExtraArgs, opts.CustomArgs); err != nil {
			cancel()
			return nil, err
		}
		grokArgs = append(grokArgs, "--sandbox", "off")
	}
	grokArgs = append(grokArgs, "agent", "--always-approve")
	if externalSandbox {
		grokArgs = append(grokArgs, "--no-leader")
	}
	if opts.ThinkingLevel != "" {
		grokArgs = append(grokArgs, "--effort", opts.ThinkingLevel)
	}
	if externalSandbox {
		grokArgs = append(grokArgs, filterCustomArgs(opts.ExtraArgs, nil, b.cfg.Logger)...)
	}
	grokArgs = append(grokArgs, filterCustomArgs(opts.CustomArgs, grokBlockedArgs, b.cfg.Logger)...)
	grokArgs = append(grokArgs, "stdio")

	if externalSandbox {
		b.cfg.Logger.Info("agent command", "provider", "grok", "external_sandbox", true)
	} else {
		b.cfg.Logger.Info("agent command", "exec", execPath, "args", grokArgs)
	}
	childEnv := buildEnv(b.cfg.Env)
	if externalSandbox {
		childEnv = layerGrokSRTEnv(childEnv, b.cfg.GrokRuntimePolicy)
	}
	process, err := b.cfg.RuntimeProcessLauncher.resolve().Prepare(runCtx, RuntimeProcessSpec{
		Executable:         resolvedExecPath,
		ExecutableIdentity: b.cfg.GrokRuntimePolicy.runtimeExecutableIdentity(),
		Args:               grokArgs,
		Dir:                opts.Cwd,
		Env:                childEnv,
		Termination: TerminationPolicy{
			Mode:      TerminationImmediateTreeKill,
			WaitDelay: 10 * time.Second,
		},
	})
	if err != nil {
		cancel()
		return nil, grokRuntimeBoundaryError(externalSandbox, "process preparation", fmt.Errorf("prepare grok runtime: %w", err))
	}
	processCleanup := newRuntimeProcessCleanup("grok", process)
	processOwned := true
	defer func() {
		if processOwned {
			if cleanupErr := processCleanup.Finish(); cleanupErr != nil {
				if externalSandbox {
					retErr = grokRuntimeBoundaryError(true, "process cleanup", cleanupErr)
				} else {
					retErr = errors.Join(retErr, fmt.Errorf("grok runtime cleanup failed: %w", cleanupErr))
				}
			}
		}
	}()

	stdout, err := process.StdoutPipe()
	if err != nil {
		cancel()
		return nil, grokRuntimeBoundaryError(externalSandbox, "stdout setup", fmt.Errorf("grok stdout pipe: %w", err))
	}
	stdin, err := process.StdinPipe()
	if err != nil {
		cancel()
		return nil, grokRuntimeBoundaryError(externalSandbox, "stdin setup", fmt.Errorf("grok stdin pipe: %w", err))
	}
	// StderrPipe + an explicit copier give us a join point (`stderrDone`) that
	// fires before the failure-promotion decision; see hermes.go for why the
	// io.MultiWriter form races with stopReason=end_turn under load.
	providerErr := newACPProviderErrorSniffer("grok")
	stderr, err := process.StderrPipe()
	if err != nil {
		cancel()
		return nil, grokRuntimeBoundaryError(externalSandbox, "stderr setup", fmt.Errorf("grok stderr pipe: %w", err))
	}

	if err := process.Start(runCtx); err != nil {
		cancel()
		return nil, grokRuntimeBoundaryError(externalSandbox, "process start", fmt.Errorf("start grok: %w", err))
	}
	if opts.OnRuntimeReady != nil {
		if err := opts.OnRuntimeReady(); err != nil {
			cancel()
			return nil, grokRuntimeBoundaryError(externalSandbox, "runtime readiness", fmt.Errorf("grok runtime readiness callback: %w", err))
		}
	}

	stderrSink := newACPProviderStderrSink(b.cfg.Logger, "[grok:stderr] ", providerErr, externalSandbox)
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(stderrSink, stderr)
	}()

	pid := process.PID()
	if externalSandbox {
		b.cfg.Logger.Info("grok acp started", "pid", pid, "external_sandbox", true)
	} else {
		b.cfg.Logger.Info("grok acp started", "pid", pid, "cwd", opts.Cwd)
	}
	processOwned = false

	msgStream := newGrokMessageStream(256)
	resCh := make(chan Result, 1)
	sendResult := func(result Result) {
		originalError := result.Error
		result = processCleanup.Apply(result)
		if externalSandbox && result.Error != originalError {
			result.Error = appendGrokRuntimeFailure(originalError, "process cleanup")
		}
		resCh <- result
	}

	// Grok streams interim narration and the final answer as the same
	// agent_message_chunk type; the tracker keeps only the post-tool-call block
	// for Result.Output while retaining the full text for error detection.
	var deliverable acpDeliverableTracker
	var streamingCurrentTurn atomic.Bool

	promptDone := make(chan hermesPromptResult, 1)
	activity := make(chan struct{}, 1)

	c := &hermesClient{
		cfg:                          b.cfg,
		stdin:                        stdin,
		pending:                      make(map[int]*pendingRPC),
		pendingTools:                 make(map[string]*pendingToolCall),
		suppressUntrustedDiagnostics: externalSandbox,
		acceptNotification: func(string) bool {
			return streamingCurrentTurn.Load()
		},
		onActivity: func() {
			select {
			case activity <- struct{}{}:
			default:
			}
		},
		onMessage: func(msg Message) {
			if !streamingCurrentTurn.Load() {
				return
			}
			if msg.Type == MessageToolUse {
				// Re-normalise capitalised titles ("Read file: …") the same way
				// kimi/traecli do so the UI sees consistent snake_case names.
				msg.Tool = kimiToolNameFromTitle(msg.Tool)
			}
			deliverable.observe(msg)
			msgStream.send(msg)
		},
		onPromptDone: func(result hermesPromptResult) {
			if !streamingCurrentTurn.Load() {
				return
			}
			select {
			case promptDone <- result:
			default:
			}
		},
	}

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			c.handleLine(line)
		}
		c.closeAllPending(fmt.Errorf("grok process exited"))
	}()

	go func() {
		defer cancel()
		defer msgStream.close()
		defer close(resCh)
		defer func() {
			_ = stdin.Close()
			_ = processCleanup.Finish()
		}()

		startTime := time.Now()
		finalStatus := "completed"
		var finalError string
		var sessionID string
		// Set when the ACP runtime refuses the session we asked to
		// resume. Only that is curable by starting a fresh session, so
		// handshake/network failures below must leave it false.
		var resumeRejected bool
		effectiveModel := strings.TrimSpace(opts.Model)

		initResult, err := c.request(runCtx, "initialize", map[string]any{
			"protocolVersion": 1,
			"clientInfo": map[string]any{
				"name":    "multica-agent-sdk",
				"version": "0.2.0",
			},
			"clientCapabilities": map[string]any{},
		})
		if err != nil {
			finalStatus, finalError = classifyACPSetupFailure("grok", timeout, runCtx.Err(), err, grokRuntimeFailureMessage(externalSandbox, "ACP initialize", fmt.Sprintf("grok initialize failed: %v", err)))
			sendResult(Result{Status: finalStatus, Error: finalError, DurationMs: time.Since(startTime).Milliseconds()})
			return
		}
		if err := b.cfg.GrokRuntimePolicy.verifyInitialize(initResult); err != nil {
			finalStatus = "failed"
			finalError = grokRuntimeFailureMessage(externalSandbox, "ACP capability verification", fmt.Sprintf("grok SRT capability verification failed: %v", err))
			sendResult(Result{Status: finalStatus, Error: finalError, DurationMs: time.Since(startTime).Milliseconds()})
			return
		}

		// Drop MCP entries whose remote transport the runtime didn't advertise.
		// See hermes.go for why sending an unsupported transport tanks session/new.
		mcpServers = filterACPMcpServersByCapability(mcpServers, extractACPMcpCapabilities(initResult), "grok", mcpLogger)

		cwd := opts.Cwd
		if cwd == "" {
			cwd = "."
		}

		sessionOperation := acpSessionOperation{
			method: "session/new",
			params: map[string]any{
				"cwd":        cwd,
				"mcpServers": mcpServers,
			},
		}
		if opts.ResumeSessionID != "" {
			sessionOperation = acpSessionOperation{
				method: "session/load",
				params: map[string]any{
					"cwd":        cwd,
					"sessionId":  opts.ResumeSessionID,
					"mcpServers": mcpServers,
				},
			}
		}
		sessionResult, err := setupGrokACPSession(
			runCtx,
			func(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
				return c.request(ctx, method, params)
			},
			sessionOperation,
			initResult,
			childEnv,
		)
		if err != nil {
			finalStatus, finalError = classifyACPSetupFailure("grok", timeout, runCtx.Err(), err, grokSessionSetupFailureMessage(externalSandbox, err))
			sendResult(Result{Status: finalStatus, Error: finalError, DurationMs: time.Since(startTime).Milliseconds()})
			return
		}

		if opts.ResumeSessionID != "" {
			var changed bool
			sessionID, changed = resolveResumedSessionID(opts.ResumeSessionID, sessionResult)
			if changed {
				if externalSandbox {
					b.cfg.Logger.Warn("agent returned a different session id on resume — original was likely lost; continuing with the new id", "backend", "grok", "external_sandbox", true)
				} else {
					b.cfg.Logger.Warn("agent returned a different session id on resume — original was likely lost; continuing with the new id",
						"backend", "grok",
						"requested", opts.ResumeSessionID,
						"actual", sessionID,
					)
				}
			}
			if effectiveModel == "" {
				effectiveModel = extractACPCurrentModelID(sessionResult)
			}
		} else {
			sessionID = extractACPSessionID(sessionResult)
			if sessionID == "" {
				finalStatus = "failed"
				finalError = "grok session/new returned no session ID"
				sendResult(Result{Status: finalStatus, Error: finalError, DurationMs: time.Since(startTime).Milliseconds()})
				return
			}
			if effectiveModel == "" {
				effectiveModel = extractACPCurrentModelID(sessionResult)
			}
		}

		c.sessionID = sessionID
		// Early session pin so a cancelled run still preserves resume pointer.
		msgStream.send(Message{Type: MessageStatus, Status: "running", SessionID: sessionID})
		if externalSandbox {
			b.cfg.Logger.Info("grok session created", "external_sandbox", true)
		} else {
			b.cfg.Logger.Info("grok session created", "session_id", sessionID)
		}

		if opts.Model != "" {
			if _, err := c.request(runCtx, "session/set_model", map[string]any{
				"sessionId": sessionID,
				"modelId":   opts.Model,
			}); err != nil {
				if externalSandbox {
					b.cfg.Logger.Warn("grok set_session_model failed", "failure_stage", "ACP set_model", "failure_class", "external_srt_protocol")
				} else {
					b.cfg.Logger.Warn("grok set_session_model failed", "error", err, "requested_model", opts.Model)
				}
				finalStatus, finalError = classifyACPSetupFailure("grok", timeout, runCtx.Err(), err, grokRuntimeFailureMessage(externalSandbox, "ACP set_model", fmt.Sprintf("grok could not switch to model %q: %v", opts.Model, err)))
				if opts.ResumeSessionID != "" && isACPSessionNotFound(err) {
					if externalSandbox {
						b.cfg.Logger.Warn("resumed session not found at set_model time; clearing session id so the daemon retries fresh", "backend", "grok", "external_sandbox", true)
					} else {
						b.cfg.Logger.Warn("resumed session not found at set_model time; clearing session id so the daemon retries fresh",
							"backend", "grok",
							"session_id", sessionID,
						)
					}
					sessionID = ""
					resumeRejected = true
				}
				sendResult(Result{
					Status:         finalStatus,
					Error:          finalError,
					DurationMs:     time.Since(startTime).Milliseconds(),
					SessionID:      sessionID,
					ResumeRejected: resumeRejected,
				})
				return
			}
			if externalSandbox {
				b.cfg.Logger.Info("grok session model set", "external_sandbox", true)
			} else {
				b.cfg.Logger.Info("grok session model set", "model", opts.Model)
			}
		}

		userText := prompt
		if opts.SystemPrompt != "" {
			// Grok also reads AGENTS.md from cwd; inline system prompt covers
			// Multica runtime brief delivery when file injection is not enough.
			userText = opts.SystemPrompt + "\n\n---\n\n" + prompt
		}

		streamingCurrentTurn.Store(true)
		_, err = c.request(runCtx, "session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt": []map[string]any{
				{"type": "text", "text": userText},
			},
		})
		if err != nil {
			if runCtx.Err() == context.DeadlineExceeded {
				finalStatus = "timeout"
				finalError = fmt.Sprintf("grok timed out after %s", timeout)
			} else if runCtx.Err() == context.Canceled {
				finalStatus = "aborted"
				finalError = "execution cancelled"
			} else {
				finalStatus = "failed"
				finalError = grokRuntimeFailureMessage(externalSandbox, "ACP prompt", fmt.Sprintf("grok session/prompt failed: %v", err))
				if opts.ResumeSessionID != "" && isACPSessionNotFound(err) {
					if externalSandbox {
						b.cfg.Logger.Warn("resumed session not found at prompt time; clearing session id so the daemon retries fresh", "backend", "grok", "external_sandbox", true)
					} else {
						b.cfg.Logger.Warn("resumed session not found at prompt time; clearing session id so the daemon retries fresh",
							"backend", "grok",
							"session_id", sessionID,
						)
					}
					sessionID = ""
					resumeRejected = true
				}
			}
		} else {
			select {
			case pr := <-promptDone:
				if pr.stopReason == "cancelled" {
					finalStatus = "aborted"
					finalError = "grok cancelled the prompt"
				}
				// `session/load` carries no model id (only `session/new`
				// does), so a resumed session with no configured model would
				// otherwise bucket its whole spend under "unknown" — which
				// prices at $0 because no pricing row matches. The turn's
				// own `_meta.modelId` is authoritative; use it.
				if effectiveModel == "" {
					effectiveModel = pr.modelID
				}
				c.usageMu.Lock()
				c.usage.InputTokens += pr.usage.InputTokens
				c.usage.OutputTokens += pr.usage.OutputTokens
				c.usage.CacheReadTokens += pr.usage.CacheReadTokens
				// xAI prices the turn itself and reports the result here.
				// Carrying it through is the only way the ≥200K long-context
				// surcharge reaches the bill — token counts alone cannot
				// reconstruct which tier a request hit.
				c.usage.CostUSDTicks += pr.usage.CostUSDTicks
				c.usageMu.Unlock()
			default:
			}
			waitForGrokNotificationQuiescence(runCtx, activity, readerDone)
		}

		duration := time.Since(startTime)
		b.cfg.Logger.Info("grok finished", "pid", pid, "status", finalStatus, "duration", duration.Round(time.Millisecond).String())

		stdin.Close()
		cancel()
		terminateCtx, terminateCancel := context.WithTimeout(context.Background(), 10*time.Second)
		processCleanup.Record("terminate", process.Terminate(terminateCtx))
		terminateCancel()
		if waitErr := process.Wait(); waitErr != nil {
			if externalSandbox {
				b.cfg.Logger.Debug("grok runtime leader exited during cleanup", "failure_stage", "process wait", "failure_class", "external_srt_process")
			} else {
				b.cfg.Logger.Debug("grok runtime leader exited during cleanup", "error", waitErr)
			}
		}

		// Grok ACP may keep the process — and the stdout/stderr pipes — open
		// briefly after session/prompt returns. Bound the drain.
		drainCtx, drainCancel := context.WithTimeout(context.Background(), grokReaderDrainGrace)
		select {
		case <-readerDone:
		case <-drainCtx.Done():
		}
		select {
		case <-stderrDone:
		case <-drainCtx.Done():
		}
		drainCancel()
		streamingCurrentTurn.Store(false)

		finalOutput, providerErrorOutput := deliverable.result()

		// Promote completed→failed when stderr or the agent text stream show a
		// terminal upstream-LLM failure (auth / rate-limit / HTTP 4xx). It reads
		// the full text stream, not the deliverable, so a give-up turn that
		// lands before a tool call stays visible.
		if externalSandbox {
			finalStatus, finalError = promoteACPResultOnProviderErrorSuppressed(finalStatus, finalError, providerErrorOutput, providerErr)
		} else {
			finalStatus, finalError = promoteACPResultOnProviderError(finalStatus, finalError, providerErrorOutput, providerErr)
		}

		c.usageMu.Lock()
		u := c.usage
		c.usageMu.Unlock()

		var usageMap map[string]TokenUsage
		if u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheReadTokens > 0 || u.CacheWriteTokens > 0 {
			model := effectiveModel
			if model == "" {
				model = "unknown"
			}
			usageMap = map[string]TokenUsage{model: u}
		}

		sendResult(Result{
			Status:         finalStatus,
			Output:         finalOutput,
			Error:          finalError,
			DurationMs:     duration.Milliseconds(),
			SessionID:      sessionID,
			ResumeRejected: resumeRejected,
			Usage:          usageMap,
		})
	}()

	return &Session{Messages: msgStream.ch, Result: resCh}, nil
}

// grokRuntimeFailureMessage is the one disclosure boundary for provider- and
// process-controlled failures produced by an externally sandboxed Grok child.
// Stage names are daemon-owned; raw errors remain available only for local
// classification and are never copied into Result.Error or daemon logs.
func grokRuntimeFailureMessage(externalSandbox bool, stage, legacyMessage string) string {
	if !externalSandbox {
		return legacyMessage
	}
	return grokExternalSRTFailureMessage(stage)
}

func grokRuntimeBoundaryError(externalSandbox bool, stage string, legacyError error) error {
	if !externalSandbox {
		return legacyError
	}
	return SanitizeGrokExternalSRTError(stage, legacyError)
}

func grokSessionSetupFailureMessage(externalSandbox bool, setupError error) string {
	if !externalSandbox {
		return fmt.Sprintf("grok session setup failed: %v", setupError)
	}
	var safeError *acpSessionSetupError
	if errors.As(setupError, &safeError) {
		return "grok external SRT " + safeError.Error()
	}
	return grokRuntimeFailureMessage(true, "ACP session setup", "")
}

func appendGrokRuntimeFailure(existing, stage string) string {
	diagnostic := grokRuntimeFailureMessage(true, stage, "")
	if strings.TrimSpace(existing) == "" {
		return diagnostic
	}
	return existing + "; " + diagnostic
}

// waitForGrokNotificationQuiescence gives the ACP stdout reader a bounded
// chance to consume notifications that Grok may emit just after the
// session/prompt response. Without this window, cancelling the process at the
// response boundary can truncate the final text or usage update.
func waitForGrokNotificationQuiescence(ctx context.Context, activity <-chan struct{}, readerDone <-chan struct{}) {
	quiet := time.NewTimer(grokNotificationQuietTime)
	defer quiet.Stop()
	hard := time.NewTimer(grokReaderDrainGrace)
	defer hard.Stop()

	for {
		select {
		case <-activity:
			if !quiet.Stop() {
				select {
				case <-quiet.C:
				default:
				}
			}
			quiet.Reset(grokNotificationQuietTime)
		case <-quiet.C:
			return
		case <-readerDone:
			return
		case <-hard.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// envHasNonEmpty reports whether an `os/exec`-style env slice
// ("KEY=value" entries) contains key with a non-empty value. Later entries
// win (matching how the OS resolves duplicate keys), so we scan from the end.
func envHasNonEmpty(env []string, key string) bool {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return strings.TrimSpace(env[i][len(prefix):]) != ""
		}
	}
	return false
}
