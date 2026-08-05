# Slice 01 — Kimi 0.32.0 artifact and ACP contract

## Contract unlocked

A checked-in, reproducible oracle identifies every Kimi Code 0.32.0 artifact Multica
will admit on SRT-supported platforms and records only the ACP/state/permission
behavior the adapter actually consumes.

No production admission changes in this slice. If evidence cannot be reproduced,
Slice 02 does not start.

## Dependencies

None. This slice can run in parallel with Slices 00 and 03.

## API seam and ownership

Create one fixture:

- `server/pkg/agent/testdata/kimi-code-0.32.0-contract.json`

It is the canonical artifact-data owner and review oracle for one logical version
with closed distribution variants:

```text
Kimi 0.32.0
  native-release: darwin/linux × arm64/x86_64
  npm-package: @moonshot-ai/kimi-code@0.32.0 -> dist/main.mjs
```

The fixture must contain:

- upstream repository, exact release tag, signed source commit and publication date;
- official archive/package identity and published digest/integrity;
- for each admitted native tuple, extracted canonical `kimi` size and SHA-256;
- npm package name/version, single `bin` mapping, entrypoint size/SHA-256 and a
  normalized manifest digest or exact normalized fields;
- no-prompt `kimi acp` initialize proof: negotiated protocol, agent name/version,
  `loadSession`, resume capability and MCP transports Multica consumes;
- canonical permission IDs/kinds the unattended adapter can safely select, with
  provenance from exact-tag source or a sanitized controlled transcript;
- state manifest rationale: seed `config.toml` and `credentials/`; do not seed
  sessions, index, logs, update cache, binaries, plugins, skills or history.

The fixture must not contain local paths, account IDs, API endpoints, model provider
config, environment values, tokens, session IDs or raw stderr.

## Reproduction harness

Add an opt-in `agentintegration` Go test or maintainer tool (prefer the existing Go
test pattern over a second production command) that:

1. downloads the exact official 0.32.0 GitHub assets into a temporary directory;
2. verifies published archive digests before extraction;
3. extracts without following archive links or writing outside the temporary root;
4. hashes the installed executable bytes for the four Unix tuples;
5. obtains the exact npm tarball, verifies registry integrity, and hashes the package
   manifest/entrypoint;
6. compares the normalized result to the checked-in fixture;
7. can run `initialize` against a selected local exact artifact but sends no
   `session/prompt` and logs only normalized contract fields.

Default tests read the fixture and never access network, ambient Kimi binaries or
accounts. The opt-in path checks its environment gate before executable lookup or
download, matching `CLAUDE.md`.

Define the deterministic fixture-to-Go generation contract in this slice, but do not
change runtime admission yet. Slice 02 generates the production table from this
fixture; no implementer may copy its hashes/version into a second handwritten table.

## Runnable evidence

```bash
(cd server && go test ./pkg/agent -run 'Kimi.*032.*Contract' -count=1)
(cd server && MULTICA_RUN_REAL_AGENT_SMOKE=1 go test -tags=agentintegration ./pkg/agent -run 'Kimi.*032.*Artifact|Kimi.*032.*Initialize' -count=1 -v)
```

The second command is maintainer-only, networked and opt-in; it still must not submit
a model prompt or consume quota.

## Required tests

- Fixture schema is strict: missing/extra distribution, duplicate tuple, malformed
  digest, wrong version or unsupported OS/arch fails.
- Fixture-to-Go generation is deterministic and a stale generated output can be
  detected without network access.
- All four native Unix variants and the npm variant have distinct, non-empty exact
  executable identities.
- Windows assets, 0.29.2, prereleases and build metadata are visibly outside the
  admitted set.
- Native archive digest alone cannot stand in for extracted executable identity.
- npm manifest metadata alone cannot stand in for entrypoint identity.
- Initialize fixture contains only fields used by Multica and proves exact agent
  version `0.32.0`.
- Permission provenance test keeps canonical one-shot grant/reject behavior and
  marks dynamic plan-review or unknown shapes fail-closed.
- Secret canaries are rejected from fixture generation/output.

## Review tier

**High.** The fixture becomes the supply-chain admission oracle for an unrestricted
inner runtime. Require an independent review of provenance, normalization and the
archive extraction boundary.

## Delegated decisions

- Exact JSON field names and whether the opt-in reproducer is a tagged test or a
  small non-installed maintainer package.
- Choice of standard archive/npm parsing libraries already acceptable to the repo.

The supported matrix, exactness, provenance fields, no-prompt rule and secret
exclusions are not delegated.

## Must stay green

- Existing default tests never resolve or execute ambient Kimi.
- No production constant or behavior changes in this evidence-only slice.
- `git diff --check` and fixture determinism across two reproductions.

## Human feedback that would change this slice

A user decision to support only one official installation form or an additional
platform would change the matrix. Ordinary artifact drift at the same release tag is
a blocker/security incident, not permission to update the fixture silently.
