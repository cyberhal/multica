# Slice 09 — Daemon orchestration and platform smokes

**Status:** complete — orchestration review CLEAN after `73928349a`; repaired macOS and NUC/Linux real-SRT matrices passed

**Depends on:** Slices 02–08

**Unlocks:** operator documentation and final review in Slice 10.

## Contract unlocked

One daemon task-launch transaction resolves policy, prepares exact roots/provider state, proves SRT installation identity, activates the matching inner policy, starts the runtime behind SRT, and records failure without any downgrade. All four providers pass daemon-level and real macOS/Linux matrices.

## API seam and ownership

`Daemon.runTask` (or its existing focused helper) resolves `SandboxPolicy` exactly once and creates an immutable launch snapshot containing:

```text
provider + platform + policy
sandbox.TaskPaths
provider inner-policy/state snapshot
SRT Installation identity (only for anthropic-srt)
RuntimeProcessLauncher
```

The same snapshot feeds execenv preparation, provider construction and logging. No function re-resolves config or infers policy from non-nil fields.

The SRT `RuntimeProcess.Start` contract waits for a bridge readiness acknowledgment sent only after `SandboxManager.initialize`, wrapping and inner target spawn succeed. Because no raw `*exec.Cmd` escapes the launcher, the daemon/provider cannot bypass this wait, send prompt/protocol input, or report a successfully running agent before readiness. Direct/named paths preserve their existing readiness semantics.

## Locked orchestration order

1. Resolve local sandbox policy and validate provider/platform.
2. Prepare/reuse `sandbox.TaskPaths` and provider task state.
3. For SRT, probe/revalidate Node/SRT/platform dependencies and installation identity.
4. Build provider inner policy and final managed environment after custom env.
5. Construct exactly one launcher and one provider backend.
6. Start and await SRT readiness; only then begin provider handshake/prompt work.
7. Wait/terminate/finish through the single process lifecycle owner.
8. Persist only valid provider session pointers/state; cleanup task temp/control/proxies.

At daemon startup, if local config can resolve to SRT, run a non-fatal capability probe and log/register its availability. A failed startup probe does not stop legacy work, but every selected SRT task rechecks and fails before launch. Config syntax errors still fail daemon startup.

For Linux loopback, preserve sandbox-local `localhost` in `NO_PROXY` while ensuring the daemon-supplied Multica API URL uses the proxied host-loopback form. This rewrite is daemon-owned and applies only inside the selected SRT environment; user custom env cannot undo it.

## Runnable artifacts

```bash
cd server
go test ./internal/daemon ./internal/daemon/execenv ./pkg/agent ./pkg/sandbox/srt \
  -run 'SandboxPolicy|SRT|TaskSandbox|RuntimeProcess' -count=1
go test ./...
```

Tagged platform/security smokes:

```bash
MULTICA_RUN_SRT_INTEGRATION=1 go test -tags=srtintegration ./... -run TestSRT -count=1 -v
```

Separately gated, credential-requiring real-runtime smokes run one no-op/tool/state/resume task for each installed Codex/Claude/Kimi/Grok. They never run by default and must clearly report skipped vs passed.

## Implementation checkpoint — 2026-08-04

- `runTask` resolves the typed sandbox policy once, materializes canonical `TaskPaths`, marks the optional issue-state root active, and gives `CleanupTaskSandboxPaths` sole ownership of task-local teardown.
- `prepareAnthropicSRTLaunchSnapshot` materializes provider state before resolving one installation and constructing one compiled policy/launcher selection. Its final environment is cloned after custom env, then overwritten case-insensitively by task HOME/temp/provider state and proxied daemon URLs.
- Codex uses `OnCodexRuntimePolicyVerified` because runtime readiness alone does not prove its effective `never + user + dangerFullAccess` thread policy. Claude/Kimi/Grok use `OnRuntimeReady`, which runs after process readiness and before any Multica stdin bytes; callback failure retains process ownership and fails closed through `Finish`.
- SRT Codex resume gating, execute/drain rollout checks and terminal session persistence all use the snapshot's task/issue `CODEX_HOME`, never the legacy execenv projection.
- Daemon tests cover resolver/launcher single invocation, no fallback on launcher failure, managed-environment ownership, Codex proof-before-StartTask, Claude probe-before-main/readiness-before-prompt, task-local cleanup, issue-state preservation and normal-log path/token redaction.
- Validation passed: daemon full package, focused daemon race, focused provider race, `go vet ./internal/daemon ./pkg/agent`, and `git diff --check`. One affected-suite failure under an artificially replaced `HOME` was isolated to the pre-existing Cursor diagnostic-redaction fixture; it passes repeatedly with the real HOME and is unrelated to this slice.

## Review and platform closeout — 2026-08-04

