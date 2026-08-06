# Living handoff

## Current state

- Planning and Slice 01 are complete.
- The worktree was inspected at `8e5e805ee` on `local/multica-dev`.
- `apps/web/next-env.d.ts` was already modified by the user and is outside this
  feature. Preserve it byte-identically and never stage it.

## Active pass

Slice 02 — bounded daemon-owned ref acquisition.

## Next exact action

Read Slice 02 and the current `repocache.CreateWorktree`, Git command helpers,
fetch/ref resolution, partial-clone fixtures, and requested-ref tests. Implement
one context-aware Git materializer with the locked typed ref grammar and
transient-ref lifecycle. Do not change isolated clone ownership/layout until
Slice 03. Run the Slice 02 narrow/race/vet gates, obtain an independent diff
review, update this handoff and decision ledger, and commit Slice 02 atomically.

## Verification evidence

- `go test ./internal/daemon ./cmd/multica ./internal/service -count=1` — passed.
- `go test -race ./internal/daemon ./cmd/multica -count=1` — passed.
- focused capability, checkout handler/CLI, settings-race, and SRT runTask tests
  — passed.
- `go test ./internal/service -run TestRuntimesAndReposSkillCoversClaimAndCheckoutChain -count=1` — passed.
- `go vet ./internal/daemon ./cmd/multica ./internal/service` — passed.
- Independent risk-first diff review found three issues (in-flight revoke,
  cache-warmup settings race, stale built-in source map); all were repaired and
  the follow-up review was clean.

## Blockers and environment gaps

- The external Claude planning lane was unavailable because repository-content
  disclosure to that CLI was not authorized. This does not block implementation.
- Linux NUC SRT availability must be checked during Slice 04; do not install
  missing prerequisites as part of this feature.

## Completed commits

- Slice 01 — task-scoped checkout capability broker (this slice commit).
