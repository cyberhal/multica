---
title: SRT provider runtime repair
type: security
date: 2026-08-05
feature: srt-provider-runtime-repair
status: shipped
---

# SRT provider runtime repair

## Overview

Multica can run Claude Code, Kimi Code, and Grok Build CLI through the existing
Anthropic Sandbox Runtime (SRT) boundary without a provider-specific direct-launch
fallback:

- Claude receives only the bounded credential and client-state files named by its
  seed manifest, even though the source home contains the task-state destination.
- Kimi is a hard cut to exact `0.32.0`. Both official native releases and the
  official npm package are admitted by exact artifact identity and revalidated at
  final spawn.
- Grok attempts the ACP session first. It authenticates and retries once only when
  the session operation returns the protocol's exact `AuthRequired` error.

The change deliberately leaves Codex permission profiles, SRT itself,
daemon-managed MCP and remote tools, and subagent lifecycle behavior unchanged.

## Why the design has these boundaries

### Seed selected state, not an entire home

Claude's source home can be an ancestor of the isolated task home. Rejecting that
topology from the two roots alone was too broad because the seed contract selects
only two fixed state entries. The copier therefore validates every selected source
node against the destination. Existing no-follow traversal, owner checks, depth,
file and byte budgets, destination isolation, and atomic publication remain the
security boundary. A selected source on another mount is rejected because its
filesystem identity cannot be proven with the same guarantees.

### Treat a Kimi release as an artifact contract

A version string does not prove which executable will cross the sandbox boundary.
The checked-in Kimi fixture records the exact `0.32.0` native artifacts for the
supported macOS/Linux architectures and the exact npm manifest and entrypoint.
Generated Go data is the production identity table, and the selected identity is
revalidated immediately before launch.

The npm contract intentionally stops at the repository's existing trust seam:
exact `package.json` plus exact `dist/main.mjs`. It does not pin Node, walk or hash
transitive npm dependencies, or redesign npm installation trust. Those are separate
policy questions, not part of this version cutover.

### Let the ACP response decide whether Grok needs authentication

`initialize.authMethods` advertises capabilities; it does not say that every model
requires `grok.com` authentication. Grok may already have a usable third-party/BYOK
model credential. Multica therefore performs `session/new` or `session/load` first.
Only exact ACP error code `-32000` selects one headless authentication method and a
single retry of the same operation. A successful BYOK session never enters auth.

When authentication is required, `xai.api_key` is usable only if a non-empty
`XAI_API_KEY` is present; otherwise an advertised `cached_token` may be used.
Interactive-only or unknown methods fail closed. Config text, error messages, and
stderr never participate in this decision.

### Keep prompt-bearing task execution inside the selected sandbox

Claude and Grok launch-snapshot construction uses bounded, no-prompt host capability
probes for exact version and command-surface evidence; Kimi proves its artifact from
filesystem identity. These probes never create the task session or receive its
prompt. In the SRT Grok path, task execution skips dynamic model discovery—which
would start an ACP runtime outside SRT—and forwards the already literal-validated
thinking level to the sandboxed task runtime. Daemon launch-snapshot failures for
Claude, Kimi, and Grok are converted to stable, content-free task diagnostics.

## Shipped invariants

- The prompt-bearing runtime process for an `anthropic-srt` task is launched only
  through SRT; setup failures are terminal and never retry through direct or legacy
  execution. Bounded no-prompt capability probes remain host-side as described
  above.
- No prompt is sent until executable validation, runtime initialization, and ACP
  session readiness have all succeeded.
- Claude seeding remains manifest-bounded, no-follow, same-owner, budgeted,
  destination-isolated, and atomically published. Selected cross-mount inputs fail
  closed.
- Kimi accepts exact `0.32.0` only. The fixture generates the native/npm identity
  table, and final-spawn revalidation prevents path or content drift.
- Kimi's npm trust seam is exact manifest plus exact entrypoint; no compatibility,
  migration, dual-read, fallback, or transitive dependency policy was added.
- The inner runtime gates remain provider-specific: Claude pins its admitted
  version, command surface, executable identity, permission mode, and managed-policy
  census; Grok pins its version, command surface, executable identity, initialize
  generation, and forbidden owner arguments; Kimi accepts only the canonical
  headless permission options from its exact contract.
- Grok authenticates only for exact `AuthRequired` (`-32000`), performs at most one
  authentication and one session retry, and accepts a session-first BYOK success.
