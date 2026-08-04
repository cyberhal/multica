# Slice 03 — Runtime process launcher seam

**Status:** implemented; directed acceptance fixes complete

**Depends on:** Slice 00 process vocabulary; can proceed in parallel with Slices 01, 02 and 04

**Unlocks:** one SRT insertion point for Slices 05–09.

## Contract unlocked

Codex, Claude, Kimi and Grok task executions no longer construct their runtime process directly. They all consume one typed `agent.RuntimeProcessLauncher`, while version/model/capability probes remain explicitly outside the task sandbox contract.

This slice uses the direct launcher only, so command/protocol/result behavior remains unchanged. Cancellation is intentionally normalized to kill the whole task runtime tree for all four providers; this closes the orphan gap exposed by introducing a common lifecycle owner rather than preserving leader-only cleanup for Kimi/Grok.

## API seam and ownership

Complete the Slice 00 interface with two implementations:

- `DirectRuntimeProcessLauncher`: builds the current direct process and owns platform process-group setup, readiness-at-start, wait, termination and finish.
- injectable test launcher: captures `RuntimeProcessSpec` and returns a fake process without resolving ambient CLIs.

`agent.Config` receives one non-nil launcher (daemon supplies direct or SRT); constructors default to direct only for explicit legacy callers/tests. A selected-but-missing launcher is an error, not nil-means-direct. The daemon's SRT branch must therefore be able to fail closed by construction.

The provider continues to own:

- stdin/stdout/stderr pipes and protocol parsing;
- model/session request construction;
- inactivity/absolute timeouts;
- when to request termination and which typed `TerminationPolicy` it requests.

The `RuntimeProcess` alone owns process-tree signal delivery, escalation, readiness and final helper cleanup. It exposes pipe/writer/start/wait/PID operations but not raw `*exec.Cmd`. Remove backend-local duplicate `configureProcessGroup` / `terminateProcessTree` ownership once each consumer migrates; do not retain two signal paths “for safety.” Provider-specific grace/WaitDelay/immediate-kill semantics are data in `TerminationPolicy`, not custom signal code.

## Locked migration scope

Migrate only the task runtime spawn currently in:

- `server/pkg/agent/codex.go`
- `server/pkg/agent/claude.go`
- `server/pkg/agent/kimi.go`
- `server/pkg/agent/grok.go`

Do not wrap CLI version checks, model catalogs, capability probes, daemon helper processes or daemon-executed MCP/remote tools. Comments and tests must state this boundary.

No backend may import `server/pkg/sandbox/srt`, mention SRT config keys or prepend a wrapper argv. It emits only `RuntimeProcessSpec{Executable, Args, Dir, Env}`.

## Runnable artifact

```bash
cd server
go test ./pkg/agent -run 'RuntimeProcess|Launcher|Cancel|Cleanup|Deadlock' -count=1
go test ./pkg/agent -count=1
```

Each of the four fake runtimes runs once through the direct launcher and once through the capturing identity launcher.

## Verification gates

- Exact executable, argv ordering, cwd and final environment match pre-slice behavior for all four providers.
- Wrapper/prepare errors return before any target starts and surface as task errors.
- stdin EOF, stdout JSON/ACP framing, `StderrPipe` and `SetStderr` use cases, PID logging, exit status and usage/session parsing remain unchanged.
- Graceful cancel, TERM-ignoring child, detached grandchild, escalation and WaitDelay regressions pass for each relevant backend.
- A process never receives both backend-local group termination and launcher termination; no provider obtains raw `*exec.Cmd`.
- Direct launcher preserves legacy command/security selection and does not add SRT env/control names; cancellation leaves no descendants for any of the four providers.
- Selected policy is not inferred from executable name or args.
- Tests use fake executable paths and cannot resolve an installed agent CLI by accident.

## Provisional review tier

**High.** Concrete risk: the four backends currently have different streaming and cancellation lifecycles. A superficial `exec.Cmd` wrapper can deadlock protocol pipes or report the bridge dead while descendants survive.

## Decisions delegated to the implementer

- Whether the shared types live in `agent/process.go` or a similarly named file.
- Small adapter helpers for existing backend tests.
- Exact method names if the same ownership and lifecycle shape is preserved.

No discretion is delegated over the one-launcher rule, nil/fallback behavior, probe exclusion or cancellation ownership.

