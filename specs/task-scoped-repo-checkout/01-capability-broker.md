# Slice 01 — Task-scoped checkout capability broker

Risk: **high**. This closes a loopback confused-deputy boundary where a task can
currently ask the daemon to write to caller-selected paths.

## Unlocks

Only the runtime process tree of an active task can request repository checkout,
only for the exact repositories in that task, and only into its daemon-owned
workdir. The local endpoint no longer trusts identity or policy from the body or
environment.

## Production changes

1. Add one daemon-owned capability registry in a focused file. Registration
   takes the active task context, canonical workdir, agent name, effective
   checkout mode, and exact `task.Repos` snapshot. It returns a 256-bit opaque
   token and idempotent revoke function; only a SHA-256 digest is stored.
2. Register after environment preparation and task-token validation but before
   provider launch. Inject `MULTICA_REPO_CHECKOUT_TOKEN`; defer revocation until
   the complete runtime process returns.
3. Reduce `repoCheckoutRequest` to URL and optional ref. Limit the body, reject
   unknown fields/trailing JSON, parse exact bearer authentication, and reject
   missing, malformed, unknown, or expired capabilities before repo lookup.
4. Derive workspace ID, workdir, task ID, agent name, checkout mode, default
   ref, and active task context from the immutable capability scope. An explicit
   ref overrides only that URL's task default.
5. Change `multica repo checkout` to require the local capability before making
   a request, send the bearer header, and serialize only URL/ref. Remove
   `MULTICA_REPO_CHECKOUT_MODE` and all caller-derived checkout authority.
6. Split task repo cache warm-up from authorization. Remove
   `taskRepoURLs`, `taskRepoRefs`, `workspaceRepoAllowed`, their cleanup/getters,
   and tests that treat persistent workspace state as task authority. On an
   authenticated cold checkout, synchronously cache only the selected task URL.
7. Preserve checkout-time workspace settings refresh for co-author behavior,
   but never use refreshed workspace repos to expand the active task scope.

## Error contract

- `401`: missing, malformed, unknown, or expired capability.
- `403`: valid capability but URL outside its exact repo snapshot.
- `400`: malformed request schema.
- Cache and materialization are not invoked for any of the above.
- No error or log contains capability plaintext.

## Behavioral evidence

- Minimal URL/ref request succeeds and the recorded cache parameters equal the
  daemon scope, not process cwd or legacy env.
- Missing/random/expired/malformed bearer fails without cache calls.
- Task A cannot checkout a Task B URL or use B's default ref, workdir, agent,
  mode, or task ID.
- An explicit ref overrides the current task default; blank ref uses it.
- Unknown identity/path/mode fields and trailing JSON are rejected.
- Revoke is effective immediately and remains race-free against an in-flight
  lookup; registration cleanup covers every `runTask` early-return path.
- The SRT proxy route preserves the `Authorization` header.
- A task with multiple repos authorizes all exact entries but checking out one
  does not create worktrees for the others.

## Verification

```bash
cd server
go test ./internal/daemon ./cmd/multica -count=1
go test -race ./internal/daemon ./cmd/multica -count=1
go vet ./internal/daemon ./cmd/multica
```

Commit this slice independently before changing ref acquisition or isolated
clone behavior.
