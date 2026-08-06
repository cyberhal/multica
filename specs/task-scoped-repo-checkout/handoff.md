# Living handoff

## Current state

- Planning and Slices 01–03 are complete.
- The worktree was inspected at `8e5e805ee` on `local/multica-dev`.
- `apps/web/next-env.d.ts` was already modified by the user and is outside this
  feature. Preserve it byte-identically and never stage it.

## Active pass

Slice 04 — integrated checkout contract and conformance.

## Next exact action

Read Slice 04, the daemon fake-runtime SRT fixtures, checkout endpoint/ref
fixtures, and built-in runtime/repo skill. Add provider-neutral integrated
evidence for Codex, Claude, Kimi, and Grok without invoking paid CLIs; update
the agent-visible contract docs; run the feature-wide gates and the real helper
boundary on macOS and the passwordless Linux NUC; obtain final independent
security/diff review and decision audit before closing the spec.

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
- `go test ./internal/daemon/repocache ./internal/daemon -count=1` — passed
  after private checkout integration, including last-hardlink recovery,
  same-basename serialization, hostile Git metadata, bounded reads, private
  partial authentication, and replace/graft scrubbing.
- `go test -race ./internal/daemon/repocache ./internal/daemon -count=1` and
  `go vet ./internal/daemon/repocache ./internal/daemon` — passed.
- Linux and Windows amd64 daemon/repocache packages cross-built with
  `go test -exec=true` — passed.
- `MULTICA_RUN_SRT_INTEGRATION=1 go test -tags srtintegration
  ./internal/daemon/repocache -run
  TestRealSRTCanUseIsolatedCheckoutWithoutWritingCache -count=1` — passed on
  macOS. The real SRT helper could status/add/branch/commit, while cache config
  writes, cache-to-checkout hardlinks, and control-root writes were denied.
- Slice 03 independent review found marker/config trust, symlink/redirect,
  cross-repo race, interruption, lifecycle, partial-auth, and resource-bound
  issues during review. All actionable findings were repaired; final review
  was clean. The remaining pre-opened-fd boundary is recorded in `choices.md`.

## Blockers and environment gaps

- The external Claude planning lane was unavailable because repository-content
  disclosure to that CLI was not authorized. This does not block implementation.
- Linux NUC SRT availability must be checked during Slice 04; do not install
  missing prerequisites as part of this feature.
- A deliberately racing same-UID process may retain a writable descriptor
  opened before quarantine. Full revocation is deferred to the later
  different-UID/container/VM boundary requested by the user.

## Completed commits

- Slice 01 — `45897538b` (`feat(daemon): scope repo checkout to active tasks`).
- Slice 02 — `76cd04ca3` (`feat(daemon): bound requested repo refs`).
- Slice 03 — policy-derived private isolated checkout (this slice commit).
