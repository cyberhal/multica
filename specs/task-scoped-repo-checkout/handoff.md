# Living handoff

## Current state

- Planning and Slices 01–03 are committed; Slice 04 implementation and platform
  validation are complete at `8c7bb6c98` plus the current uncommitted slice.
- `apps/web/next-env.d.ts` was already modified by the user and is outside this
  feature. Preserve it byte-identically and never stage it.

## Active pass

Slice 04 — atomic commit and spec closeout.

## Next exact action

Commit Slice 04 without staging `apps/web/next-env.d.ts`, then archive this
spec.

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
- `go test ./internal/daemon/repocache ./internal/daemon ./cmd/multica
  ./pkg/sandbox/srt -count=1` — passed on macOS.
- `go test -race ./internal/daemon/... ./cmd/multica/...
  ./pkg/sandbox/srt/... -count=1` and the matching `go vet` command — passed.
- `go test ./internal/service -count=1` and `bash scripts/test-go.sh` — passed.
  The latter is the repository-wide Go gate with ambient agent CLI execution
  blocked. Full `make check` was not run because its TypeScript, database,
  service-start, and Playwright stages do not exercise this Go/embedded-skill
  diff.
- The deterministic endpoint fixture passes for Codex, Claude, Kimi, and Grok
  on macOS and Linux. It runs status/branch/add/commit against private metadata
  and proves a two-repo task materializes only the requested checkout.
- A second real-handler/real-repocache fixture proves default, branch, tag,
  cached full SHA, exact GitHub pull, and exact GitLab merge-request refs select
  their expected commits and leave no transient checkout refs.
- The regression fixture was falsified by temporarily restoring Codex-only SRT
  isolation: Claude, Kimi, and Grok failed on linked `.git`; restoring the
  production policy made all four pass.
- Codex, Claude, and Grok production snapshot fixtures preserve the checkout
  capability and `127.1` daemon route, and each now proves the complete real-SRT
  `runTask` and parent-return revocation chain. Kimi's managed-state layering is
  covered hermetically, while its complete snapshot row remains opt-in on an
  exact admitted artifact and compiles/skips cleanly under `agentintegration`.
- `MULTICA_RUN_SRT_INTEGRATION=1 go test -tags=srtintegration
  ./internal/daemon -run TestRealDaemonAnthropicSRTRuntimeCheckout -count=1 -v`
  — passed on macOS outside the enclosing Codex sandbox for Codex, Claude, and
  Grok. Each daemon-produced SRT environment ran a compiled credential-free
  protocol leader, invoked a real built `multica repo checkout` through the
  proxy-routable loopback, authored a commit, could not write cache
  config/control state, left cache refs and fsck clean, and could not reuse the
  token after parent return.
- On `nuc` (Linux amd64, Go 1.26.5), the four-provider endpoint/mode fixture
  passed. The real SRT row is an exact environment gap: the resolver reports
  `anthropic-srt requires @anthropic-ai/sandbox-runtime@0.0.67 on daemon PATH:
  executable "srt" not found`. No dependency was installed.
- Final independent security/diff review was clean. It rechecked the three
  provider protocol helpers, complete real-SRT checkout/revocation chain,
  Kimi evidence boundary, default target packages, tagged compilation, format,
  and diff hygiene.

## Blockers and environment gaps

- Kimi's exact executable allowlist prevents a hermetic fake from entering its
  production SRT snapshot, while running the admitted real CLI through a full
  turn would violate the no-real/no-paid-agent boundary. The user explicitly
  accepted full SRT-proxy validation of Codex, Claude, and Grok only; Kimi's
  production mode+endpoint and snapshot/protocol composition remains covered.
- The external Claude planning lane was unavailable because repository-content
  disclosure to that CLI was not authorized. This does not block implementation.
- Linux NUC real SRT validation is blocked only by the declared missing
  `@anthropic-ai/sandbox-runtime@0.0.67` / `srt` executable. Deterministic Linux
  checkout conformance passed; no dependency was installed.
- A deliberately racing same-UID process may retain a writable descriptor
  opened before quarantine. Full revocation is deferred to the later
  different-UID/container/VM boundary requested by the user.

## Completed commits

- Slice 01 — `45897538b` (`feat(daemon): scope repo checkout to active tasks`).
- Slice 02 — `76cd04ca3` (`feat(daemon): bound requested repo refs`).
- Slice 03 — `8c7bb6c98` (`feat(daemon): isolate task checkout metadata`).
