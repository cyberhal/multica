# Slice 00 — Claude manifest-scoped state seeding

## Contract unlocked

The common state copier can seed fixed Claude files from a user home that is an
ancestor of the issue/task destination, without allowing destination content or an
ancestor containing it to become source input.

This is a shared security-boundary correction, not a Claude-only copy workaround.

## Dependencies

None. This slice can run in parallel with Slices 01 and 03.

## API seam and ownership

Primary owners:

- `server/internal/daemon/execenv/state_seed.go`
- platform source/destination implementations under
  `server/internal/daemon/execenv/state_seed_*`
- `server/internal/daemon/execenv/claude_task_state.go`
- `server/internal/daemon/srt_launch.go`

Keep `seedRuntimeState(sourceRoot, destinationRoot, manifest)` as the only copier.
Introduce one internal manifest-selection preflight (name is delegated) with this
closed behavior:

1. Validate the entire manifest before opening or mutating the destination.
2. Canonicalize and pin the owned source and destination roots as today.
3. Equal roots or a destination root that contains the source root always fail.
4. When the source root contains the destination, resolve every present selected
   source with the existing no-follow/descriptor discipline and reject if that node:
   - equals the destination;
   - is beneath the destination;
   - is a selected directory that contains the destination; or
   - aliases the mapped existing destination node by file identity.
5. Optional missing sources remain allowed. One safe entry followed by one unsafe
   entry fails before any entry is published.
6. Revalidate selected source identity at the actual copy boundary so a path swap
   between preflight and copy cannot redirect input into destination state.

Do not add an `allowOverlap` flag. The fixed manifest selection is the authority.
Preserve current source/destination symlink rejection, current-user ownership,
kind checks, depth/count/per-file/total-byte budgets, destination tree validation,
mode handling, staging, no-replace publication and cleanup behavior.

## Implementation surface

- Replace the whole-root `existingDirectoriesOverlap` rejection in
  `seedRuntimeState` with the selection-scoped contract above.
- Keep `claudeStateSeed()` unchanged: only `.claude/.credentials.json` and
  `.claude.json`, both optional and writable-if-missing.
- Do not change `CLAUDE_CONFIG_DIR`, managed settings/MCP files, native-sandbox
  disablement, issue-state selection or SRT launcher construction.

## Runnable evidence

```bash
(cd server && go test ./internal/daemon/execenv -run 'StateSeed|ClaudeTaskState' -count=1)
(cd server && go test ./internal/daemon -run 'AnthropicSRT.*Claude|Claude.*SRT' -count=1)
(cd server && go test -race ./internal/daemon/execenv -run 'StateSeed|ClaudeTaskState' -count=1)
```

## Required tests

- Synthetic home contains both `.claude.json`, `.claude/.credentials.json` and a
  destination at `.multica/...`; preparation succeeds and copies only the selected
  files.
- Existing writable-if-missing destination data survives a second preparation;
  shared sources remain unchanged.
- Manifest source equal to, inside, or containing the destination fails before any
  destination mutation.
- A safe first entry plus unsafe later entry leaves no partial publication.
- A selected source that aliases its mapped existing destination fails.
- Source symlink/ancestor swap and destination symlink/identity race tests remain
  green on Darwin and Linux implementations.
- Existing wrong-owner, wrong-kind, depth, file-count, per-file and total-size
  limits remain green.
- Daemon-level regression uses a synthetic `$HOME/.multica/...` issue state and
  reaches Claude SRT launch readiness; capability failure still stops before prompt
  and never selects a direct launcher.

## Review tier

**High.** The concrete risk is weakening a filesystem trust boundary so prior
issue-state content can be re-imported or a path race can escape the fixed seed
selection. Require an independent security-oriented diff review and recheck.

## Delegated decisions

- Internal helper names and whether platform-specific identity revalidation lives in
  the existing source handle or a small sibling helper.
- Test helper naming and fixture directory layout.

The accepted/rejected path relations, preflight-before-mutation ordering and
preserved protections are not delegated.

## Must stay green

- All `execenv` state seed tests, including other providers.
- Claude SRT exact-version/capability tests.
- Task/issue state lifecycle and cleanup tests.
- No changes to writable-root construction or SRT policy snapshots.

## Human feedback that would change this slice

Only a product decision to relocate all provider issue state outside the user's home
would replace this contract. Preference for a different internal helper layout does
not.