- The independent Slice 09 review initially found four P2 gaps: a pre-active issue-state GC window, missing partial-path rollback, provider-policy construction before installation lock-in, and complete paths in resume/custom-runtime logs. `73928349a` closed all four; the same reviewer re-ran focused/full/race/vet checks and returned CLEAN with no deadlock, double release, cleanup, or behavior finding.
- `24044f227` adds one bounded readiness event after the exact StartTask gate (`runtime` for Claude/Kimi/Grok; `runtime-and-effective-policy` for Codex) and stabilizes the loaded-host Codex smoke timeout without changing production deadlines.
- Repaired-code macOS evidence passed the full real filesystem, local-worktree, network, concurrent-task, cancellation/detached-descendant and installed-bridge matrix, plus the production daemon resolver/policy/launcher Codex app-server launch.
- Repaired-code NUC/Linux evidence passed the same real matrix, including missing dependency rows, namespace capability loss, hostile target PATH, PID-namespace detached reparenting and the production daemon-produced launch. The unprivileged host cannot materialize `/private/tmp/claude`; `/tmp/claude` was exercised on-host while the policy/unit/macOS rows retain evidence for both mandatory aliases.
- The normal NUC/Linux affected-package suite (`internal/daemon`, `internal/daemon/execenv`, `pkg/agent`, and `pkg/sandbox/srt`) also passed on the repaired commit.
- Fake daemon end-to-end tasks exercise Codex and Claude. Kimi and Grok exercise the same daemon snapshot/provider seams through their exact adapter/state/launcher tests, but a fully claimed fake daemon task for those two is not separately duplicated.
- Credential-using real Codex/Claude/Kimi/Grok model smokes were not run: they require separate authenticated-account/quota authorization, and Kimi Code is not installed on the validation hosts. This evidence remains explicitly incomplete rather than reported as skipped success; it does not weaken the completed OS-boundary and daemon-produced no-model smokes above.

## Verification gates

### Policy matrix

- Absent config keeps legacy launches unchanged for every provider.
- Default and provider overrides select SRT for each of the four providers.
- Codex `legacy`, `codex-permission-profile` and `anthropic-srt` prove exactly one owner each.
- Unsupported provider, Windows, invalid combination and unavailable provider capability fail before execenv/runtime side effects beyond bounded preparation.
- Project/agent/runtime-profile/custom args/custom env cannot select, disable, nest or widen SRT.

### Failure matrix

- Missing Node/SRT/bwrap/socat/rg, package identity drift, path/state preparation failure, initialize, callback, wrap, spawn, readiness, protocol handshake and cleanup errors preserve their cause and never call a direct/named/legacy launcher.
- A failure before readiness sends no prompt bytes and does not persist a resume pointer.
- Cancellation at every phase leaves no process/proxy/socket/control artifact.
- Daemon restart/reuse repeats installation/path/effective-policy checks; cached success cannot mask identity or symlink drift.

### End-to-end behavior

- Fake daemon tasks for all four providers exercise task claim → paths → policy → launcher → protocol result.
- Real macOS and Linux SRT matrices repeat Slice 01 with the daemon-produced policy snapshot, not a test-only config.
- Real provider smokes cover fresh and resume/state continuity, one child tool, open proxy egress, sandbox-local dev bind/connect, host-loopback Multica API access, outside-root read and denied outside-root write.
- Runtime-spawned stdio MCP remains contained; daemon-executed MCP/remote tool behavior is unchanged and explicitly outside evidence.
- Runtime cannot modify source checkout external `.git`; existing git-mcp-server path still works without opening broad Unix sockets or gitdirs.
- Logs include provider, selected policy, platform, SRT package version/package identity prefix, readiness and writable-root count; they omit full paths, env, args, prompts, tokens and URL queries.

## Provisional review tier

**High.** Concrete risk: orchestration is the layer where individually correct policy, paths and launcher can still be bypassed by ordering, nil-default or retry branches.

## Decisions delegated to the implementer

- Exact internal launch-snapshot type/file and structured log keys.
- Whether startup capability is surfaced only in logs or also an existing runtime status field, provided no schema migration is introduced.
- Safe real-runtime smoke prompts/fixtures.

No discretion is delegated over ordering, readiness, URL ownership, fallback, policy matrix or evidence required on both platforms.

## Must stay green

- All prior slice tests and existing daemon task/reuse/recovery tests.
- `go test ./...` and repository-required Go race path.
- Existing named-profile real smoke on macOS.
- User dirty file remains untouched.

## Feedback that changes this slice

Feedback changes this slice if daemon startup itself must fail whenever optional SRT is unhealthy, if provider smokes may not use credentials, or if host→Linux-sandbox dev-server exposure is required. Each alters operator/runtime semantics and needs an explicit plan edit.
