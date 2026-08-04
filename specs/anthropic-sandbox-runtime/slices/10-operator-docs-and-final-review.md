# Slice 10 — Operator docs and final review

**Status:** implementing — operator README complete; repository checks and feature-wide final review pending

**Depends on:** Slice 09

**Unlocks:** feature completion and `close-spec`.

## Contract unlocked

An operator can install the prerequisites independently, select the correct local policy, understand the exact guarantee/failure mode, and diagnose unsupported hosts without reading code. The integrated feature receives one high-risk, feature-wide review against the same behavioral evidence.

## Documentation owner and scope

Update the root `README.md` as the mandatory operator source. Update an existing runtime/install doc only if the repository already treats it as an authoritative duplicate; do not create a command/flag matrix in multiple places.

README must document:

- explicit opt-in local config shape and `multica config set` examples;
- supported providers: Codex, Claude Code, Kimi Code, Grok Build CLI;
- supported platforms: macOS/Linux; Windows fail-closed unsupported;
- Codex choice between `anthropic-srt` and `codex-permission-profile`, never nested;
- default-absent `legacy` behavior and removal of `MULTICA_CODEX_PERMISSION_PROFILE` with no shim/migration;
- what SRT wraps and the exclusion for daemon-executed MCP/remote tools;
- external git-mcp-server ownership of source `.git` mutation;
- broad reads + open network residual exfiltration risk;
- mandatory protected paths and unsupported raw UDP/unproxied protocols;
- actionable probe/troubleshooting commands and no-fallback behavior.

### Dependency section

Only document installation; do not add downloader/bootstrap/update code.

- All platforms: Node.js `>=20.11`; globally installed `@anthropic-ai/sandbox-runtime@0.0.67` exposing `srt` on the daemon PATH; POSIX `which` available on that same trusted PATH.
- macOS: system `sandbox-exec` plus `ripgrep` (`rg`).
- Linux: `bubblewrap` (`bwrap`), `socat`, `ripgrep` (`rg`), supported x86_64/arm64 SRT seccomp assets, and working unprivileged user namespaces.
- Linux notes: Ubuntu 24.04+ AppArmor user-namespace restriction and nested/container environments may make the strict policy unavailable; Multica does not change host security settings or enable SRT's weaker nested mode.
- The user installs every dependency before selecting SRT. Capability output tells what is missing; Multica never runs npm/brew/apt/dnf/pacman automatically.

Pin the exact tested SRT version and date. Do not claim a semver range until Slice 00/01 evidence covers it.

## Documentation checkpoint — 2026-08-04

- Root README now documents the exact `0.0.67` dependency contract, Node/platform packages, daemon-PATH ownership, provider/default config JSON and copyable `config set/show` examples.
- The boundary text states broad-read/open-proxied-network exfiltration risk, mandatory protected paths, Git MCP ownership, daemon-executed tool exclusion, no direct/UDP guarantee, no fallback, and the accepted macOS marker-scrub/double-fork residual.
- `docs/codex-sandbox-troubleshooting.md` now identifies all three mutually exclusive Codex choices and points to the README rather than duplicating SRT mechanics.
- CLI config tests and daemon readiness/log-redaction tests match the documented keys and safe telemetry. No installation or host-security mutation code was added.

## Runnable artifact

README commands must be copyable against a temporary Multica profile. Verification commands:

```bash
git diff --check
make test
make check
```

Run the tagged macOS/Linux SRT matrix from Slice 09 and preserve its summarized evidence in the spec handoff. Dependency-missing examples use controlled PATH fixtures; do not uninstall the user's tools.

## Final review gate

Perform one complete high-risk review of the integrated diff, not only per-slice reviews:

1. Run `refactor-clean` over the final shape: one selector, path owner, launcher, SRT adapter and provider policy owner; remove transitional adapters immediately.
2. Run one independent diff-review lane appropriate to high-risk security/process code.
3. Run documentation review so README claims match real probe/smoke behavior exactly.
4. Re-run the full config/failure/provider/platform matrix after any review fix.

The final verdict must explicitly search for:

- any `exec.CommandContext` task-runtime bypass in the four providers;
- nil/direct fallback from an explicit SRT selection;
- SRT + named/legacy nested ownership;
- user/project/custom-env paths entering `allowWrite`;
- broad real HOME/env root/gitdir/Unix-socket grants;
- mutable bridge/module/control policy;
- prompt bytes before SRT readiness;
- orphaned descendants/proxies after cancellation;
- secrets/full paths/commands in logs;
- README promises not backed by macOS and Linux evidence.

## Verification gates

- A fresh operator can identify/install dependencies and set per-provider/default policies from README alone.
- Every documented command/key/value matches Slice 02 implementation and tested `config show` output.
- README distinguishes “proxy-mediated open network” from arbitrary UDP/direct connectivity and states the all-read exfiltration risk plainly.
- Missing dependency/Windows/unsupported-provider troubleshooting matches actual error text closely enough to act without source inspection.
- No installer, vendored SRT/Node, package publication workflow, database/frontend setting or migration appears in the diff.
- `make test`, `make check`, tagged real SRT smokes and `git diff --check` pass; any unavailable real-provider credential smoke is marked incomplete rather than silently skipped in the final verdict.
- `apps/web/next-env.d.ts` is byte-identical to the user's pre-feature dirty state.

## Provisional review tier

**High.** Concrete risk: this slice signs off a cross-platform OS security boundary. A clean local unit suite is insufficient if documentation, daemon branches or real SRT behavior disagree.

## Decisions delegated to the implementer

- README section placement and concise prose style.
- Whether to link upstream distro install commands or show them inline.
- Exact independent reviewer/tool chosen by the repository's risk-tiered workflow.

No discretion is delegated over the dependency list, supported scope, security caveats, final matrix or honest reporting of unrun evidence.

## Must stay green

- All Slices 00–09 acceptance tests.
- Full repository checks and existing docs links.
- No duplicate authoritative sandbox policy docs that drift.

## Feedback that changes this slice

Feedback changes this slice if the user wants Multica-managed installation, a different supported SRT version, Windows/container support, or a stronger confidentiality/network guarantee. Those require new implementation slices, not documentation wording.
