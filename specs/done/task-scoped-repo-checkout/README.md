---
title: Task-scoped repository checkout
type: security
date: 2026-08-06
feature: task-scoped-repo-checkout
status: shipped
---

# Task-scoped repository checkout

## Purpose

`multica repo checkout` is a task-scoped capability broker. It lets an agent
materialize only the repositories and revisions authorized by its active task,
while the shared bare cache remains daemon-owned.

Anthropic SRT tasks for Codex, Claude Code, Kimi Code, and Grok Build receive
task-local Git metadata on macOS and Linux. Existing Linux Codex isolation is
also retained outside SRT. For fresh or still-linked checkouts, macOS Codex
named permission profiles and other legacy runtimes select linked-worktree
behavior; a checkout that has already become isolated remains isolated.

This boundary is intentionally independent of a future Docker, Gondolin, VM,
or different-UID runtime. An outer sandbox can restrict filesystem access, but
it cannot decide which task owns a repository, which revision grammar is safe,
or who may mutate the shared cache.

## Why the boundary lives in checkout

The daemon already owns repository credentials, cache synchronization, task
identity, and workdir creation. Making checkout a daemon-authorized operation
keeps those facts under one owner. Trusting a loopback port, process cwd, task
IDs, or daemon-looking environment values would leave the agent able to steer
host writes.

The local checkout capability is deliberately separate from `MULTICA_TOKEN`.
The latter authorizes server API work; coupling it to host filesystem authority
would increase its value and make revocation follow the wrong lifecycle.

The shared bare cache is never an SRT writable root. Git's normal assumption
that objects are immutable is not a security boundary: a task that owns one
hardlinked inode can chmod or overwrite the cache copy. Private task metadata
therefore also requires private object inodes and no alternates.

## Principles and invariants

### Authority belongs to one active task

- Every execution receives a fresh random bearer. Only its digest is retained,
  and parent-runtime return cancels the scope and waits for already-authorized
  checkout leases to finish.
- The scope snapshots the exact `task.Repos` claim response. Later workspace
  changes and checkout-time settings refresh cannot widen it.
- The request body contains only an allowed URL and optional revision.
  Workspace, task, workdir, agent identity, default revision, and checkout
  layout remain daemon-derived.
- Cache warm-up is not authorization. Multi-repo tasks may warm every declared
  cache, but create a checkout only when the agent requests that exact URL.

### Effective policy selects the initial checkout layout

- Anthropic SRT plus Codex, Claude, Kimi, or Grok on macOS/Linux selects
  isolated metadata.
- Linux Codex remains isolated on its legacy and named-profile paths.
- macOS Codex named profiles and non-SRT Claude, Kimi, and Grok select linked
  metadata for fresh or still-linked checkouts.
- Once a checkout has isolated metadata, reuse keeps the safer layout even if a
  later task's policy would otherwise select linked metadata.
- No request field or environment variable can select a stronger daemon write
  capability or a different layout.

### Explicit revisions are bounded and fresh

- The accepted grammar is branch, tag, full repository-format object ID, exact
  GitHub `refs/pull/<n>/{head,merge}`, or exact GitLab
  `refs/merge-requests/<n>/{head,merge}`.
- Short IDs, revision expressions, options, wildcards, arbitrary namespaces,
  and internal Multica refs fail before readiness or network work.
- Explicit mutable names must resolve remotely and never fall back to stale
  cached names. A full object ID may resolve offline when already cached; an
  absent ID receives only one exact fetch attempt.
- Named-ref acquisition records the exact object ID advertised by `ls-remote`;
  full-object-ID acquisition retains the exact caller-requested ID. When remote
  acquisition is required, a daemon-generated transient ref serves only as a
  reachability root; checkout resolves the commit from the immutable ID. A
  concurrent rewrite of shared transient state can cause failure but cannot
  select a different commit.
