# Slice 04 — Task sandbox paths

**Status:** accepted and integrated

**Depends on:** Slice 00 path/control requirements; can proceed in parallel with Slices 01–03

**Unlocks:** provider state adapters and SRT policy compilation.

## Contract unlocked

`execenv` can prepare and reuse one canonical, provider-neutral set of task sandbox paths. The set distinguishes writable task data from immutable sandbox control data and works for managed workdirs and `local_directory` workdirs.

## API seam and ownership

The pure `server/pkg/sandbox` package owns the opaque immutable path contract; `server/internal/daemon/execenv` is the only production materializer/seed owner and returns that contract:

```go
type TaskPaths struct {
    workDir, taskHome, taskTemp, controlDir string
    taskStateDir, issueStateDir             string // issue state optional
}

func NewTaskPaths(input TaskPathInput) (TaskPaths, error)
func (p TaskPaths) WorkDir() string
func (p TaskPaths) TaskHome() string
func (p TaskPaths) TaskTemp() string
func (p TaskPaths) ControlDir() string
func (p TaskPaths) TaskStateDir() string
func (p TaskPaths) IssueStateDir() (string, bool)
func (p TaskPaths) WritableRoots() []string
func PrepareTaskSandboxPaths(input TaskSandboxPathInput) (sandbox.TaskPaths, error)
```

All fields remain private after construction. `execenv` allocates a provider-specific TaskStateDir and, only when resume requires it, IssueStateDir before calling the constructor. SRT consumes the owner's read-only projections; provider slices receive their already-allocated directory and cannot append arbitrary paths.

Add one common bounded state-seeding primitive in `execenv`. Provider slices supply compile-time/version-gated seed manifests; user/project input can never add a source/destination or change copy/read-only behavior. Do not implement four independent copy/symlink engines.

## Locked path semantics

- `WorkDir` is the exact daemon-resolved task cwd. For `local_directory`, it may be outside `RootDir`; do not grant its parent or substitute `RootDir`.
- `TaskHome` is daemon-created mode `0700` under the managed task environment and owns HOME/XDG/npm cache writes.
- `TaskTemp` is the exact daemon-created task temp; set `TMPDIR`, `TMP`, `TEMP` and `CLAUDE_CODE_TMPDIR` to it.
- `ControlDir` holds materialized bridge/control artifacts outside every writable root. It is daemon-writable before launch and runtime-read-only; launch data uses the dedicated fd, not a mutable policy file.
- `TaskStateDir` is provider-specific and lives under daemon-managed task storage. Optional `IssueStateDir` is provider-specific, allowed only when resume semantics require it, and keyed by daemon-known profile/workspace/agent/issue identity. Neither may be a shared `~/.codex`, `~/.claude`, `~/.kimi*` or `~/.grok` parent.
- Never grant all of `RootDir`. Context/config sidecars that are not intended as agent state remain read-only even when adjacent to writable roots.
- Reuse recreates/validates the same canonical roots and fails on symlink/type/ownership drift; it never adds a root because a previous runtime wrote elsewhere.
- Existing task-HOME credential symlinks remain read-only views. A provider credential that must refresh is copied into its task-local state by that provider slice, never made writable through a shared-home symlink.
- Managed env values (`HOME`, XDG, npm cache, temp vars, provider state vars and all `MULTICA_SRT_*` controls) are layered after custom env only when a managed policy is selected. Legacy launches retain their historical custom-env behavior; selected managed values cannot be redirected.
- Cleanup removes task temp/control artifacts with existing lifecycle rules and preserves only explicitly issue-persistent state. No DB/data migration is added.

## Runnable artifact

```bash
cd server
go test ./internal/daemon/execenv ./internal/daemon \
  -run 'TaskSandboxPaths|TaskHome|TaskTemp|RuntimeState|CustomEnv' -count=1
```

The fixture prepares and reuses managed and local-directory environments twice and prints/asserts the same named path snapshot.

## Verification gates

