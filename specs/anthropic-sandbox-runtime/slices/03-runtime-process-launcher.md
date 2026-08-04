# Slice 03 — Runtime process launcher seam

**Status:** pending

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
