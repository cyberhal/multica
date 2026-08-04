# Slice 07 — Kimi Code SRT adapter

**Status:** reviewer findings fixed on slice branch; awaiting targeted re-review and integration

**Depends on:** Slices 01–04

**Unlocks:** Kimi row in Slice 09's policy/platform matrix.

## Contract unlocked

Kimi Code ACP runs without an interactive permission wait and with all mutable runtime state redirected to an exact task/issue-local root, while the Kimi process tree uses the shared SRT launcher.

## API seam and ownership

`execenv` adds a version-gated Kimi state adapter returning the exact state env and seed snapshot. For the generation verified during planning, the expected owner is `KIMI_CODE_HOME`; do not support both old/new env families speculatively.

`server/pkg/agent/kimi.go` consumes the generic launcher. The existing Hermes/ACP client remains the sole protocol-level permission responder; it does not own OS sandbox paths.

## Front-loaded provider probe

Run a bounded write-set/capability census for the installed Kimi generation covering login/config, fresh ACP session, model discovery, permission request, shell/tool child and resume. Confirm:

- the authoritative state root variable (`KIMI_CODE_HOME` for the supported generation) and package/version identity;
- all config/credentials/session/log/cache writes under that root or task HOME/temp;
- the exact `session/request_permission` option shapes Kimi emits;
- that ACP mode does not add an unremovable second OS sandbox.

If the installed version uses another state contract, add it only as an explicit version-gated adapter with the same tests. If permission/state/inner-sandbox behavior cannot be proven, Kimi SRT selection fails; do not invent an ineffective `--yolo` flag.

## Locked behavior

- Set the verified Kimi state variable after custom env to a Slice 04 state root; shared `~/.kimi*` remains read-only and is never an allowWrite root.
- Copy the minimum mutable credential/config/session inputs into the local state root; shared source files remain unchanged.
- Continue ACP permission handling with a deterministic selector that chooses only a recognized granting option. Unknown request/option shapes fail closed rather than guessing or waiting forever.
- Do not add project/agent-controlled permission flags, SRT flags or state roots.
- The Kimi leader and all shell/tool/subagent descendants use `RuntimeProcessLauncher`; no task-level direct spawn remains.
- Legacy Kimi behavior is unchanged when policy is `legacy`.

## Runnable artifact

```bash
cd server
go test ./pkg/agent ./internal/daemon/execenv ./internal/daemon \
  -run 'Kimi.*SRT|KimiTaskState|RequestPermission|ACP.*Cancel' -count=1
```

The fake ACP runtime performs initialize/session, emits known and unknown permission requests, spawns a child, writes state, and resumes through a capturing SRT launcher.

## Verification gates

- Supported Kimi generation resolves exactly one state env; custom env cannot redirect or add another state owner.
- Fresh/resume/login-refresh/model/tool writes stay within the named root set; a new path fails rather than widening policy.
- Known permission requests receive the intended allow choice without user interaction; unknown/no-safe-option requests receive an explicit denial/error and end cleanly.
- No unverified `--yolo`/permission/sandbox flag appears in argv.
- ACP stdout framing and cancellation remain correct through the extra supervisor; bridge diagnostics remain stderr-only.
- Capturing launcher and grandchild sentinel prove the full process tree uses SRT.
- Any SRT/state/capability failure happens before useful prompt work and never retries direct.

## Provisional review tier

**High.** Concrete risk: Kimi's autonomy is protocol-level rather than a reliable CLI flag, and its state-root naming has changed between generations. Guessing either can cause a hang or shared-home write grant.

## Decisions delegated to the implementer

- Exact supported Kimi package/version identity and bounded seed list discovered by the census.
- Internal representation of recognized ACP granting options, provided it is exhaustive for the pinned fixture and unknown shapes fail closed.

No discretion is delegated over state variable ownership, use of fake yolo flags, shared-home grants, SRT launcher or unknown permission behavior.

## Must stay green

- Existing Kimi/Hermes ACP handshake, permission and result tests.
- Slices 01, 03 and 04 contracts.
- Legacy Kimi behavior.

## Feedback that changes this slice

Supporting multiple Kimi state generations in the first release or changing unknown permission requests from fail-closed to auto-grant requires an explicit contract change and reslicing.

## Implementation checkpoint — 2026-08-04

