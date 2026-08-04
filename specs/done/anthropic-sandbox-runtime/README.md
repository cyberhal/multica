---
title: Anthropic Sandbox Runtime integration
type: security
date: 2026-08-04
feature: anthropic-sandbox-runtime
status: shipped
---

# Anthropic Sandbox Runtime integration

## Overview

Multica can run Codex, Claude Code, Kimi Code, and Grok Build CLI behind a
user-installed Anthropic Sandbox Runtime (SRT) boundary on macOS and Linux.
The runtime receives broad host reads, exact daemon-owned writable roots, and
proxy-mediated network access. Its own approval and sandbox layer is placed in
an unattended unrestricted mode so that SRT remains the single OS write-policy
owner.

The feature is explicit opt-in and fail-closed. Missing configuration preserves
legacy behavior. An explicit `anthropic-srt` choice never falls back to direct
execution or to Codex's named permission profile. The operator contract and
installation dependencies live in the root [README](../../../README.md#local-agent-sandboxing-opt-in).

This is write-damage containment, not a confidentiality or DLP boundary. A
compromised runtime can read host credentials and use the open proxy path to
exfiltrate them.

## Why the boundary has this shape

### One outer policy owner

Running an unrestricted inner CLI is safe only when the outer boundary is
already selected, materialized, and ready. A generic boolean, a provider-local
wrapper, or a nil-means-direct launcher leaves combinations where the inner CLI
is unrestricted but no effective outer sandbox exists. Multica therefore uses
one typed local selection, one immutable launch snapshot, and one process
launcher capability. Codex's named permission profile remains a parallel,
mutually exclusive policy rather than an SRT layer.

### Exact task roots instead of a writable environment tree

Managed workspaces contain control data, state, and repository metadata beside
the checkout, while `local_directory` work can live outside the managed root.
Granting an environment root or the user's real home would therefore be both
too broad and sometimes wrong. Canonical `TaskPaths` name the checkout, isolated
home, exact temp, provider state, and immutable control directory. Provider
configuration can consume these roots but cannot add one.

Runtime state is copied into bounded task- or issue-local stores because login
refresh and resume require mutation. Shared runtime homes remain read-only.
Issue state has its own active-task guard and idle lifecycle so generic
workspace cleanup cannot delete a live resume store.

### A library bridge instead of the `srt` CLI

The pinned SRT CLI cannot express the dynamic network allow callback and its
reported version is not reliable package identity. Multica resolves the npm
package and its executable dependency closure, imports the library through a
daemon-owned bridge, and revalidates identity before every selected launch.
Target argv and environment cross a structured private channel rather than a
shell-spliced command, writable file, or wrapper environment.

The installation probe receives only the resolved daemon `PATH`. JavaScript,
dependency, bridge, and provider stderr are untrusted diagnostics: SRT mode
keeps bounded content in process memory only where classification needs it and
persists stable, content-free failure classes.

### One lifecycle owner for the runtime tree

The runtime leader, tools, stdio MCP servers, and subagents must share both the
same boundary and the same cleanup verdict. `RuntimeProcessLauncher` owns
readiness, termination, wait, and final cleanup; providers own only protocol
I/O and typed termination preferences. A provider result is not published as
successful until cleanup succeeds.

The same seam gives direct launches positive tree ownership. Unix uses a stable
process-group marker while cleanup is active; Windows uses a kill-on-close Job
Object. SRT adds its platform-specific supervisor, proxy, and namespace cleanup
behind the same contract.

## Security and product invariants

### Selection and readiness

- The only SRT policy owner is the daemon-local `agent_sandbox` configuration.
  Resolution is provider override, then default, then implicit legacy.
- `anthropic-srt` is admitted only for Codex, Claude Code, Kimi Code, and Grok
  Build CLI on macOS or Linux. Windows and other providers fail before runtime
  launch.
- Explicit SRT selection has no direct, legacy, named-profile, or weaker
  container fallback. Startup capability reporting is informational; every
  selected task revalidates the boundary.
- The daemon sends no prompt before SRT target readiness. Codex additionally
  proves its effective app-server thread policy before the task is marked
  running; the other three providers complete their inner-policy proof before
  their main runtime starts.
- SRT contains any runtime-spawned subagents but does not change provider
  parent-turn or asynchronous-completion semantics. Work still owned by a turn
  must finish before that parent turn exits.

### Filesystem and state

- Host reads are intentionally broad. Persistent writes are limited to the
  canonical workspace, isolated task home, exact task temp, task state, and an
  optional issue state root.
- The immutable control directory, the managed environment root, shared runtime
  homes, real home, sibling tasks, and external Git metadata are never inferred
  into the writable set from custom args, custom env, project, agent, or runtime
  profile data.
- The checkout's `.git` path is explicitly denied even inside an allowed
  workspace. Source-repository metadata mutation remains owned by the external
  git MCP server.
- SRT's mandatory protected paths remain protected inside writable roots. Its
  global `/tmp/claude` and `/private/tmp/claude` compatibility grants are
  neutralized with exact denies; HOME-relative defaults resolve inside the
  isolated task home.
- State seeds are compile-time, bounded, no-follow manifests; provider runtime
  admission is version-gated separately.
  Existing issue-local mutable credentials and resume state survive later
  turns; shared sources are never written back.

### Network and external tools

- Unknown proxy-aware TCP/HTTP(S)/SOCKS destinations are dynamically allowed.
  Raw UDP, arbitrary direct sockets, programs that ignore proxy configuration,
  broad Unix sockets, Apple Events, and host-to-Linux-sandbox development-server
  reachability are not guaranteed.
- On Linux, sandbox-local `localhost` remains inside SRT's network namespace;
  the daemon-controlled host-loopback Multica URL uses a separate proxied
  route, and user environment cannot widen `NO_PROXY` or redirect that owner.
  macOS SRT has no network namespace, so its `localhost` is host loopback.
- Runtime-spawned stdio MCP servers inherit SRT. MCP or remote tools executed by
  the Multica daemon remain outside this feature and retain their existing
  authorization model.

### Installation and provider admission

- Multica accepts the exact tested `@anthropic-ai/sandbox-runtime@0.0.67`
  contract with Node.js 20.11 or newer and pinned platform dependencies. It
  does not install, update, bundle, or weaken host prerequisites.
- Extending SRT versions, install layouts, operating systems, architectures, or
  nested/container behavior requires the same real filesystem, network,
  lifecycle, and dependency matrix used for the original admission.
- Provider unrestricted modes are exact-version capability contracts, not
  optimistic version ranges: Claude Code `2.1.212`, Kimi Code npm package
  `0.29.2`, and Grok Build CLI `0.2.118`. Executable identity is carried to the
  final in-sandbox spawn. Drift fails before prompt submission.
- Claude fails closed when administrator-managed settings are detected because
  those settings can override both bypass mode and native-sandbox ownership.
  Kimi grants only its verified ACP permission shape. Grok stays local with its
  verified native sandbox disabled. Codex proves `never`, `user`, and
  `dangerFullAccess` at the app-server boundary.

### Diagnostics and cleanup

- Normal SRT telemetry may report provider, policy, platform, pinned package
  identity prefix, readiness class, and writable-root count. It must not report
  argv, prompt, token, full environment, URL query, control payload, or complete
  task path.
- Raw SRT provider stderr is neither logged nor persisted. It may be retained
  only in bounded process memory for protocol recovery or failure
  classification; user-visible errors use stable suppression classes.
- Runtime-process cleanup failure overrides provisional success and never makes
  a retry safe. Task-local temp and control roots are removed only after process
  cleanup; a later filesystem-removal failure is logged. Issue-local resume
  state is preserved under its separate lifecycle owner.

## Accepted limits and evidence boundaries

### macOS descendant residual

Linux SRT uses a PID namespace and host identity checks. macOS Seatbelt exposes
no equivalent kernel task handle. Multica cleans normal and detached descendants
that inherit the daemon marker, but a hostile child can deliberately scrub that
marker and double-fork before the host observes it. The user explicitly accepts
this as a very low-probability task-lifecycle failure. macOS support is not a
kernel-level complete-process-tree guarantee.

### Authenticated provider smokes

Credential-free evidence covers the real macOS and Linux SRT boundary and the
daemon-produced launch path. Evidence for fully authenticated fresh, resume,
and tool tasks across all four providers is absent; it requires separate account
and quota authorization, and Kimi was unavailable on the validation hosts. This
remains an explicit evidence gap, not a skipped success.

Daemon-transaction evidence uses fake Codex and Claude runtimes. Kimi and Grok
evidence comes from exact capability, state, provider-protocol, and launcher
tests rather than a duplicate claimed-daemon fake: a fake Kimi binary cannot
satisfy the pinned official npm entrypoint identity without adding a test-only
security bypass.

## Rejected approaches and dead ends

- **Direct `srt` CLI wrapping:** it lacks the required dynamic network callback,
  does not provide trustworthy package identity, and encourages shell-string
  control data.
- **Four provider-specific wrappers:** they duplicate lifecycle and make it
  possible for one provider to bypass readiness or cleanup. The common typed
  process seam is the only task-runtime launch owner.
- **Writable real home, environment root, or external gitdir:** each silently
  enlarges the destructive surface and makes task/issue state ownership
  ambiguous.
- **Nested runtime OS sandboxes:** positive tests cannot prove which layer owns
  a denial. The verified inner mode is unrestricted and the outer SRT policy is
  singular.
- **Default enablement or fallback:** SRT is a pinned research-preview
  dependency. An unhealthy explicit selection is a task failure, never a reason
  to run with a weaker owner.
- **Target environment inherited by the pre-sandbox wrapper:** variables such
  as `NODE_OPTIONS`, relative `PATH`, or proxy credentials can execute or leak
  before containment. Wrapper trust and target environment remain separate.
- **Raw or merely truncated diagnostics:** prompts, tokens, query strings, and
  arbitrary paths can all appear in provider or JavaScript errors. Stable error
  classes are required instead.
- **Marker-only macOS guarantee presented as complete containment:** process
  groups and PPID snapshots cannot identify a marker-scrubbing reparented child.
  The residual is documented instead of overstating the boundary.

## Code and test map

| Concern | Production entry points | Behavioral evidence |
| --- | --- | --- |
| Local selection | [`AgentSandboxConfig`](../../../server/internal/cli/agent_sandbox.go), [`SandboxPolicySet`](../../../server/internal/daemon/sandbox_policy.go) | [`sandbox_policy_test.go`](../../../server/internal/daemon/sandbox_policy_test.go), [`config_test.go`](../../../server/internal/cli/config_test.go) |
| One daemon transaction | [`anthropicSRTLaunchSnapshot`](../../../server/internal/daemon/srt_launch.go), `Daemon.runTask` in [`daemon.go`](../../../server/internal/daemon/daemon.go) | [`srt_launch_test.go`](../../../server/internal/daemon/srt_launch_test.go), [`srt_run_task_test.go`](../../../server/internal/daemon/srt_run_task_test.go), [`srt_run_task_integration_test.go`](../../../server/internal/daemon/srt_run_task_integration_test.go) |
| Canonical roots and state | [`TaskPaths`](../../../server/pkg/sandbox/task_paths.go), [`PrepareTaskSandboxPaths`](../../../server/internal/daemon/execenv/task_sandbox_paths.go), bounded seeds in [`state_seed.go`](../../../server/internal/daemon/execenv/state_seed.go) | [`task_sandbox_paths_test.go`](../../../server/internal/daemon/execenv/task_sandbox_paths_test.go), [`state_seed_test.go`](../../../server/internal/daemon/execenv/state_seed_test.go) |
| Process ownership | [`RuntimeProcessLauncher`](../../../server/pkg/agent/runtime_process.go), direct owners in [`runtime_process_owner_unix.go`](../../../server/pkg/agent/runtime_process_owner_unix.go) and [`runtime_process_owner_windows.go`](../../../server/pkg/agent/runtime_process_owner_windows.go) | [`runtime_process_launcher_test.go`](../../../server/pkg/agent/runtime_process_launcher_test.go), [`runtime_process_direct_unix_test.go`](../../../server/pkg/agent/runtime_process_direct_unix_test.go) |
| SRT trust and policy | [`InstallationResolver`](../../../server/pkg/sandbox/srt/install.go), [`NewPolicy` and `NewLauncher`](../../../server/pkg/sandbox/srt/policy.go), [`bridge.mjs`](../../../server/pkg/sandbox/srt/bridge.mjs) | [`install_test.go`](../../../server/pkg/sandbox/srt/install_test.go), [`bridge_integration_test.go`](../../../server/pkg/sandbox/srt/bridge_integration_test.go), [`boundary_integration_test.go`](../../../server/pkg/sandbox/srt/boundary_integration_test.go), [`boundary_lifecycle_unix_integration_test.go`](../../../server/pkg/sandbox/srt/boundary_lifecycle_unix_integration_test.go) |
| Codex policy | [`CodexRuntimePolicy`](../../../server/pkg/agent/codex_runtime_policy.go), Codex state in [`codex_srt_state.go`](../../../server/internal/daemon/execenv/codex_srt_state.go) | [`codex_runtime_policy_test.go`](../../../server/pkg/agent/codex_runtime_policy_test.go), [`codex_srt_state_test.go`](../../../server/internal/daemon/execenv/codex_srt_state_test.go) |
| Claude policy | [`ProbeClaudeSRTCapability`](../../../server/pkg/agent/claude_srt.go) | [`claude_srt_test.go`](../../../server/pkg/agent/claude_srt_test.go), [`claude_srt_unix_test.go`](../../../server/pkg/agent/claude_srt_unix_test.go) |
| Kimi policy | [`ProbeKimiSRTCapability`](../../../server/pkg/agent/kimi_srt.go) | [`kimi_srt_test.go`](../../../server/pkg/agent/kimi_srt_test.go), [`kimi_srt_unix_test.go`](../../../server/pkg/agent/kimi_srt_unix_test.go) |
| Grok policy | [`ProbeGrokSRTCapability`](../../../server/pkg/agent/grok_srt.go) | [`grok_srt_test.go`](../../../server/pkg/agent/grok_srt_test.go), [`grok_srt_unix_test.go`](../../../server/pkg/agent/grok_srt_unix_test.go) |
| Content-free diagnostics | shared stderr seams in [`stderr_tail.go`](../../../server/pkg/agent/stderr_tail.go), module probe in [`install.go`](../../../server/pkg/sandbox/srt/install.go) | [`external_sandbox_diagnostics_test.go`](../../../server/pkg/agent/external_sandbox_diagnostics_test.go), `TestModuleProbeEnvironmentAndFailuresDoNotDiscloseDaemonState` in [`install_test.go`](../../../server/pkg/sandbox/srt/install_test.go) |

## Visual provenance

None. This feature changes daemon execution and host security behavior; no
visual baseline or inspiration asset defined its acceptance criteria.

## Sources

- [Anthropic Sandbox Runtime repository](https://github.com/anthropic-experimental/sandbox-runtime)
- [SRT source snapshot used for the `0.0.67` contract](https://github.com/anthropic-experimental/sandbox-runtime/tree/295f0e1af832131efe40db22f2c65a57f461d849)
- [Codex named permission-profile rationale](../../../docs/plans/2026-07-28-001-codex-workspace-write-network-allowlist-plan.md)
