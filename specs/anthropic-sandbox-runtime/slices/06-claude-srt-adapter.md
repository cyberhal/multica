# Slice 06 — Claude Code SRT adapter

**Status:** implemented; independent high-risk review findings addressed, recheck pending integration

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
    SRTTaskState            *agent.ClaudeSRTTaskState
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
go test ./pkg/agent ./pkg/sandbox/srt ./internal/daemon/execenv ./internal/daemon \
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
- The no-prompt effective-policy control session itself runs through the selected SRT launcher; it cannot start runtime/MCP descendants outside the boundary.
- The final in-SRT target supervisor revalidates the pinned executable canonical path and SHA-256 immediately before spawn.
- Legacy Claude behavior is unchanged when policy is `legacy`.

## Provisional review tier

**High.** Concrete risk: Claude has broad mutable state, daemon-owned settings/MCP files and specialized process-group termination. An incomplete redirect breaks auth/resume; a broad shared-home grant breaks task isolation.

## Implementation record

- `execenv.PrepareClaudeTaskState` consumes canonical `sandbox.TaskPaths`, prefers the issue-persistent state root when present, and seeds only `.claude/.credentials.json` plus `.claude.json` as bounded writable-if-missing copies. Shared sources are never linked or modified; task HOME/XDG/temp, `CLAUDE_CONFIG_DIR`, `IS_SANDBOX=1` and `CLAUDE_CODE_FORCE_SANDBOX=0` are returned as one managed environment layer.
- The preparer also publishes an opaque `ClaudeSRTTaskState`: exact WorkDir/state/control roots, fixed settings/MCP filenames, settings inode and digest. The backend accepts no reconstructed path bundle. It requires the selected external sandbox to report the same WorkDir/ControlDir binding and rejects writable control files, symlink components, path/env redirection, settings replacement and pre-existing MCP destinations.
- The daemon-owned settings document and optional managed MCP snapshot occupy separate mode-`0400` files in `ControlDir`. Selected launches add exactly one `--permission-mode bypassPermissions`, one `--settings`, an empty `--setting-sources`, and, when applicable, one strict `--mcp-config`; the backend verifies the materialized MCP bytes and settings identity before use.
- `ProbeClaudeSRTCapability` admits only the verified Claude Code `2.1.212` generation. It verifies bypass/settings/source/MCP/background controls without account access or prompt submission and pins the resolved executable digest. Both the no-prompt effective-policy session and the real task carry that identity; the SRT bridge checks it inside the final wrapper immediately before spawning Claude.
- Owned argv/settings are not treated as proof of effective policy. Before prompt submission, a bounded stream-json control session requests `bypassPermissions` through the selected SRT launcher and requires Claude's success response plus its managed-policy census. Any file/MDM, remote-settings, or `policyHelper` source is rejected because higher-precedence administration could re-enable the native sandbox or disable bypass. Known environment routes to those sources are stripped/rejected.
- SRT mode rejects fixed or custom permission, settings, MCP, native-sandbox, top-level background/remote-control/tmux/worktree arguments rather than silently filtering them. It requires the shared `ExternalSandboxRuntimeProcessLauncher` marker, final-spawn identity enforcement and matching task binding. Legacy mode retains the existing argv, settings inheritance and temporary MCP behavior.
- Fake-CLI tests cover effective-policy success/rejection, managed-source census, capability and final-spawn executable drift, exact argv/env/path ownership, immutable MCP publication, state copy/refresh isolation, selected-launcher success with a descendant write, competing arguments and all pre-prompt failure paths. The focused slice gate, complete affected-package suites, complete Claude regression suite, focused race gate and vet are rerun after each review fix. The credential-requiring real Claude task smoke remains correctly assigned to Slice 09.

### Supported-host limitation

Claude SRT deliberately fails closed on a host where Claude Code detects any administrator-managed settings source, even if its current content appears compatible. Claude's precedence model allows that source to override both the daemon settings file and `bypassPermissions`; accepting selected keys would not prove that SRT remains the sole OS sandbox owner. This is a provider-row capability rejection, not permission fallback.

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