- Grok headless auth uses an offered `xai.api_key` only with a present key, otherwise
  an offered cached token. An auth-gated interactive-only configuration fails.
- Daemon launch-snapshot errors are content-free, and Grok suppresses untrusted
  option/method diagnostic content in daemon logs.

## Code owners

- Claude state selection and copying:
  [`claude_task_state.go`](../../../server/internal/daemon/execenv/claude_task_state.go),
  [`state_seed.go`](../../../server/internal/daemon/execenv/state_seed.go), and
  [`state_seed_source_unix.go`](../../../server/internal/daemon/execenv/state_seed_source_unix.go).
  The topology and containment cases live in
  [`claude_task_state_test.go`](../../../server/internal/daemon/execenv/claude_task_state_test.go).
- Kimi artifact evidence and generation:
  [`kimi-code-0.32.0-contract.json`](../../../server/pkg/agent/testdata/kimi-code-0.32.0-contract.json),
  [`internal/kimicontract`](../../../server/pkg/agent/internal/kimicontract), and
  [`kimi_srt_contract_generated.go`](../../../server/pkg/agent/kimi_srt_contract_generated.go).
  Admission and final-spawn revalidation live in
  [`kimi_srt.go`](../../../server/pkg/agent/kimi_srt.go).
- Response-driven ACP readiness:
  [`acp_session_setup.go`](../../../server/pkg/agent/acp_session_setup.go).
  Grok task and model paths are owned by
  [`grok.go`](../../../server/pkg/agent/grok.go) and
  [`models.go`](../../../server/pkg/agent/models.go).
- Daemon snapshot construction, SRT wiring, and the final diagnostic boundary:
  [`srt_launch.go`](../../../server/internal/daemon/srt_launch.go) and
  [`daemon.go`](../../../server/internal/daemon/daemon.go).
- Cross-layer regression coverage:
  [`srt_launch_test.go`](../../../server/internal/daemon/srt_launch_test.go),
  [`srt_launch_integration_test.go`](../../../server/internal/daemon/srt_launch_integration_test.go),
  [`kimi_srt_integration_test.go`](../../../server/pkg/agent/kimi_srt_integration_test.go),
  [`grok_setup_integration_test.go`](../../../server/pkg/agent/grok_setup_integration_test.go),
  and [`grok_integration_test.go`](../../../server/pkg/agent/grok_integration_test.go).
- Operator installation and profile configuration remain in the root
  [`README`](../../../README.md).

## Verification evidence

On macOS, no-prompt real-runtime probes passed for Kimi `0.32.0` in both native and
isolated npm forms, Claude `2.1.212` with a nested task home, and Grok `0.2.118`
using BYOK without authentication. The daemon integration tests also assert the
exact Grok BYOK and auth-required ACP sequences and capture the final executable
path and SHA-256 identity.

On the NUC/Linux x86_64 host, the official Kimi `0.32.0` native and npm artifacts,
their hashes, and no-prompt ACP initialization passed. That host did not have SRT,
Claude, or Grok in its login `PATH`, and its installed Kimi was `0.31.1`, so those
real-provider rows remain explicit environment gaps rather than claimed passes.

Repository verification passed on macOS with the full Go suite, race-enabled Go
suite, `go vet`, TypeScript typecheck, Vitest, and 29 Playwright tests. The NUC Go
suite passed except for `TestACPEarlyProtocolFailureIncludesFinishFailure`, whose
same timing failure reproduced on the pre-feature base and is therefore recorded as
an existing Linux baseline issue.

## Rejected approaches

- Allowing an overlapping whole home or adding a blanket `allowOverlap` escape
  hatch would weaken the copier instead of validating the selected manifest nodes.
- Checking only `kimi --version`, or accepting only npm layout, would not bind the
  executable actually launched and would reject the official native distribution.
- Automatically authenticating from advertised methods would break valid Grok BYOK
  sessions; parsing config or error strings would duplicate provider policy and
  create a secret-bearing decision path.
- Running model discovery directly before SRT would execute provider code outside
  the chosen sandbox.
- Returning raw setup causes would turn normal diagnostics into a path, stderr, or
  credential disclosure channel.
- Expanding the Kimi npm cutover into transitive dependency or Node pinning would be
  a new trust-policy project, not a repair of the requested exact-version support.