- Finalization removes the transient reachability root on success, failure, or
  cancellation. A deletion failure fails the checkout visibly, and the next
  explicit checkout retries stale-root pruning.
- Default checkout intentionally preserves the older availability trade-off:
  a remote failure may use the cached default revision.

### Task-owned Git cannot become privileged input

- Fresh isolated checkouts have private metadata and private object files, with
  neither hardlinks nor alternates to the shared cache.
- Reused metadata is treated as hostile. Daemon-owned pending/final proofs live
  outside the task-writable root. Legacy identity is checked through a stable
  no-follow handle with task-Git protections; the tree enters quarantine before
  the full metadata walk or any mutating daemon Git operation.
- Daemon Git operating on task-owned metadata runs offline with inherited Git
  configuration, hooks, fsmonitor, replace refs, grafts, alternates, and lazy
  fetch disabled or scrubbed. Partial-clone hydration happens first under
  daemon credentials.
- Legacy isolated checkouts are privatized in place so local refs and commits
  survive. Identity-bound pending/final proofs make interruption retryable.
- Symlinks, special nodes, external redirects, excessive metadata, mismatched
  repository identity, and unproved legacy state fail closed.
- Cache bytes, modes, refs, configuration, hooks, and `git fsck` results remain
  unchanged after normal task authoring or hostile task-object mutation.

### Cancellation and errors do not widen trust

- Request cancellation and task cancellation jointly bound locks, refresh
  waits, Git, and transport helpers. Unix Git children share a process group;
  Windows retains its pre-existing top-level cancellation behavior.
- Final transient-ref deletion uses a short detached local-only cleanup window
  because a canceled context cannot clean its own reachability root. Capability
  revocation still waits for that bounded cleanup. A standalone deletion
  failure is internal; when joined with a primary failure it remains visible in
  diagnostics while the primary public classification is preserved.
- Public responses expose stable, concise classes for invalid input, missing
  ref, remote failure, cancellation, and internal failure. Raw remote stderr,
  cache paths, and bearer values remain private diagnostics.

## Corrections discovered during delivery

The original shape underestimated several security consequences:

- `--no-hardlinks` protects a fresh clone but says nothing about reused
  task-writable metadata. The durable boundary also needs quarantine,
  no-follow bounded inspection, daemon-owned identity proofs, safe Git config,
  and interruption recovery.
- Immediate token removal is insufficient once a handler has authenticated.
  Revocation must cancel and join active leases, while repository and workspace
  serialization must remain context-selectable.
- Validation is intentionally performed twice through one grammar owner: once
  before cold-cache readiness, and again at the materialization boundary. A
  parsed ref type was not exported merely to eliminate a cheap side-effect-free
  check.
- A partial-clone object probe can contact the promisor remote implicitly.
  Cached object-ID checks disable lazy fetch so the exact-fetch bound is real.
- A daemon-local mutex does not exclude a linked task that writes the same bare
  repository from another process. Explicit checkout therefore binds to the
  remote-advertised or caller-requested full object ID rather than trusting the
  shared transient ref's later value, and cleanup errors are observable instead
  of best effort.
- A complete hermetic host E2E for Kimi conflicts with its exact executable
  allowlist unless production policy is weakened or a backend bypass is added.
  The complete real-SRT `runTask`/checkout/revocation fixture therefore uses
  credential-free compiled Codex, Claude, and Grok protocol leaders; it was
  exercised on macOS at closure. Linux has deterministic four-provider
  endpoint/mode coverage, while its real-SRT row remained unexecuted because
  the required SRT binary was absent. Kimi has selector and endpoint/repocache
  coverage, hermetic managed-environment and native-protocol contracts, and an
  opt-in exact native/npm no-prompt snapshot test; it has no complete host row,
  and that opt-in snapshot was not executed during closure.

## Deliberate limits

- Quarantine removes a checkout from the runtime's writable pathname namespace,
  but it cannot revoke a file descriptor or cwd deliberately opened before the
  rename by a racing same-UID process. A different UID, container, or VM is the
  appropriate future boundary for that threat.
