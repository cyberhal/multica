# Slice 02 — Bounded daemon-owned ref acquisition

Risk: **high**. This turns caller-selected Git revision input into a bounded,
typed cache mutation and must not permit refspec injection, stale review, or
work that outlives its task.

## Unlocks

An allowed checkout request can name the default branch, an exact branch or tag,
a full object ID, or one exact GitHub/GitLab review ref. Repocache resolves that
request to one immutable commit under its existing per-repository lock.

## Production changes

1. Add a typed parser for the accepted forms locked in the feature README. It
   rejects unsupported grammar before any Git command and does not expose raw
   input as a refspec destination.
2. Make the checkout/materialization entry point context-aware. Use one private
   Git runner that combines caller cancellation with the existing maximum
   command timeout; avoid a permanent parallel set of context and background
   checkout helpers.
3. Preserve default checkout behavior: ordinary fetch failure logs a bounded
   warning and may use the cached default branch.
4. For an explicit branch or tag, inspect only the exact remote head/tag names,
   preserve branch-before-tag ambiguity behavior, and fetch the selected exact
   source ref. Network/auth failure is fatal even when an older cached name
   exists.
5. Accept a full object ID already in the cache when it peels to a commit. If
   absent, attempt one direct exact fetch; report a server rejection without
   switching to a broad fetch.
6. Validate GitHub and GitLab pseudo-ref syntax exactly and fetch only that
   source ref.
7. Fetch explicit refs into a daemon-generated transient namespace, resolve the
   result to a commit, keep the transient ref until worktree/task-branch
   creation retains it, and clean it on success, failure, or cancellation.
   Opportunistically remove abandoned transient refs under the same repo lock.
8. Return typed internal errors so the handler can distinguish invalid input,
   missing ref, remote/auth failure, cancellation, and internal Git failure
   without returning raw remote stderr or a bare-cache path.

## Behavioral evidence

Use real local bare remotes rather than implementation-string mocks for the
core contract:

- default branch with the existing stale-cache fallback;
- new remote branch with `/` in its name;
- branch/tag name collision where branch wins;
- lightweight and annotated tags;
- already reachable full SHA and exact-fetch full SHA;
- GitHub `refs/pull/17/head` and `/merge`;
- GitLab `refs/merge-requests/23/head` and `/merge`;
- unknown ref, short SHA, wrong object type, leading dash, wildcard, colon,
  control character, revision expression, arbitrary namespace, and internal
  namespace rejection before fetch;
- explicit mutable-ref fetch failure never falls back to stale state;
- transient namespace empty after success, error, and cancellation;
- cancellation terminates the Git child and releases the per-repo lock for the
  next checkout;
- concurrent exact-ref checkouts on one cache serialize and never cross commits;
- partial-cache exact-ref checkout still materializes file contents.

## Verification

```bash
cd server
go test ./internal/daemon/repocache -count=1
go test -race ./internal/daemon/repocache -count=1
go vet ./internal/daemon/repocache
```

Commit this slice independently. It may land before Slice 01 because its public
caller remains the daemon, but the final entry point must accept context for
Slice 03 integration.
