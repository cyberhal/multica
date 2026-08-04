# Slice 08 — Grok Build CLI SRT adapter

**Status:** complete; independent high-risk review and directed recheck CLEAN

The directed review found that the provider hash was not yet carried through the final target spawn and that initialize rejection lacked a Backend-level ordering/cleanup regression. The integration fix now requires the shared final-spawn identity capability, passes the pinned Grok digest in `RuntimeProcessSpec`, and proves a mismatched initialize generation stops before authentication/session/prompt while launcher cleanup completes. The original reviewer rechecked this fix CLEAN.

**Depends on:** Slices 01–04

**Unlocks:** Grok row in Slice 09's policy/platform matrix.

## Contract unlocked

Grok Build CLI ACP runs with daemon-owned always-approve behavior, task/issue-local `GROK_HOME`, and the shared SRT process-tree boundary, without a competing native OS sandbox.

## API seam and ownership

`execenv` adds a Grok state adapter rooted at a Slice 04 state root and exports `GROK_HOME` only after custom env layering. `server/pkg/agent/grok.go` keeps ownership of Grok ACP argv/protocol and consumes only `RuntimeProcessLauncher`.

## Front-loaded provider probe

Census the supported installed Grok generation for config/auth/session/log/cache writes, resume, ACP permission behavior, late notifications and child processes. Prove whether ACP mode has a native OS sandbox and the supported daemon-owned way to disable it.

The outcome is binary:

- if effective ACP mode is already unsandboxed, record that capability and add no fictional flag;
- if a version-gated flag/config disables it, force and protect that exact setting;
- if neither can be proved, `anthropic-srt` for Grok remains unsupported and fails before prompt.

Do not retain a second OS sandbox merely because positive smoke happens to pass.

## Locked behavior

- Preserve the daemon-owned command shape `grok --no-auto-update agent --always-approve … stdio`, plus only the proven inner-sandbox disable setting if required.
- Reject custom/fixed args that alter auto-update, approval, transport, worktree/state owner, or inner sandbox mode.
- Set `GROK_HOME` to exact local state; seed mutable credentials/config by bounded copy and keep shared `~/.grok` read-only.
- Preserve ACP late-message reader drain, session/result handling and process cancellation.
- The Grok leader and all descendants use the generic SRT launcher; provider code does not construct SRT argv.
- Legacy Grok behavior remains unchanged under `legacy`.

## Runnable artifact

```bash
cd server
go test ./pkg/agent ./internal/daemon/execenv ./internal/daemon \
  -run 'Grok.*SRT|GrokTaskState|AlwaysApprove|LateNotification|ACP.*Cancel' -count=1
```

The fake Grok ACP runtime proves exact executable/version capability binding,
resume, late-notification drain, and ordered launcher cleanup. Generic SRT
boundary tests in Slices 01 and 03 remain the source of truth for descendant
containment rather than replacing the real launcher with a provider test fake.

## Verification gates

- Final command has exactly one daemon-owned `--always-approve`, `--no-auto-update` and `stdio`; blocked args cannot alter them.
- The pinned capability proves there is no competing OS sandbox; missing/mismatched capability aborts.
- Fresh/resume/auth-refresh/model/tool writes stay inside WorkDir, TaskHome, TaskTemp and exact Grok state root.
- Shared `GROK_HOME` sources remain unchanged; custom env cannot redirect the local root.
- ACP output, late notifications and reader drain remain correct with bridge stderr separated.
- Capturing launcher/grandchild sentinel prove full-tree containment and cancellation leaves no process/proxy.
- SRT/state/capability failure never retries direct.

## Provisional review tier

**High.** Concrete risk: Grok's existing blocked-arg boundary is strong, but its ACP late-reader lifecycle and unverified native sandbox state can be changed by the extra supervisor in ways a simple success response does not reveal.

## Decisions delegated to the implementer

- The exact version-gated proof/flag for native sandbox state, derived from the installed CLI's primary evidence.
- Minimal copied state seed list from the census.

The binary fail rule, command ownership, always-approve value, state root and no-fallback behavior are not delegated.

## Must stay green

- Existing Grok argv, blocked-arg, ACP, late-notification and result tests.
- Slices 01, 03 and 04 contracts.
- Legacy Grok behavior.

## Feedback that changes this slice

Allowing Grok's native OS sandbox to remain nested, allowing auto-update, or making user args control approval/state changes the contract and requires explicit reslicing.

## Implementation record

- The installed Grok Build CLI generation used for the capability census is
  `0.2.118`. Its bundled primary documentation establishes that `--sandbox
  off` is the no-native-sandbox mode, explicit CLI/env selection outranks
  `[sandbox] profile`, and `--no-leader` forces the ACP agent to remain local
  rather than delegating tools to a shared leader. SRT selection is therefore
  gated to that exact semantic version and owns both settings.
- Selection executes the canonical binary's `--version` and exact ACP stdio
  help route, hashes that binary before and after the probe, and binds its
  canonical path, digest, configured version, and task-local `GROK_HOME` into
  an immutable policy. Construction and execution revalidate those facts, and
  the ACP initialize response must report protocol version 1 and agent version
  `0.2.118` before authentication or any session/prompt request.
- External SRT identity is an explicit launcher capability, not an inference
  from “not the direct launcher.” The legacy and external policies reject the
  opposite launcher in both directions, so `--sandbox off --always-approve`
  cannot be reached through a wrapped direct launcher.
- The same bundled documentation defines `--no-subagents` separately from
  `--no-leader` and documents blocking plus background subagents. The adapter
  does not inject `--no-subagents`; async/background semantics remain the
  upstream Grok contract and all resulting runtime descendants remain owned by
  the selected outer launcher.
- `GROK_HOME` is issue-persistent when resume state is requested and otherwise
  task-local. The bounded seed manifest covers mutable `auth.json`,
  `mcp_credentials.json`, and `config.toml`, plus read-only replacement of
  `managed_config.toml` and `requirements.toml`. Shared state is never written;
  a missing shared home is valid for API-key-only installations.
- SRT argv has exactly one daemon-owned `--no-auto-update`, `--sandbox off`,
  `agent`, `--always-approve`, `--no-leader`, and final `stdio`. Fixed and custom
  args that can change transport, approval, state/worktree, leader, sandbox, or
  tool/plugin ownership fail before launcher preparation. Legacy argv remains
  unchanged.
- The selected-launcher fake ACP test exercises resume, late notification
  drain, and observed Terminate/Wait/Finish ordering. Transport-ending `-h`,
  `--help`, and `help` values are rejected with the rest of the security-owned
  argv before launcher preparation. A deliberate
  `GROK_SANDBOX=strict` fault made the policy test fail before restoration.
  The first independent high-risk review found three launch-proof gaps: loose
  caller-supplied version identity, inferred external-launcher identity, and
  unblocked help routing. All three are covered by the policy and regressions
  above; the original reviewer must still perform the directed recheck.
  Real-runtime and real-SRT smoke remains owned by Slice 09.
