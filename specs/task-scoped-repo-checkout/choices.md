# Decision ledger

This ledger records choices that future work inherits. It is not a commit log.

| ID | Decision | Why | Status |
| --- | --- | --- | --- |
| C-01 | Repair checkout before evaluating Docker, Gondolin, or a VM | An outer runtime does not define repo authorization, ref resolution, or cache ownership | locked by user |
| C-02 | Use a distinct random local bearer capability per task execution | Avoid coupling the server API token to daemon host-write authority | locked |
| C-03 | Hard-cut the local body to URL/ref and reject unknown fields | Daemon and CLI ship together; compatibility would preserve the confused deputy | locked |
| C-04 | Authorize exactly the claim response's `task.Repos` snapshot | Project tasks are already narrowed server-side; task scope must not expand later | locked |
| C-05 | Preserve checkout-time workspace settings refresh but separate it from authorization | Retains co-author toggle behavior without letting refreshed repos widen task scope | locked |
| C-06 | Select isolated layout from effective SRT policy, retaining legacy Linux Codex | Extends the real sandbox contract without changing unrelated runtimes | locked |
| C-07 | Use private object copies, no hardlinks, and no alternates | A writable hardlink can corrupt the shared cache; alternates keep lifetime coupling | locked |
| C-08 | Upgrade existing isolated checkouts in place with retryable atomic object replacement | New-clone safety alone leaves reused workdirs unsafe; recreation loses local refs/commits | locked |
| C-09 | Default fetch may use stale cache; every explicit mutable ref fails on remote failure | Preserves legacy default availability while preventing silently stale review targets | implemented in Slice 02 |
| C-10 | Support only typed branch/tag/full-ID and exact GitHub/GitLab review refs | Meets the issue workflow without generic refspec or wildcard acquisition | implemented in Slice 02 |
| C-11 | Join request and task cancellation into context-aware Git materialization | Daemon writes and locks must not outlive the authorizing task/request | implemented in Slice 02 |
| C-12 | Keep plain-text CLI errors with typed internal classification | Avoid unrelated public error-schema work while preventing sensitive diagnostic leakage | implemented in Slice 02 |
| C-13 | Revoke removes/cancels a capability and waits for already-authorized handler leases | Prevent parent task return from racing a daemon checkout that already passed authentication; Slice 02 adds prompt Git-child cancellation | implemented in Slice 01 |
| C-14 | Track checkout-settings refresh generation separately from cache presence | A background cache warm-up must not masquerade as the checkout-time settings refresh required for live co-author toggles | implemented in Slice 01 |

## Slice 02 decision audit

No Slice 02 choice needs user input or a redo. The implementation made the
following choices inside the boundaries the plan left open.

### Sound — medium confidence

#### A-02-01 — Map typed checkout failures to stable HTTP statuses

- **When:** Slice 02.
- **The choice:** If an agent asks for malformed revision syntax, the local
  endpoint returns 400; if the exact remote name is absent, 404; if the remote
  or credentials fail, 502; if the task or request is canceled, 408; and if
  Multica itself fails, 500. Each response is fixed text, while the detailed
  Git error remains only in daemon logs. The unbuilt alternative was to keep
  returning 500 for every case or expose Git stderr to make failures easier to
  distinguish.
- **The gap:** The spec required typed errors and non-sensitive plain text but
  did not assign HTTP status codes.
- **The reach:** CLI behavior, retry decisions, and future callers now inherit
  these local endpoint semantics.
- **Verdict:** **sound** — it makes actionable classes observable without
  leaking remote diagnostics, credentials, or cache paths.
- **Confidence:** medium; the exact status numbers are conventional but are an
  API choice the user did not explicitly make.

#### A-02-02 — Preserve Windows cancellation while adding Unix process groups

- **When:** Slice 02.
- **The choice:** On macOS and Linux, every Git command and the ssh or credential
  helpers it launches share a process group, so canceling checkout kills the
  group. Windows keeps Go's existing top-level `CommandContext` cancellation.
  The unbuilt alternative was to kill only Git everywhere, which can leave a
  transport helper running, or to introduce a new Windows job-object subsystem
  outside this macOS/Linux SRT slice.
