# Living handoff

## Current state

- Planning, Slice 01, and Slice 02 are complete.
- The worktree was inspected at `8e5e805ee` on `local/multica-dev`.
- `apps/web/next-env.d.ts` was already modified by the user and is outside this
  feature. Preserve it byte-identically and never stage it.

## Active pass

Slice 03 — private isolated checkout materialization.

## Next exact action

Read Slice 03 and the current isolated clone/reuse/migration paths, effective
sandbox policy selector, object-store fixtures, and checkout path derivation.
Implement policy-derived SRT isolation for the four providers, fresh private
objects without hardlinks or alternates, retryable v1 object privatization, and
strict task-workdir containment. Preserve non-SRT Linux Codex and linked
worktree behavior. Run the Slice 03 narrow/race/vet gates, obtain an independent
diff review and decision audit, update this handoff, and commit atomically.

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
- `go test ./internal/daemon/repocache -count=1` — passed with real local
  branch/tag/SHA-1/SHA-256/GitHub/GitLab ref fixtures, partial-clone coverage,
  cancellation, transient cleanup, and same-cache concurrency.
- `go test ./internal/daemon -count=1` — passed after context propagation and
  handler integration.
- `go test -race ./internal/daemon/repocache -count=1` — passed.
- `go vet ./internal/daemon/repocache ./internal/daemon` — passed.
- Windows and Linux amd64 repocache test binaries cross-compiled successfully.
- Slice 02 independent review found two medium issues (invalid refs reaching
  cold-cache readiness and uncancelable workspace refresh-lock waits). Both
  were repaired with pre-readiness validation and a context-select refresh
  gate; the follow-up high/medium review was clean.

## Blockers and environment gaps

- The external Claude planning lane was unavailable because repository-content
  disclosure to that CLI was not authorized. This does not block implementation.
- Linux NUC SRT availability must be checked during Slice 04; do not install
  missing prerequisites as part of this feature.

## Completed commits

- Slice 01 — `45897538b` (`feat(daemon): scope repo checkout to active tasks`).
- Slice 02 — bounded, cancellable exact ref acquisition (this slice commit).