- Every root is absolute, canonical, daemon-created where applicable, distinct by real path and within its allowed owner directory.
- Symlinked/non-directory/overlapping/duplicate roots and a state root escaping daemon storage are rejected.
- `WritableRoots()` contains WorkDir, TaskHome, TaskTemp, TaskStateDir and optional IssueStateDir exactly once; it excludes ControlDir, RootDir, source repo gitdir and real HOME.
- Managed and local-directory flows yield the same HOME/temp/control/state policy without deleting or broadening the user's directory.
- Fresh/reuse return the same issue-persistent root and refresh task-local roots deterministically.
- A selected managed policy overwrites custom HOME/temp/XDG/provider-state/SRT controls after layering; absent that selection, legacy custom-env behavior remains unchanged.
- A task-HOME symlink to a real-home sentinel does not cause the target to be included in writable roots.
- Creation/validation failure is fatal on an SRT-selected path; no best-effort warning followed by launch.
- Legacy and named-profile paths retain their existing roots unless selected through their own typed policy.

## Provisional review tier

**High.** Concrete risk: a path canonicalization or env-layering mistake turns a narrow allowlist into real HOME/env-root write access; credential symlinks and `local_directory` make lexical-prefix checks insufficient.

## Decisions delegated to the implementer

- Exact directory names beneath daemon-managed task storage.
- File mode stricter than `0700` where practical.
- Internal canonical-path helper reuse.

Provider-specific credential filenames and state env names are deliberately **not** chosen here; each owning provider slice must census and pin a compile-time manifest. The common seed engine, fixed task/optional issue state fields, closed-root model and no-shared-home rule are fixed.

## Implementation record

- `TaskPaths` now accepts one closed input value and exposes optional issue state explicitly; construction rejects missing, symlinked, aliased, overlapping, filesystem-root and ownership-drifted roots before policy compilation.
- `execenv` materializes deterministic sibling task roots, keeps `ControlDir` outside the writable projection, supports an exact external `local_directory` cwd, refreshes task-local data on reuse and preserves only issue state keyed by normalized profile plus workspace/agent/issue/provider identity. Preflight completes before destructive refresh.
- The issue-state namespace is excluded from generic workspace GC and disk-usage enumeration. Concurrent first use tolerates only a validated `EEXIST` winner, preparation refreshes canonical state activity, and a separate 14-day idle GC uses the daemon's atomic active-root reservation; Slice 09 must hold that reservation for the selected task lifetime.
- Task HOME/XDG/npm/temp ownership is provider-neutral. Managed policies layer those exact task values after custom env, including `XDG_RUNTIME_DIR` and `CLAUDE_CODE_TMPDIR`, and remove case-insensitive aliases before launch; absent managed-policy selection, legacy XDG/npm/provider-temp overrides retain their prior behavior.
- The shared state-seeding engine accepts only package-private compile-time manifests, enforces entry/node/depth/per-file/total-byte bounds on source and existing destination trees, and supports fixed writable-if-missing, writable-replace and read-only-replace behavior without shared-home symlinks. On macOS/Linux, source and destination traversal, staging, permission changes, removal and no-replace publication are fd-relative and no-follow. Publication reopens the declared root-to-parent text path before and after rename and compares every pinned inode; staging and published trees retain a complete inode/type/owner/link snapshot, so path swaps, symlink substitution and external hard links fail closed. Cleanup unlinks injected symlink or special children themselves without following them, and cleanup failures are joined into the task error rather than hidden. Platforms without the secure directory implementation reject every directory manifest, including writable-if-missing state that already exists.
- Focused and race suites passed on macOS and the Linux NUC; Windows compile boundaries passed. Deterministic namespace-swap and injected-node regressions confirm fail-closed publication and cleanup without following external targets. The final independent review returned clean.

## Must stay green

- Existing execenv prepare/reuse/cleanup and Codex task-home tests.
- Local-directory GC must never delete the user's WorkDir.
- Existing named-profile exact-root tests.
- No user-owned dirty file changes.

## Feedback that changes this slice

Feedback changes this slice if state must persist across a lifecycle not representable as task/issue scope, or if a provider genuinely cannot use copied/task-local credentials. That requires a named new state contract and security review; it cannot be solved by granting the real runtime home.