- **The gap:** The plan required child termination but did not choose a
  cross-platform process-control mechanism.
- **The reach:** All repocache Git commands use this runner, including ordinary
  cache syncs; a future Windows sandbox pass may strengthen descendant cleanup
  without changing the checkout API.
- **Verdict:** **sound** — it closes the target-host leak and does not regress
  the previous Windows behavior or expand into an unrelated backend project.
- **Confidence:** medium because descendant cancellation on Windows remains a
  separate unverified concern.

### Sound — high confidence

#### A-02-03 — Use context-select gates for both repository and refresh waits

- **When:** Slice 02.
- **The choice:** Per-repository mutation serialization and per-workspace
  checkout-settings refresh use one-token channel gates. A waiting checkout
  selects between acquiring the token and its request/task cancellation. The
  unbuilt alternative was a normal mutex: safe for data, but a canceled task
  could remain stuck behind another checkout's long clone or refresh.
- **The gap:** The spec required cancellation to release waits but did not pick
  the synchronization primitive.
- **The reach:** Cache `Sync`, checkout materialization, daemon GC serialization,
  and concurrent settings refresh now rely on these gates remaining attached
  to stable cache/workspace objects.
- **Verdict:** **sound** — it preserves one-at-a-time mutation while making
  authorization revocation prompt and testable.
- **Confidence:** high.

#### A-02-04 — Validate twice through one grammar owner

- **When:** Slice 02 follow-up review.
- **The choice:** The HTTP handler calls repocache's public validator before
  readiness work, then `CreateWorktree` parses the same value again at the Git
  boundary. Both calls use the same private parser. The unbuilt alternative
  was to expose the parser's internal typed representation across packages,
  which would make the daemon depend on materializer internals, or to trust
  the handler and leave direct cache callers unguarded.
- **The gap:** The plan required rejection before network access and one ref
  authority but did not prescribe the package API.
- **The reach:** Cold-cache invalid requests cannot trigger refresh/clone, while
  tests and future non-HTTP callers still cannot bypass the grammar.
- **Verdict:** **sound** — duplicated validation cost is local and side-effect
  free; parsing rules remain single-owned.
- **Confidence:** high.

#### A-02-05 — Disable partial-clone lazy fetch while probing cached object IDs

- **When:** Slice 02.
- **The choice:** Before deciding that a full SHA is already cached, Git runs
  with `GIT_NO_LAZY_FETCH=1`. Only the subsequent exact fetch may contact the
  remote. The unbuilt alternative was a normal `rev-parse` in a partial clone,
  which can silently ask the promisor remote for the object and turn a cache
  check into an uncounted network attempt.
- **The gap:** The spec bounded missing-SHA acquisition to one exact fetch but
  did not name Git's partial-clone lazy-fetch behavior.
- **The reach:** SHA checkout remains bounded when workspace caches use
  `blob:none` or another promisor configuration.
- **Verdict:** **sound** — the implementation enforces the requested network
  bound rather than relying on full-clone test fixtures.
- **Confidence:** high.

#### A-02-06 — Finish transient cleanup under a detached 30-second local context

- **When:** Slice 02.
- **The choice:** If cancellation arrives after an exact fetch created a
  `refs/multica/checkouts/*` ref, deletion uses a fresh 30-second context and
  performs no network work. The handler and capability lease do not finish
  until deletion returns. The unbuilt alternative was to reuse the canceled
  context, which would guarantee cleanup never starts, or leave the ref for a
  later opportunistic prune.
- **The gap:** The spec simultaneously required prompt cancellation, cleanup on
  cancellation, and no checkout work beyond task return; it did not define how
  the final local cleanup obtains time to run.
- **The reach:** Interrupted tasks do not accumulate reachability roots in the
  shared cache, and task return still waits for the bounded cleanup.
- **Verdict:** **sound** — it reconciles cancellation with deterministic cleanup
  without extending credentials or remote access.
- **Confidence:** high.

#### A-02-07 — Make branch-collision retries unique within a process

