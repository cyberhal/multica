---
title: Task-scoped repository checkout
type: security
date: 2026-08-06
feature: task-scoped-repo-checkout
status: planned
---

# Task-scoped repository checkout

## Outcome

Multica will keep the shared bare repository cache daemon-owned while allowing
Codex, Claude Code, Kimi Code, and Grok Build CLI tasks selected for Anthropic
Sandbox Runtime (SRT) to work with normal task-local Git metadata. The local
checkout endpoint becomes a task-scoped broker rather than a parameter
forwarder, and requested branches, tags, full object IDs, and exact GitHub or
GitLab review refs are resolved by bounded daemon-owned Git operations.

This is the checkout-side repair agreed before considering Docker, Gondolin, or
a VM. Those execution backends remain separate future work.

## Problem

The existing Linux Codex repair creates an isolated local clone so the Git
metadata directory lives under the task workdir. Extending only its provider
check would leave four structural problems:

1. `/repo/checkout` is unauthenticated and trusts caller-provided workspace,
   task, workdir, agent, and checkout-mode fields, allowing a sandboxed process
   to direct daemon writes outside its task scope.
2. isolated clones use `git clone --local`, whose object files are hardlinked
   to the shared bare cache by default; task-local writes can therefore damage
   the cache inode.
3. requested refs are resolved only from the ordinary cached refspec, so exact
   pull-request and merge-request refs are absent unless another operation
   happened to fetch them.
4. checkout mode is selected from `provider == codex && GOOS == linux`, not
   from the effective sandbox policy already resolved by the daemon.

## Locked decisions

### Checkout authority

- Each task execution receives a new 256-bit random local checkout capability.
  The daemon registry indexes only its SHA-256 digest and revokes it when the
  parent runtime process returns, including early failure and cancellation.
- The capability is independent from the server-facing `MULTICA_TOKEN`. It is
  exposed to the task as `MULTICA_REPO_CHECKOUT_TOKEN` and sent only as an
  `Authorization: Bearer` header to the local daemon.
- The request body is a hard cut to `{url, ref}`. Unknown fields, oversized
  bodies, trailing JSON, missing authentication, and expired authentication
  fail before cache access. There is no old/new wire compatibility shim.
- The capability snapshots the exact `task.Repos` list supplied by the claim
  response. That list is already narrowed to project repositories when a
  project owns `github_repo` resources and otherwise contains the workspace
  repositories. A task cannot discover or checkout another repo added to the
  workspace after it starts.
- Workspace ID, task ID, canonical workdir, agent name, default ref, and
  checkout mode are daemon-owned active-task state. The caller can choose only
  an allowed URL and an optional explicit ref.
- Repository readiness is no longer an authorization oracle. Early task repo
  synchronization remains a cache warm-up; an authenticated checkout fills an
  authorized cold cache synchronously. The existing checkout-time workspace
  settings refresh remains so a co-author setting changed during a running
  task retains its current behavior.

### Checkout layout and cache ownership

- `anthropic-srt` on macOS or Linux selects isolated Git metadata for all four
  supported providers: `codex`, `claude`, `kimi`, and `grok`.
- The existing non-SRT Linux Codex isolated behavior is preserved. macOS Codex
  named permission profiles and all other non-SRT providers keep their current
  linked-worktree behavior.
- Fresh isolated clones use `--no-hardlinks` and no alternates. A task checkout
  must share neither writable Git metadata nor Git object inodes with the bare
  cache.
- Existing v1 isolated checkouts are upgraded in place without losing local
  refs or commits. The migration atomically replaces each regular file under
  `.git/objects` with a private copy, rejects symlinks or unexpected node types,
  is safe to retry after interruption, verifies the repository before stamping
  a versioned private-object marker, and never writes through the old inode.
- A fresh or reused checkout target must be one safe daemon-derived basename
  directly below the canonical task workdir. Empty, `.`, `..`, separator,
  absolute, escaping, symlink-leaf, and mismatched checkout identities fail
  before destructive Git commands run.

### Requested refs

