# Runtimes and repos source map

- `server/cmd/multica/cmd_runtime.go` registers `runtime list`, `usage`, `activity`, `update`, and `delete`.
- `runtime list` reads `/api/runtimes` and prints `id`, `name`, `runtime_mode`, `provider`, `status`, and `last_seen_at`.
- `runtime update` posts to `/api/runtimes/{runtime-id}/update`; with `--wait` it polls update status. Initiation enforces runtime-owner or workspace-owner/admin access through `canEditRuntime`; status polling additionally permits that request's immutable initiator so an in-flight poll survives an admin-role change (`server/internal/handler/runtime_update.go` and `runtime.go`).
- `runtime delete` deletes `/api/runtimes/{runtime-id}`; with `--cascade`, it first reads the `runtime_has_active_agents` conflict payload and posts those ids to `/api/runtimes/{runtime-id}/archive-agents-and-delete`.
- `server/cmd/multica/cmd_repo.go` registers `repo checkout <url> [--ref]`.
- `repo checkout` requires `MULTICA_DAEMON_PORT` plus the active task's short-lived `MULTICA_REPO_CHECKOUT_TOKEN`. It sends an `Authorization: Bearer` header and only `url` / optional `ref` to local daemon `/repo/checkout`, then prints the checked-out path.
- `server/internal/daemon/repo_checkout_capability.go` binds one random bearer to the active task's workspace, task, canonical workdir, agent identity, exact repo URL/default-ref snapshot, and daemon-selected checkout layout. Revocation cancels in-flight checkout work and waits for its lease to end.
- `server/internal/daemon/health.go` accepts only URL/ref, authenticates that capability before cache readiness, validates the bounded ref grammar, and maps missing, remote, cancellation, and internal failures to non-sensitive responses. A request ref overrides only the authenticated URL's task default.
- `server/internal/daemon/daemon.go` selects isolated metadata for Anthropic SRT Codex, Claude Code, Kimi Code, and Grok Build tasks on macOS/Linux, plus legacy Linux Codex. macOS Codex named permission profiles and other legacy providers retain linked worktrees.
- `server/internal/daemon/repocache/ref.go` owns the accepted explicit-ref grammar and exact acquisition rules. It supports branches, tags, full object IDs, and exact GitHub pull/GitLab merge-request refs without accepting caller-controlled refspecs or wildcard destinations.
- `server/internal/daemon/repocache/cache.go` gives isolated checkouts private Git metadata and private object copies, with no hardlinks or alternates back to the shared bare cache. Partial trees are hydrated under daemon credentials before task-owned Git runs; linked-worktree behavior remains available only where policy selection retains it.
- `server/cmd/server/router.go` registers daemon APIs under `/api/daemon`, including workspace repos and task claim.
- `server/internal/daemon/daemon.go` claims tasks, prepares workdirs, launches provider CLIs, and reports completion.
- `server/internal/daemon/execenv/runtime_config.go` injects task/project/repo context into agent workdirs.
