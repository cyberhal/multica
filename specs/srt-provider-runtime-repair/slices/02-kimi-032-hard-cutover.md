# Slice 02 — Kimi 0.32.0 hard cutover

## Contract unlocked

Only an exact Kimi Code 0.32.0 artifact proved by Slice 01—native for the current
SRT-supported platform or the official npm entrypoint—can construct a Kimi SRT
capability and reach final in-sandbox spawn. All 0.29.2 ownership is removed.

## Dependencies

Slice 01 must be accepted and its fixture reproducible.

## API seam and ownership

Primary owners:

- `server/pkg/agent/kimi_srt.go`
- `server/pkg/agent/kimi.go`
- `server/internal/daemon/execenv/kimi_state.go`
- Kimi tests and the Slice 01 fixture

Refactor `KimiSRTCapability` into one opaque exact-version capability with a closed
distribution variant. Its snapshot must carry:

- canonical executable path, size and digest;
- exact `0.32.0` version from one owner;
- native `GOOS/GOARCH` identity, or npm package root/manifest identity;
- the `RuntimeExecutableIdentity` passed to the final SRT target supervisor.

Generate the production identity table deterministically from Slice 01's canonical
fixture (for example `kimi_srt_contract_generated.go`) and add an in-sync test. The
runtime consumes compiled generated data; it does not decode test JSON at task time,
and no version/hash set is handwritten in parallel.

`ProbeKimiSRTCapability` resolves symlinks once, rejects non-regular/non-executable
targets, and admits exactly one of:

1. **Native:** bytes match the checked-in tuple for the running supported OS/arch.
2. **npm:** bytes match the checked-in `dist/main.mjs` identity and its containing
   non-symlink `package.json` matches the exact package/bin contract.

Revalidation before launch repeats the variant-specific checks and requires a
configured alias to resolve to the same canonical artifact. Neither variant executes
an unproved provider command to establish identity.

Make version ownership singular. `execenv` may validate the immutable version passed
by the capability, but it must consume the shared exact value rather than restating a
second literal owner.

## Production cutover

- Replace every `0.29.2` constant, fixture, test expectation, diagnostic and comment
  with the exact 0.32 contract. Delete `kimi-code-0.29.2-contract.json`.
- Rename generation-stamped helpers such as `selectKimi029PermissionOption` to a
  stable Kimi SRT owner. Do not retain aliases.
- Keep `kimi acp`, external-SRT-only launcher requirements, custom-arg rejection,
  exact initialize verification, MCP filtering, resume and prompt ordering.
- Keep state seeding bounded to `config.toml` and `credentials/`, writable-if-missing.
  Kimi 0.32 owns new sessions, indices, logs and caches under the selected
  `KIMI_CODE_HOME`.
- Do not migrate, rename, delete, version-marker-wrap or dual-read existing task/issue
  state. Present it as-is; a provider incompatibility fails normally.
- Canonical permission choices retain one-shot autonomous progress. Unknown,
  permanent-only or dynamic plan-review choices use the existing safe reject/fail
  behavior and must not hang an unattended turn.
- Update Kimi installation/operator copy to state exact 0.32.0 and both accepted
  official installation forms where SRT admission is documented.

## Runnable evidence

```bash
(cd server && go test ./pkg/agent -run 'Kimi.*SRT|Kimi.*Permission' -count=1)
(cd server && go test ./internal/daemon/execenv -run 'Kimi' -count=1)
(cd server && go test ./internal/daemon -run 'Kimi.*SRT|AnthropicSRT.*Kimi' -count=1)
(cd server && go test -race ./pkg/agent ./internal/daemon/execenv -run 'Kimi|StateSeed' -count=1)
```

## Required tests

- Exact native fixture for the running tuple passes; a one-byte/size change, wrong
  tuple, symlink swap and unsupported tuple fail before launch.
- Exact npm fixture passes; wrong manifest name/version/bin, changed manifest,
  changed entrypoint, alias drift and package-root swap fail before launch.
- Native and npm both produce final-spawn executable identity; a launcher lacking
  enforcement is rejected.
- 0.29.2, prerelease/build strings and old entrypoint digest are explicitly rejected.
- No `029`, `0.29.2` or old fixture reference remains under Kimi production/tests/docs
  (`rg` is an acceptance gate).
- Fresh and resumed fake ACP runs prove initialize/session/prompt ordering at 0.32.0.
- Exact initialize mismatch, missing resume capability and unexpected permission
  shapes fail before prompt or choose only an offered one-shot reject.
- Shared `config.toml`/`credentials/` are copied only when destination is missing;
  sessions/logs/cache are not imported and no migration artifact appears.
- A real local native 0.32 identity probe and an npm artifact probe pass without a
  model prompt under explicit `agentintegration` opt-in.

## Review tier

**High.** A false positive executes unverified bytes with unrestricted inner
permissions; a false negative disables a supported runtime. Require independent
supply-chain and launch-boundary review.

## Delegated decisions

- Internal enum/type names and generator/output file names.
- Test fixture builder layout.

The exact version, two variants, platform matrix, no compatibility/migration and
final-spawn binding are not delegated.

## Must stay green

- Shared runtime launcher, SRT identity and external diagnostics suites.
- Kimi legacy behavior when SRT is not selected, except that no new compatibility
  path may be added to make legacy 0.29 work under SRT.
- Resume, late-message, deliverable, usage and process cleanup behavior.

## Human feedback that would change this slice

Only a product decision to narrow/expand installation forms or restore old-version
compatibility changes the contract. The user has explicitly chosen the current hard
cut.