- **When:** Slice 02 refactor cleanup.
- **The choice:** A retry suffix combines nanosecond time with an atomic counter.
  The previous seconds-only suffix could collide when one task checked out the
  same repository at several exact refs in one second. The unbuilt alternative
  was to keep the old behavior and make the new pseudo-ref tests artificially
  wait between requests.
- **The gap:** The plan required concurrent exact checkouts not to cross
  commits, but did not specify retry naming.
- **The reach:** Repeated checkout of one cached repository no longer depends on
  wall-clock spacing; the existing `agent/<agent>/<task>` prefix remains.
- **Verdict:** **sound** — it removes a timing accident without changing the
  normal branch name or user-facing workflow.
- **Confidence:** high.

## Slice 03 decision audit

No remaining high- or medium-severity implementation defect was found in the
final independent review. The checkout-only boundary intentionally leaves one
container/VM concern visible instead of claiming stronger isolation than it
provides.

### Sound — high confidence

#### A-03-01 — Keep checkout control state with the task root

- **The choice:** Fresh staging, reuse quarantine, and final/pending ownership
  proofs live in a daemon-controlled sibling of the task workdir. The location
  is on the checkout filesystem, outside the runtime writable root, and is
  removed with the task root. Checkout-path locks count holders and waiters and
  delete their entry after the last release or cancellation.
- **Alternatives:** Put staging and proofs under the bare cache, assume cache
  and workdir share a mount, or retain one lock/marker forever per task path.
- **Consequence:** Publication and recovery use atomic rename even when the
  cache is on another volume, without leaking memory keys or marker inodes for
  historical task paths.
- **Verdict:** **sound** — it gives the state one lifecycle owner and prevents
  different repositories with the same basename from both reporting success.

#### A-03-02 — Treat task-owned Git as offline, executable input

- **The choice:** Before touching task metadata, partial-clone trees are
  hydrated in the daemon-owned cache with the daemon credential environment.
  Task-owned Git then has no inherited `GIT_*`, system/global config, hooks,
  fsmonitor, replace objects, or lazy fetch. Local config is rebuilt from a
  same-filesystem `git init` probe plus an exact daemon allowlist; replace refs
  and grafts are removed.
- **Alternatives:** Carry credential helpers and global config into privileged
  Git operations on task files, or let checkout/reset lazy-fetch from origin.
- **Consequence:** Private partial repositories retain daemon authentication,
  while task config cannot turn a local checkout operation into code execution,
  alternate object resolution, or a different authorized tree.
- **Verdict:** **sound** — the daemon-only URL-rewrite fixture proves the
  credential seam without exposing it to task-owned Git.

#### A-03-03 — Validate and privatize before privileged reuse

- **The choice:** Reuse first moves the stable `O_NOFOLLOW`-opened root into
  quarantine, then performs a context-aware, bounded no-follow walk over
  `.git`. Symlinks, special nodes, case variants of `commondir`, alternates,
  and HTTP alternates are rejected. Metadata reads are capped at 1 MiB. A v1
  object store is copied file-by-file with fsync and atomic replacement, then
  full-fscked before a daemon-owned final proof is written.
- **Alternatives:** Maintain a blacklist of executable config keys, trust a
  task-side marker, copy only currently shared objects, or recreate the repo
  and lose local refs.
- **Consequence:** The first v1 reuse is proportional to the object store and
  unusual task-local Git customizations fail closed, but cache inodes, refs,
  modes, and object bytes cannot be mutated through the published checkout.
- **Verdict:** **sound** — tests cover hostile reflog symlinks, path redirects,
  oversized sparse metadata, hardlink mutation, and local-commit preservation.

#### A-03-04 — Use pending proof for the last-hardlink interruption window

- **The choice:** After legacy identity is proven but before the first object
  replacement, write an identity-bound pending proof. A retry may use it when
  every former hardlink is already private but fsck/final proof did not finish.
- **Alternatives:** Require one shared inode forever, or accept task-writable
  config alone as ownership proof.
- **Consequence:** Cancellation or crash after the final replacement remains
  retryable without weakening repository identity.
- **Verdict:** **sound** — the exact last-hardlink-before-marker window has a
  deterministic regression fixture.

