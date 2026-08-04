# Slice 06 — Claude Code SRT adapter

**Status:** pending

**Depends on:** Slices 01–04

**Unlocks:** Claude row in Slice 09's policy/platform matrix.

## Contract unlocked

Claude Code runs non-interactively with its leader, tool subprocesses and stdio MCP descendants inside the shared SRT launcher, while auth/config/session writes remain in an exact task/issue-local Claude state root.

## API seam and ownership

Add a Claude state preparer in `execenv` that consumes a Slice 04 allocated root and returns a typed environment/settings snapshot:

```go
type ClaudeTaskState struct {
    ConfigDir, SettingsPath string
    Env                     map[string]string
}
```

The state preparer owns the supported Claude generation's credential/config seed and resume persistence. The Claude backend continues to own command args and stream-json protocol, consuming only `RuntimeProcessLauncher` plus prepared env/settings.

## Front-loaded provider probe

Before editing the adapter, census the supported installed Claude generation during fresh run, cached login refresh, model discovery, one tool subprocess, stdio MCP startup and resume. Pin:

- whether `CLAUDE_CONFIG_DIR` redirects settings, credentials, projects/sessions, tasks, logs and plugins sufficiently;
- the minimum auth/config files that need copy/read-only source access;
- whether any writes occur outside WorkDir, TaskHome, TaskTemp and the Claude state root;
- the effective meaning of `--permission-mode bypassPermissions` under `IS_SANDBOX=1`.

Record the tested Claude version/capabilities in tests and the feature fact ledger. If the installed generation cannot redirect mutable state or prove no second OS sandbox, this provider remains unsupported under SRT; do not grant shared `~/.claude`.

## Locked behavior

- Set `HOME`/XDG/temp from `sandbox.TaskPaths`, `CLAUDE_CONFIG_DIR` to the exact Claude task/issue state directory, and `IS_SANDBOX=1` to satisfy the existing root/sudo preflight without weakening outer SRT.
- Seed mutable auth/session files by bounded copy into the state root. Shared user config may be read, but no symlink may make a shared mutable target writable.
- Materialize daemon-owned `--settings` and managed MCP config in ControlDir (read-only to runtime) or another explicitly immutable path, not in a writable project file.
- Keep daemon-owned `--permission-mode bypassPermissions`; reject all custom/fixed args that can change permission mode, settings owner, MCP transport or re-enable a native OS sandbox.
- Do not add a second container/Seatbelt/bwrap layer. A capability probe must show Claude's effective inner mode is unrestricted/no-prompt; otherwise fail before prompt.
- Preserve existing stream-json parsing, timeout behavior and compact result semantics.
- Claude-spawned stdio MCP/tool/subagent descendants inherit SRT. Daemon-executed remote tools remain excluded.

## Runnable artifact

```bash
cd server
go test ./pkg/agent ./internal/daemon/execenv ./internal/daemon \
  -run 'Claude.*SRT|ClaudeTaskState|Claude.*Cancel|Claude.*Deadlock' -count=1
```

A fake Claude CLI emits stream-json, spawns a grandchild/MCP fixture, writes and resumes state, and runs through a capturing SRT launcher. A separately gated real-runtime smoke is completed in Slice 09.

## Verification gates

- Final argv contains exactly one daemon-owned bypass mode and immutable settings path; user args cannot override either.
- Fresh/resume/auth-refresh/model/tool/MCP writes are a subset of WorkDir, TaskHome, TaskTemp and Claude state root; a new observed root fails the test.
- Shared `~/.claude` sentinels remain unchanged while copied credentials can refresh locally.
- Capturing launcher proves the Claude leader and forked grandchild use SRT; no direct `exec.CommandContext` task path remains.
- Stream-json stdout is uncontaminated by bridge/SRT diagnostics.
- Existing graceful/forced cancellation and deadlock tests pass through the SRT-shaped supervisor, leaving no child/proxy.
- SRT/state/capability failure occurs before prompt and never retries Claude directly.
- Legacy Claude behavior is unchanged when policy is `legacy`.

## Provisional review tier

**High.** Concrete risk: Claude has broad mutable state, daemon-owned settings/MCP files and specialized process-group termination. An incomplete redirect breaks auth/resume; a broad shared-home grant breaks task isolation.

## Decisions delegated to the implementer

- Exact version-gated seed file list, based only on the recorded census.
- Whether immutable settings/MCP data share one ControlDir file or separate files.
- Internal test fixture names.

No discretion is delegated over state-root scope, bypass mode ownership, `IS_SANDBOX`, shared-home writes, outer launcher or fail-closed behavior.

## Must stay green

- Existing Claude stream-json, MCP, timeout, cancellation, deadlock and root/sudo tests.
- Slices 01, 03 and 04 contracts.
- Legacy Claude tasks and out-of-scope providers.

## Feedback that changes this slice

A need for user-global Claude plugin/session mutation, GUI/Apple Events, or a runtime-native sandbox layered inside SRT changes the security contract and requires a new slice. It cannot be granted as another state path during implementation.