- This feature does not broker push or pull-request credentials, expose generic
  refspecs, call provider HTTP APIs, or make daemon-executed MCP/remote tools
  subject to SRT.
- A markerless legacy isolated checkout whose shared-inode identity disappeared
  after cache repack fails closed. Recovering its local refs may require manual
  intervention.

## Rejected alternatives

- **Make the bare cache writable:** enables cross-task ref, config, hook, lock,
  and object corruption.
- **Trust loopback or reuse `MULTICA_TOKEN`:** preserves a confused deputy and
  couples unrelated authority lifecycles.
- **Use hardlinks, alternates, `--shared`, or plain local clone semantics:**
  retains writable-inode or cache-lifetime coupling.
- **Fetch caller-controlled refspecs or wildcard review namespaces:** makes Git
  mutation and remote work unbounded.
- **Delete and recreate old isolated checkouts:** loses local refs and commits
  that task reuse intentionally preserves.
- **Admit a fake Kimi artifact for tests:** weakens the same final-spawn identity
  policy the SRT integration is meant to prove.
- **Start with Docker or a VM:** changes the outer filesystem boundary without
  defining task authorization, ref semantics, or cache ownership.

## Code and evidence map

| Concern | Production owner | Primary evidence |
| --- | --- | --- |
| Task capability and lease lifecycle | `server/internal/daemon/repo_checkout_capability.go`: `repoCheckoutCapabilityRegistry` | `repo_checkout_capability_test.go`, `health_test.go` |
| Authenticated endpoint and cold-cache readiness | `server/internal/daemon/health.go`: `repoCheckoutHandler`; `daemon.go`: `ensureAuthorizedRepoReady` | `health_test.go`, `repo_checkout_integration_test.go` |
| Policy-derived layout and runtime injection | `server/internal/daemon/daemon.go`: `repoCheckoutModeFor`, `runTask` | `daemon_test.go`, `srt_run_task_test.go` |
| Bounded revision grammar and acquisition | `server/internal/daemon/repocache/ref.go`: `ValidateCheckoutRef`, `parseRequestedRef`, `materializeRequestedRef` | `repocache/ref_test.go`, `repo_checkout_integration_test.go` |
| Isolated materialization | `server/internal/daemon/repocache/cache.go`: `Cache.CreateWorktree` | `repocache/cache_test.go`, `partial_clone_test.go` |
| Private reuse and safe task-owned Git | `server/internal/daemon/repocache/isolated_private.go`: `ensurePrivateObjectStore`, `scrubGitRevisionOverrides`, `verifyAndMarkPrivateObjectStore` | hostile/recovery cases in `repocache/cache_test.go` |
| Real runtime launch boundary | `server/internal/daemon/srt_launch.go`: `prepareAnthropicSRTLaunchSnapshot`; `daemon.go`: `runTask`; `server/pkg/sandbox/srt/bridge.go`: `bridgeLauncher` | `srt_run_task_integration_test.go`: `TestRealDaemonAnthropicSRTRuntimeCheckout`; `testdata/srt_checkout_helper/main.go` |
| Isolated Git under real SRT | `server/internal/daemon/repocache/cache.go`: `Cache.CreateWorktree`; `server/pkg/sandbox/srt/policy.go`: `NewPolicy` | `server/internal/daemon/repocache/srt_checkout_integration_test.go` |
| Kimi exact-artifact boundary | `server/pkg/agent/kimi_srt.go`: `ProbeKimiSRTCapability`; `server/internal/daemon/srt_launch.go` | `srt_launch_integration_test.go`: `TestPrepareAnthropicSRTLaunchSnapshotKimiRealVariantsNoPrompt` |
| Agent-visible contract | `server/internal/service/builtin_skills/multica-runtimes-and-repos/SKILL.md` | `server/internal/service/builtin_skills_test.go` |
