# Slice 07 — Kimi Code SRT adapter

**Status:** implemented on slice branch; awaiting independent review and integration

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

- Pinned package contract: `@moonshot-ai/kimi-code@0.29.2`, upstream tag commit `8a45f10eddbb35c317047e82e567cdb59a220b4f`. Other versions fail before backend construction.
- `PrepareKimiTaskState` points exactly one `KIMI_CODE_HOME` at the issue state root when present and the task state root otherwise. It seeds only `config.toml` and `credentials/` with bounded writable-if-missing copies; session, log and cache output starts inside that same local root.
- The 0.29.2 source declares all Kimi-specific runtime data beneath `KIMI_CODE_HOME`; its ACP adapter emits the canonical `approve_once` / `approve_always` / `reject` option set, reports `agentInfo = Kimi Code CLI / 0.29.2`, and its local OS/process backends use ordinary Node child-process spawn rather than an additional mandatory OS sandbox.
- The SRT policy binds the detected version, canonical state root and explicitly selected non-direct launcher. Initialize identity/capability drift fails before `session/new` or `session/resume`, and selected-launcher preparation errors have no direct fallback.
- SRT Kimi uses only `kimi acp`; custom args are rejected because the pinned ACP command exposes only daemon-incompatible `--login`, not an unrestricted/permission/sandbox control. No `--yolo` family flag is synthesized.
- The SRT-specific ACP selector grants only the exact canonical 0.29.2 shape using `approve_once`. An unexpected shape selects the exact canonical one-action `reject` when offered, otherwise returns a JSON-RPC error; both paths complete without an interactive wait. Legacy Kimi retains the shared historical selector and custom-arg behavior.
- The default fake ACP fixture covers initialize, fresh session, resume, state write, canonical and unknown permission requests, a descendant sentinel, selected-launcher capture and pre-prompt capability failure. It never resolves or executes an ambient Kimi binary.
- Local Kimi executable probe: skipped (`command -v kimi` exited 1). Installing or authenticating Kimi was explicitly out of scope; the authenticated dual-platform smoke remains Slice 09 work behind its real-agent gate.

Verification evidence:

```text
go test ./internal/daemon/execenv ./pkg/agent -run 'Kimi.*SRT|KimiTaskState|KimiCodeHome|Kimi029Permission|RequestPermission' -count=1
  PASS
go test ./pkg/agent ./internal/daemon/execenv ./internal/daemon -count=1
  PASS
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
  initial_verdict: not-run
  recheck_count: 0
```

The integrating agent owns the independent high-risk review and updates this row with its verdict/recheck.