### Deliberately fail closed — medium confidence

#### A-03-05 — Do not adopt an unproved legacy checkout after cache repack

- **The choice:** A genuine pre-proof v1 checkout still needs an object inode
  shared with the authorized cache. If cache GC/repack already removed every
  matching path and no pending/final proof exists, checkout refuses adoption.
- **Alternatives:** Trust task-writable legacy config and origin, or delete and
  recreate the checkout.
- **Consequence:** This rare legacy state may require manual recovery of local
  refs/commits.
- **Verdict:** **sound for the current security boundary** — fail-closed identity
  is safer than silently taking ownership of an arbitrary same-name directory.

### Deferred boundary — accepted by user

#### A-03-06 — Quarantine does not revoke already-open file descriptors

- **The choice:** Treat removal from the runtime-writable pathname namespace as
  the checkout-only boundary. Do not claim that rename revokes a file or
  directory descriptor opened by a deliberately racing background process.
- **Alternatives:** Pause the runtime, perform checkout before runtime launch,
  run daemon Git under a different UID, or use a container/VM boundary.
- **Consequence:** Static and pathname races are covered, but a hostile process
  that deliberately pre-opens writable descriptors could still interfere with
  quarantined inodes on platforms where the sandbox does not re-check writes.
- **Verdict:** **deferred by user** — Docker/VM was explicitly left for a later
  pass. Future docs must not describe this slice as protection from every
  actively racing same-UID process.

## Slice 04 decision audit

### Locked by user

#### A-04-01 — Require full host E2E for Codex, Claude, and Grok

- **When:** Slice 04.
- **The choice:** Compiled credential-free Codex, Claude, and Grok leaders each
  prove the full daemon-produced environment, real SRT loopback, CLI checkout,
  isolated Git authoring, cache integrity, and parent-return revocation path.
  Kimi is not a required full host E2E. It remains in the four-provider
  production-selector and real endpoint/repocache fixture, managed-environment
  composition test, native protocol contracts, and opt-in admitted-artifact
  snapshot.
- **The gap:** Kimi's exact production artifact identity contract makes a
  hermetic fake incompatible with a complete host E2E unless the test weakens
  production policy, adds a backend bypass, or runs a real provider turn.
- **Alternatives:** Add a daemon backend factory used only by tests, weaken
  Kimi's production executable allowlist to admit a fake, or resolve ambient
  user-installed CLIs in the default suite.
- **The reach:** Future checkout changes must keep all three full host rows and
  the Kimi contract composition without a second production abstraction, paid
  model calls, or a runtime-identity escape hatch.
- **Verdict:** **locked by user** — the user explicitly said validation of the
  other three runtimes is sufficient after the Kimi constraint was explained.
- **Confidence:** high.

### Sound — medium confidence

#### A-04-03 — Keep the task brief generic and the ref grammar single-owned

- **When:** Slice 04.
- **The choice:** The routine task brief says `--ref <revision>`. The built-in
  runtime/repository skill and source map own the detailed branch, tag, full
  object ID, exact GitHub PR, and exact GitLab MR grammar and its rejection
  rules.
- **The gap:** The spec required the built-in skill to document the grammar but
  did not decide how much of it to repeat in every task brief.
- **Alternatives:** Copy the complete grammar into each task brief in addition
  to the built-in skill.
- **The reach:** Prompt size and cache stability remain bounded, and future ref
  grammar changes retain one detailed documentation owner. Agents must consult
  that skill when they need the exact accepted forms.
- **Verdict:** **sound** — the brief exposes the capability without duplicating
  a matrix that could drift from its authoritative runtime guidance.
- **Confidence:** medium because discoverability depends on the built-in skill
  remaining present in the task environment.

## Planning provenance

- Fewest-slices draft: favored three coarse passes and found the hardlink gap.
- Risk-first draft: found endpoint path containment and cancellation hazards.
- Seam-quality draft: removed duplicate task repo authority and separated cache
  readiness, policy selection, and ref materialization ownership.
- Mixed-family Claude planning was unavailable because external repository
  disclosure was not authorized for this turn. No workaround was attempted.