- Pinned package contract: official npm artifact `@moonshot-ai/kimi-code@0.29.2` (`sha512-NmID/2+rCbZXvnQIBZxZlLzeUjETjb1BPzfkUoVs6AhQv9xuGKLzQvcUJB+yksRZnWE+ikLMWyIn75rVfMMP4w==`), exact bin mapping `kimi -> dist/main.mjs`, and 18,283,537-byte entrypoint with SHA-256 `2ee6e2f15d68bffdce532d1c8e50f8d40e0230090b3a0dd1dbcdb7c29bf532db`. The bounded probe resolves the real canonical executable, caps manifest input at 64 KiB, and checks the pinned content digest without executing Kimi. A caller version string or contract fixture cannot construct the capability.
- `PrepareKimiTaskState` points exactly one `KIMI_CODE_HOME` at the issue state root when present and the task state root otherwise. It seeds only `config.toml` and `credentials/` with bounded writable-if-missing copies; session, log and cache output starts inside that same local root.
- `ResolveKimiSharedHome` is the daemon-callable source owner for the pinned 0.29.2 rule: a non-empty daemon-process `KIMI_CODE_HOME` wins, otherwise the verified default is `<user home>/.kimi-code`. It returns an opaque value consumed by `PrepareKimiTaskState`, so agent `custom_env` cannot supply the source path.
- A resolved shared Kimi home that does not exist is a valid clean first run and produces only the managed environment/root. If it exists, a symlink, non-directory, source/writable-root overlap, ownership/path violation or inspection/copy error still fails closed.
- The 0.29.2 source declares all Kimi-specific runtime data beneath `KIMI_CODE_HOME`; its ACP adapter emits the canonical `approve_once` / `approve_always` / `reject` option set, reports `agentInfo = Kimi Code CLI / 0.29.2`, and its local OS/process backends use ordinary Node child-process spawn rather than an additional mandatory OS sandbox.
- The SRT policy binds the probed canonical executable, official content digest, exact package identity, manifest digest and canonical state root. Backend construction and every launch revalidate the identity; the pinned canonical path, not a later PATH lookup, is sent to the launcher.
- Kimi accepts an SRT policy only with the shared `ExternalSandboxRuntimeProcessLauncher` marker. Legacy Kimi rejects a marked external launcher, while SRT rejects direct, arbitrary non-direct and false-marker launchers; neither direction infers policy from a concrete launcher type.
- Initialize requires exact ACP protocol/agent identity, exact stable version and `agentCapabilities.loadSession = true` before any session call. A resumed run additionally requires the protocol's `sessionCapabilities.resume` object because Multica calls `session/resume`; `sessionCapabilities.list` is recorded in the official fixture but is not required because Multica never calls `session/list`.
- SRT Kimi uses only `kimi acp`; custom args are rejected because the pinned ACP command exposes only daemon-incompatible `--login`, not an unrestricted/permission/sandbox control. No `--yolo` family flag is synthesized.
- The SRT-specific ACP selector grants only the exact canonical 0.29.2 shape using `approve_once`. An unexpected shape selects the exact canonical one-action `reject` when offered, otherwise returns a JSON-RPC error; both paths complete without an interactive wait. Legacy Kimi retains the shared historical selector and custom-arg behavior.
- The deterministic fake npm package/ACP fixture covers the real probe shape, canonical path and digest drift, initialize capability rejection, fresh session, resume, state write, canonical and unknown permission requests, a descendant sentinel, marked-launcher capture and pre-prompt failure. The production probe rejects that caller-authored fixture because its content digest is not the official artifact.
- The real installed-package identity smoke is isolated behind `agentintegration` plus `MULTICA_RUN_REAL_KIMI_SRT_SMOKE=1`; it compiles and reports an explicit skip by default. The authenticated dual-platform execution smoke remains Slice 09 work.

Verification evidence:

```text
go test ./internal/daemon/execenv ./pkg/agent -run 'Kimi.*SRT|KimiTaskState|ResolveKimiSharedHome|KimiCodeHome|Kimi029Permission|RequestPermission' -count=1
  PASS
go test ./pkg/agent ./internal/daemon/execenv ./internal/daemon -count=1
  PASS
go test -tags agentintegration ./pkg/agent -run '^TestKimiSRTRealPackageIdentitySmoke$' -count=1 -v
  PASS (explicitly SKIP without MULTICA_RUN_REAL_KIMI_SRT_SMOKE=1)
go test -race ./pkg/agent ./internal/daemon/execenv ./internal/daemon -run 'Kimi.*SRT|KimiTaskState|KimiCodeHome|Kimi029Permission|RequestPermission|LayerCustomEnvLegacyVersusManaged' -count=1
  PASS
go vet ./pkg/agent ./internal/daemon/execenv ./internal/daemon
  PASS
GOOS=linux/windows GOARCH=amd64 CGO_ENABLED=0 go test -c for pkg/agent, internal/daemon/execenv and internal/daemon
  PASS
```

Review record:

```yaml
review:
  pass_id: srt-07-kimi-adapter
  risk: high
  lane: subagent
  effort_class: critical
  session_id: null
  initial_verdict: findings
  recheck_count: 0
```

The original Codex reviewer owns the targeted recheck of the four corrected findings; the integrating agent updates this row with its verdict/recheck.
