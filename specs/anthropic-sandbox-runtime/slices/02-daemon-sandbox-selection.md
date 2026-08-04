# Slice 02 — Daemon-local sandbox selection

**Status:** implemented; directed integration recheck pending

**Depends on:** Slice 00 public policy names; can proceed in parallel with Slices 01, 03 and 04

**Unlocks:** deterministic provider selection in Slices 05–09.

## Contract unlocked

One typed daemon-local setting selects exactly one OS policy owner per task. Absent config preserves current behavior; invalid or unavailable explicit selection fails without downgrade.

## API seam and ownership

Extend `server/internal/cli.CLIConfig` with the exact local JSON shape from the feature README:

```go
type AgentSandboxConfig struct {
    Default   SandboxPolicy            `json:"default,omitempty"`
    Providers map[string]SandboxPolicy `json:"providers,omitempty"`
}
```

`server/internal/daemon` owns immutable resolution:

```go
type SandboxPolicy string

const (
    SandboxLegacy                 SandboxPolicy = "legacy"
    SandboxAnthropicSRT           SandboxPolicy = "anthropic-srt"
    SandboxCodexPermissionProfile SandboxPolicy = "codex-permission-profile"
)

type SandboxPolicySet struct { /* private normalized fields */ }
func NewSandboxPolicySet(cli.AgentSandboxConfig) (SandboxPolicySet, error)
func (s SandboxPolicySet) Resolve(provider string, goos string) (SandboxPolicy, error)
```

The daemon resolves once at task claim/launch and passes that immutable value through execenv, provider policy and launcher construction. No downstream layer re-reads config.

## Locked behavior

- Resolution precedence is `providers[provider] > default > legacy`.
- `anthropic-srt` is valid only for `codex`, `claude`, `kimi`, `grok` and only on macOS/Linux.
- `codex-permission-profile` is valid only for Codex and keeps its existing platform/capability restrictions.
- A default that resolves to an invalid provider/value combination fails that task; it is not ignored.
- Add `multica config set/show` keys `agent_sandbox.default` and `agent_sandbox.providers.<provider>`; empty value clears that exact setting.
- Do not add a daemon flag, new environment variables, server API, DB field, project setting, agent setting or runtime-profile setting.
- Remove `MULTICA_CODEX_PERMISSION_PROFILE` parsing and `Config.CodexPermissionProfileEnabled`. Setting the old env alone has no effect and is equivalent to absent new config.
- The existing named-profile implementation remains selectable immediately through `codex-permission-profile`; this slice must not leave a temporary bool adapter.
- An `anthropic-srt` task may return “integration not yet available” until its provider slice lands, but it must never launch direct during that intermediate state.
- Config parse/enum errors fail daemon config loading. Installation/capability errors fail selected tasks while allowing unrelated legacy tasks to run.

## Runnable artifact

```bash
cd server
go test ./internal/cli ./internal/daemon ./cmd/multica \
  -run 'AgentSandbox|SandboxPolicy|ConfigSet|ConfigShow' -count=1
```

The human can use a temporary profile to set/show/clear the JSON without starting a provider.

## Verification gates

- Table covers absent object, empty object, default, provider override, override clearing, invalid value, unknown provider, and precedence.
- Absent new config produces the same launch-policy decisions as current HEAD.
- Old env var alone cannot activate named profile or SRT; no production parser references it after the slice (a regression test may name it to prove non-recognition).
- Codex named profile is selected only by `codex-permission-profile`; SRT and named profile cannot both appear in one resolved value.
- SRT on Windows, SRT for unsupported provider and named profile for non-Codex return deterministic actionable errors before execenv/runtime startup.
- `config set` validates before atomic save and preserves unrelated/unknown config fields according to existing CLI config guarantees.
- Project/agent/runtime-profile payloads, custom args and custom env have no type path to `SandboxPolicySet`.
- Logs/config show expose policy names and source (override/default/implicit), never tokens or raw custom env.

## Provisional review tier

**Medium.** Concrete risk: the current Codex bool fans through daemon and execenv; leaving one boolean collapse or default branch can silently choose a weaker owner even though the code is mostly configuration plumbing.

## Decisions delegated to the implementer

- Private normalized map representation and error type names.
- Exact aligned formatting in `config show`.

The JSON/CLI keys, policy values, precedence, absence behavior, old-env removal and provider/platform matrix are not delegated.

## Must stay green

- Existing CLI config unknown-field preservation and atomic-write tests.
- Existing named permission-profile tests, now supplied the typed selection.
- Legacy tasks for all providers remain unchanged when the new object is absent.
- No database/frontend migration.

## Feedback that changes this slice

Feedback changes this slice if the operator wants a flag/env override, server-managed policy, another provider, or a different default. Those broaden the selection authority and require explicit reslicing rather than another precedence layer.

## Implementation record (2026-08-04)

- `cli.AgentSandboxConfig` owns the exact local JSON shape and strict serialized enum parsing. `daemon.SandboxPolicy` aliases those value constants so config and selection cannot drift, while `daemon.SandboxPolicySet` remains the only provider/platform resolver and snapshots its map at daemon config load.
- Direct provider overrides are validated when the set is constructed. A default is validated for the actual provider and platform only when that task resolves, preserving the locked behavior where a Codex-only default can intentionally make non-Codex tasks fail unless overridden.
- `runTask` resolves once before repo registration, execenv preparation, or runtime lookup. The intermediate `anthropic-srt` selection fails there until provider integration lands; named-profile mechanics consume the typed result. The remaining `execenv.CodexPermissionProfileEnabled` fields are materialization inputs, not config or selection owners.
- Malformed local config now fails daemon config loading. The removed `MULTICA_CODEX_PERMISSION_PROFILE` has no production parser; its only remaining reference is the regression test proving it has no effect. The tagged real-smoke acknowledgement uses `MULTICA_RUN_CODEX_PERMISSION_PROFILE_INTEGRATION` instead.
- `config set/show` supports the five locked keys, validates before save, removes an empty final object, preserves unrelated represented config, and renders `override` / `default` / `implicit` source labels.

Verification:

```text
go test ./internal/cli ./internal/daemon ./cmd/multica -run 'UnknownFields|AgentSandbox|SandboxPolicy|ConfigSet|ConfigShow' -count=1
go test ./internal/cli ./internal/daemon ./cmd/multica -count=1
go vet ./internal/cli ./internal/daemon ./cmd/multica
go test -race ./internal/cli ./internal/daemon ./cmd/multica -run 'AgentSandbox|SandboxPolicy|ConfigSet|ConfigShow' -count=1
git diff --check
```

The required initial external Codex review did not start: the approval boundary rejected sending the uncommitted diff and writing review metadata before a session was created. The integrating agent will run one fresh internal independent review lane before accepting this slice.

That internal lane returned two findings: config writes dropped unknown JSON fields, and `config show` treated a present empty override differently from task resolution. The follow-up implementation now retains unknown fields recursively at every represented config object, including when the final known `agent_sandbox` field is cleared, and both show and task resolution consume `SandboxPolicySet.ConfiguredSelection`. Regression tests cover both findings; the integrating agent owns the directed recheck.
