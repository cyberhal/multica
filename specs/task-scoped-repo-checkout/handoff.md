# Living handoff

## Current state

- Planning is complete; implementation has not started.
- The worktree was inspected at `8e5e805ee` on `local/multica-dev`.
- `apps/web/next-env.d.ts` was already modified by the user and is outside this
  feature. Preserve it byte-identically and never stage it.

## Active pass

Slice 01 — task-scoped checkout capability broker.

## Next exact action

Read Slice 01 and inspect the current `runTask`, `/repo/checkout`, CLI request,
workspace repo refresh, and associated tests. Implement the capability registry
and hard-cut wire contract as one coherent pass, run the Slice 01 narrow/race/vet
gates, obtain an independent diff review, update this handoff and `choices.md` if
implementation reveals a durable choice, and commit only Slice 01 files.

## Verification evidence

None yet.

## Blockers and environment gaps

- The external Claude planning lane was unavailable because repository-content
  disclosure to that CLI was not authorized. This does not block implementation.
- Linux NUC SRT availability must be checked during Slice 04; do not install
  missing prerequisites as part of this feature.

## Completed commits

None.
