# Slice 03 — Policy-derived private isolated checkout

Risk: **high**. This expands isolated Git metadata to four SRT runtimes and must
prove that the sandbox cannot mutate the daemon's cache through shared inodes or
unsafe reuse paths.

## Unlocks

Every supported SRT runtime receives writable task-local Git metadata, while the
bare cache remains daemon-only. Existing non-SRT checkout layouts are unchanged.

## Production changes

1. Replace provider/OS-only mode selection with a daemon-owned decision that
   consumes the already resolved effective sandbox policy:

   ```text
   anthropic-srt + {codex,claude,kimi,grok} + {darwin,linux} => isolated
   non-SRT codex + linux                                => isolated
   everything else                                    => current linked layout
   ```

2. Store the result only in the Slice 01 capability scope. No mode env or body
   field remains.
3. Derive one safe direct-child checkout path from the canonical workdir and
   authorized URL. Reject unsafe basenames, containment escapes, symlink leaves,
   unexpected `.git` nodes, or an existing checkout whose identity does not
   match the authorized repository before reset/clean/removal.
4. Add `--no-hardlinks` to every fresh isolated clone and retain the existing
   no-alternates, real-origin, partial-clone promisor, ref-sync, branch cleanup,
   and co-author hook behavior.
5. Add an idempotent v1 upgrade before reusing an isolated checkout. Walk
   `.git/objects` without following symlinks; for every regular object, pack
   index, and metadata file, copy bytes and mode to a same-directory private
   temporary file, fsync, and atomically replace the old path. Reject unexpected
   nodes. Absence of the final marker means retry the full walk. After all files
   are private, run repository integrity verification and atomically stamp a
   versioned private-object marker.
6. Keep linked-to-isolated migration guarded by verified common-dir identity and
   preserve user-created refs/commits in an existing isolated checkout. Never
   delete and recreate an isolated checkout merely to upgrade object ownership.

## Behavioral evidence

- Full mode table for macOS/Linux SRT across Codex, Claude, Kimi, and Grok;
  Linux Codex legacy retained; macOS named profile and non-SRT Claude/Kimi/Grok
  remain linked.
- Fresh isolated checkout has a directory `.git`, no alternates, correct origin,
  and no cache/checkout object or pack pair for which `os.SameFile` is true.
- Chmod, truncate, overwrite, or remove of task-local object data leaves cache
  bytes, mode, refs, and `git fsck` unchanged.
- Interrupted v1 upgrade is safely retryable and preserves local branches and
  commits; the existing reuse contract may still reset uncommitted work.
- A malicious symlink checkout leaf or unsafe repo basename cannot make reset,
  clean, clone, or removal touch a sentinel outside workdir.
- Linked-to-isolated migration and repeated isolated reuse stay green.
- Partial clone fresh checkout and promisor repair retain complete files.
- `git status`, `git add`, branch creation, and commit work in the isolated
  checkout under the real SRT filesystem boundary.

## Verification

```bash
cd server
go test ./internal/daemon/repocache ./internal/daemon -count=1
go test -race ./internal/daemon/repocache ./internal/daemon -count=1
go vet ./internal/daemon/repocache ./internal/daemon
```

Commit this slice independently before feature-wide integration.