- No explicit ref keeps current compatibility: ordinary default-branch fetch
  may fall back to a stale cached snapshot when the remote is unavailable.
- Explicit mutable refs never silently use stale state. Branches, tags, and
  pseudo-refs are inspected and fetched exactly; a remote/auth/network failure
  is an actionable checkout failure.
- Accepted forms are:
  - an unqualified valid branch or tag name, with branch winning an exact
    branch/tag name collision;
  - `refs/heads/<name>` and `refs/tags/<name>`;
  - a full SHA-1 or SHA-256 object ID matching the repository object format;
  - `refs/pull/<positive-decimal>/{head,merge}`;
  - `refs/merge-requests/<positive-decimal>/{head,merge}`.
- Short object IDs, option-like values, wildcards, revision expressions,
  control characters, internal `refs/multica/*`, and arbitrary namespaces are
  rejected before Git starts.
- Full object IDs already present and peelable to a commit are accepted without
  network access. A missing full object ID gets one exact fetch attempt; some
  servers disallow this, which is reported without broadening the fetch.
- Exact remote acquisition uses a daemon-generated transient ref below
  `refs/multica/checkouts/`, resolves it to an immutable commit, keeps it alive
  through branch/worktree materialization, and deletes it on every normal,
  error, and cancellation path. Stale transient refs from an interrupted daemon
  are pruned opportunistically under the existing per-repository lock.
- No provider API client and no `refs/pull/*` or
  `refs/merge-requests/*` wildcard fetch is introduced.

### Cancellation and diagnostics

- The HTTP request context and active task context jointly bound checkout work.
  Context reaches every Git child started for materialization; the existing
  per-command timeout remains a maximum rather than outliving a cancelled task
  or the CLI request.
- Internal typed errors distinguish invalid input, unauthorized repo, missing
  remote ref, remote/auth failure, cancellation, and materialization failure.
  Responses remain concise plain text for CLI compatibility and never expose a
  capability, bare-cache path, or untrusted remote diagnostic.

## Slice graph

```text
01 task capability broker ───────────────┐
                                         ├── 04 integration, docs, conformance
02 bounded ref acquisition ────────┐     │
                                   ├── 03 private isolated materialization ─┘
01 task capability broker ─────────┘
```

Slice 01 and Slice 02 can be implemented independently. Slice 03 consumes the
trusted scope and context-aware ref materializer. Slice 04 is the integrated
security and runtime gate.

| Slice | Contract | Risk | File |
| --- | --- | --- | --- |
| 01 | Only an active task capability can request checkout, and all authority is daemon-derived | High | [01-capability-broker.md](01-capability-broker.md) |
| 02 | Explicit refs resolve to one immutable commit through bounded, cancellable Git operations | High | [02-bounded-ref-acquisition.md](02-bounded-ref-acquisition.md) |
| 03 | Effective policy chooses layout and isolated checkouts cannot mutate shared cache state or inodes | High | [03-private-isolated-checkout.md](03-private-isolated-checkout.md) |
| 04 | Four SRT providers and preserved legacy paths satisfy the integrated contract on macOS and Linux | High | [04-integration-and-conformance.md](04-integration-and-conformance.md) |

## Feature-wide acceptance

- SRT tasks for Codex, Claude, Kimi, and Grok receive a task-local `.git`
  directory and can run `git status`, `git add`, create a branch, and commit.
- No request-controlled field can change checkout workspace, task, workdir,
  agent identity, mode, or repo allowlist.
- Capabilities are independent per execution, expire at parent-runtime return,
  and cannot cross task or repo boundaries.
- Default branch, branch, tag, full SHA, GitHub pull ref, and GitLab merge-request
  ref select the intended immutable commit with bounded remote work.
- A hostile task-side object chmod, overwrite, or deletion cannot change cache
  bytes, modes, refs, configuration, hooks, or `git fsck` result.
- Existing partial-clone, isolated-reuse, linked-to-isolated migration,
  co-author hook, branch naming, and non-SRT linked-worktree tests remain green.
- A multi-repo task still warms configured caches as today but creates a
  checkout only for each URL the agent explicitly requests.