## Must stay green

- All existing Codex/Claude/Kimi/Grok protocol, cancel, cleanup, deadlock and timeout tests.
- Behavior of out-of-scope providers.
- Slice 00 transport contract.

## Feedback that changes this slice

A request to sandbox version/model probes or daemon-owned tools changes the trust boundary and requires a separate slice. A process-lifecycle test showing the proposed shared owner cannot preserve a backend's semantics requires reslicing the lifecycle interface, not restoring backend-specific SRT wrappers.

## Implementation record

The shared launcher is now the sole task-process lifecycle owner for the four provider runtimes in scope. Legacy callers use the direct launcher through the zero-value compatibility selection; an explicit selection is fail-closed even if its construction error is ignored. Executable lookup is resolved before the provider environment is handed to the launcher, so target `PATH` overrides cannot change which binary the daemon selected and the SRT bridge always receives a concrete path.

Provider protocol ownership did not move: the backends still construct requests, attach pipes, parse streams and choose termination policy. Direct execution and the SRT bridge both preserve cleanup outcome through `Finish`, allowing Codex retry safety to depend on launcher-owned process-tree cleanup without exposing `exec.Cmd`.

Focused lifecycle tests, a clean complete `pkg/agent` run, and the SRT bridge suite pass. The complete agent suite required its existing home-directory access because a Pi fixture writes under `~/.multica/pi-sessions`. A later loaded full-suite rerun hit two Codex timeout/reap timing failures; both passed together on immediate targeted rerun, so the handoff records them as load-sensitive rather than looping the suite. The required external Codex review session was unavailable: the approval boundary rejected sending the uncommitted diff to the authenticated external service. A fresh internal independent review remains the acceptance gate.

The directed acceptance follow-up made lifecycle failure part of the protocol
outcome rather than deferred best-effort cleanup. All four providers now finish
the selected launcher before publishing `Result`; setup failures join `Finish`
errors into the returned error, and Kimi/Grok explicitly complete
`Terminate`/`Wait`/`Finish`. Codex records forced-termination errors and clears
its retry-safety evidence whenever cleanup is not positively confirmed. Fake
selected launchers now cover successful Claude stream-json, Codex app-server,
Kimi ACP and Grok ACP exchanges as well as normal, early-protocol and forced
cleanup failures.

Direct execution now owns a platform-stable descendant identity. On Unix a
readiness-confirmed marker leads the process group and ignores graceful TERM;
the runtime joins that group, final cleanup actively SIGKILL-scrubs it while
the marker remains unreaped, then reaps the marker. This removes the unsafe
post-leader-reap signal to a reusable numeric PGID. The accepted residual risk
is the extremely narrow descendant fork race around the active scrub passes;
the marker keeps the PGID reserved throughout those passes. On Windows the
leader starts suspended, is assigned to a `KILL_ON_JOB_CLOSE` Job Object, and
is resumed only after assignment. Cleanup calls `TerminateJobObject`, polls
Job accounting until `ActiveProcesses == 0`, and only then closes the handle;
missing Job ownership, assignment, resume or positive cleanup evidence fails
closed. The existing hidden-console flags remain intact.

The follow-up passed the focused lifecycle command, complete `pkg/agent`, race
coverage for lifecycle/provider identity paths, `go vet` for agent and SRT,
the complete SRT package, and a Windows amd64 test-binary cross-compile on
macOS. The same focused, complete agent+SRT, and race paths passed on the NUC
Linux host, including the real marker-led normal-exit descendant regression.

A final error-path recheck tightened two state-machine guarantees. Calling
`Start` consumes its once-only right before inspecting a cancelled context, so
a cancelled first call can never be retried into a real launch. A Windows
post-`CreateProcess` setup failure now starts Job Object cleanup before the
leader-only kill fallback and bounds `cmd.Wait`; Job cleanup, kill, reap and
timeout errors are joined rather than allowing an unbounded failed-start hang.

Integrated race coverage also exposed that Grok could exhaust the task context
during ACP initialize and report a generic protocol failure before reaching
`session/prompt`. Grok and the structurally identical Kimi setup requests now
map task deadline/cancellation to `timeout`/`aborted` at initialize,
authentication, session create/load/resume and model selection. Non-context
protocol failures remain `failed`, and launcher cleanup failure still upgrades
any provisional status to `failed` before the result is published.
