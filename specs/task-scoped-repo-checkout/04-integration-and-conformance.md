# Slice 04 — Integrated checkout contract and conformance

Risk: **high**. This is the cross-runtime and cross-platform acceptance gate,
not a place to add another abstraction.

## Unlocks

The capability broker, bounded ref resolver, and private isolated materializer
operate as one daemon transaction for the four SRT runtimes, with documented
legacy behavior and reproducible macOS/Linux evidence.

## Production and documentation changes

1. Finish handler-to-capability-to-context-aware-repocache wiring and remove all
   obsolete protocol fields, mode env, task repo authority maps, helpers, stale
   comments, and tests. Do not retain adapters or dual owners.
2. Update:
   - `server/internal/service/builtin_skills/multica-runtimes-and-repos/SKILL.md`
   - `server/internal/service/builtin_skills/multica-runtimes-and-repos/references/runtimes-and-repos-source-map.md`
3. Describe the agent-visible contract rather than implementation internals:
   checkout is task-only, exact task repo URLs are available, explicit refs are
   bounded, and failure to resolve a remote ref is actionable.
4. Add deterministic daemon/fake-runtime integration fixtures for Codex,
   Claude, and Grok, plus production-selector/endpoint conformance for Kimi.
   They must not invoke real agent CLIs in the default suite.

## Integrated evidence

- For Codex, Claude, and Grok, a daemon-produced SRT task environment carries
  the local capability, reaches the daemon through the SRT loopback proxy, and
  gets daemon-selected isolated metadata. Kimi retains production-selector,
  real endpoint/repocache, managed-environment composition, protocol-contract,
  and opt-in exact-artifact snapshot evidence; the user explicitly accepted
  that its exact allowlist prevents a hermetic full-proxy fake from being a
  release blocker.
- Parent runtime return revokes the capability; no checkout or Git child remains
  active, and no transient cache ref survives.
- Default, branch, tag, full SHA, GitHub pull ref, and GitLab merge-request ref
  all select the expected commit through the real endpoint.
- A multi-repo task creates only the requested worktree while preserving current
  cache warm-up/context behavior for its other repos.
- Shared cache refs, configuration, hooks, object checksums/modes, and `git fsck`
  remain unchanged after normal Git authoring and hostile object mutation in the
  task checkout.
- Non-SRT snapshots prove Linux Codex remains isolated and macOS named-profile or
  other legacy providers retain linked worktrees.

## Platform validation

Run a credential-free real SRT boundary fixture locally on macOS and on the
passwordless NUC/Linux host. It launches a helper rather than a paid model,
performs authenticated `multica repo checkout`, then runs Git status/add/branch/
commit and cache-integrity assertions. If SRT or another declared prerequisite
is absent on a host, record that exact environment gap; do not install it or
claim the row passed.

## Final verification

At minimum:

```bash
cd server
go test ./internal/daemon/repocache ./internal/daemon ./cmd/multica ./pkg/sandbox/srt -count=1
go test -race ./internal/daemon/... ./cmd/multica/... ./pkg/sandbox/srt/... -count=1
go vet ./internal/daemon/... ./cmd/multica/... ./pkg/sandbox/srt/...
cd ..
git diff --check
```

Then run the repository-prescribed broader Go and `make check` gates
proportional to the final diff. Record macOS and NUC commands/results in
`handoff.md`, obtain an independent final security/diff review, audit choices,
and close/archive the spec only when no required work remains.