- Docker, VM, Gondolin, daemon-executed MCP/remote-tool restrictions, push/PR
  credential brokering, and generic arbitrary refspecs are absent from the diff.
- The pre-existing user edit to `apps/web/next-env.d.ts` remains byte-identical
  and outside every commit.

## Review strategy

Every slice is security-relevant. Each implementation commit requires its
narrow test gate, a fresh independent diff review, and a decision audit before
the next dependent slice. Final integration requires race tests, `go vet`,
repository checks proportional to the diff, and real SRT boundary validation
without invoking paid model tasks.

Planning used three independent drafts: fewest-slices, risk-first, and
seam-quality. The requested mixed-family Claude planning lane was not available
because the execution reviewer did not authorize sending repository contents to
an external Claude CLI in this turn; the seam-quality draft therefore used the
current model family and recorded the limitation rather than bypassing it.

## Scope firewalls

- Do not add or prepare a Docker, VM, Gondolin, or generic sandbox backend.
- Do not make `.repos` or a bare cache writable by SRT.
- Do not change the Codex named permission-profile contract.
- Do not redesign cache warm-up into lazy multi-repo discovery.
- Do not add GitHub/GitLab HTTP APIs, wildcard review-ref fetching, push
  credentials, or daemon-mediated Git authoring commands.
- Do not retain the unauthenticated endpoint, old body fields, mode env, task
  URL maps, or a second checkout authority for compatibility.
- Do not turn the local capability into a general daemon API credential.

## Rejected alternatives

- **Shared cache as an SRT writable root:** permits cross-task ref, lock, hook,
  configuration, and object damage and repeats the boundary rejected by the
  upstream Linux Codex repair.
- **Trust loopback, task IDs, cwd, or daemon-looking environment values:** all
  are caller-controlled inside the task and preserve the confused deputy.
- **Reuse `MULTICA_TOKEN`:** couples a server API credential to a new local
  host authority and unnecessarily increases the credential's value.
- **Keep hardlinks because Git objects are normally immutable:** a process with
  ownership of the task-side inode can chmod and overwrite the shared inode.
- **Use alternates or `--shared`:** retains cache lifetime and garbage-
  collection coupling and does not meet private-object ownership.
- **Fetch a raw caller string or all review refs:** makes the mutation scope and
  refspec grammar unbounded.
- **Recreate old isolated checkouts:** discards user-created refs and local
  commits that the current reuse contract deliberately preserves.
- **Start with Docker/VM:** an outer runtime does not define repo authorization,
  requested-ref semantics, or daemon/cache ownership.

## Upstream context

- [Issue #2925](https://github.com/multica-ai/multica/issues/2925) records the
  linked-worktree Git metadata failure under a restricted Codex runtime.
- [PR #5575](https://github.com/multica-ai/multica/pull/5575) introduced the
  current Linux Codex isolated checkout while leaving other providers alone.
- [PR #5772](https://github.com/multica-ai/multica/pull/5772) repaired partial
  clone/promisor behavior in that isolated path.
- [Issue #6153](https://github.com/multica-ai/multica/issues/6153) requests
  reachable full SHA and pull-ref support with bounded fetching and actionable
  errors.
- [Issue #6449](https://github.com/multica-ai/multica/issues/6449) identifies
  effective sandbox policy, rather than provider/OS alone, as the layout seam.

## Living implementation state

The durable decision ledger is [choices.md](choices.md). The current pass,
verification evidence, blockers, and exact continuation command belong in
[handoff.md](handoff.md); neither document is a changelog.

## Next Agent Prompt

Read `AGENTS.md`, `CLAUDE.md`, this README, `choices.md`, and `handoff.md` in
full. Preserve the user's existing `apps/web/next-env.d.ts` edit. Implement the
first incomplete slice only, maintain one checkout authority and one ref
materializer, run its narrow and race gates, obtain an independent review, log
material implementation choices, commit the slice atomically, and update
`handoff.md` with the next exact action. Do not add compatibility shims,
provider API clients, wildcard fetches, shared-cache write access, or any
Docker/VM work.
