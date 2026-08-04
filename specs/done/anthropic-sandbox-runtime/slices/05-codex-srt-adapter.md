# Slice 05 — Codex SRT adapter

**Status:** implemented; initial high-risk review findings fixed, directed recheck pending

**Depends on:** Slices 01–04

**Unlocks:** Codex row in Slice 09's policy/platform matrix.

## Contract unlocked

Codex can run with SRT as its sole OS sandbox while the existing named permission profile remains a first-class, mutually exclusive alternative. Start, resume and turn all prove unrestricted/no-prompt inner behavior before model input.

## API seam and ownership

Replace boolean/pointer combinations with one immutable tagged Codex runtime policy in `server/pkg/agent`:

```go
type CodexRuntimePolicy interface { /* closed union marker */ }

// Variants: legacy, named permission profile, external SRT.
```

The daemon constructs exactly one variant from `SandboxPolicy`. The external-SRT variant requires a non-direct `RuntimeProcessLauncher`; the named-profile variant requires `CodexPermissionPolicy`; construction rejects both/neither invalid combinations.

`execenv` owns a task/issue-local Codex state root and points `CODEX_HOME` to it. The backend owns only Codex app-server requests and response provenance; it never sees SRT config or writable paths.

## Locked behavior

### External SRT path

- Prepare `CODEX_HOME` inside an exact daemon state root. Seed shared config/auth/skills using the existing bounded copy/read-only-source approach, but never make shared `~/.codex` or its parent writable.
- Session rollout needed for fresh/resume/local-directory continuity must live in an exact task/issue-local state root. Do not add a data migration from old stores; a missing old rollout starts fresh under the existing typed missing-rollout rules.
- Render Codex inner policy as explicit unrestricted/no-prompt: app-server start/resume/turn request uses `approvalPolicy = never` and `sandbox = dangerFullAccess` (using the protocol's exact supported shape).
- Validate start/resume response projection before the sole turn is sent. A mismatch, missing field or legacy/named-profile owner aborts; only the already-typed missing-rollout discriminator may fall back from resume to fresh, still under SRT.
- Do not run named-profile materialization/capability probe, do not apply legacy Codex OS sandbox config, and do not allow `codex_sandbox.go` to select the OS boundary.
- The outer launcher must already have acknowledged SRT readiness before Codex receives initialize/thread/turn input.
- Reject daemon args, runtime-profile fixed args, agent custom args and copied/project Codex config that can change approval/sandbox/profile or select another writable/network policy. Preserve unrelated model/MCP/skill config.
- Existing daemon-owned MCP config remains functional. Runtime-spawned stdio MCP descendants inherit SRT; daemon-executed/remote MCP remains out of scope.

### Other variants

- `legacy` remains byte-for-byte current behavior when new config is absent.
- `codex-permission-profile` preserves the implemented named-profile filesystem/network/Auto-review contract and is never nested in SRT.
- No compatibility path reads `MULTICA_CODEX_PERMISSION_PROFILE`.

## Runnable artifact

```bash
cd server
go test ./pkg/agent ./internal/daemon/execenv ./internal/daemon \
  -run 'Codex.*SRT|CodexRuntimePolicy|PermissionProfile.*Mutual|Codex.*Resume' -count=1
```

A fake app-server transcript exercises initialize, fresh start, history-backed resume, permitted missing-rollout fresh fallback and turn under a capturing SRT launcher.

## Verification gates

- The policy union cannot construct SRT + named profile, SRT + legacy sandbox, or named profile + legacy fields.
- SRT start/resume/turn carry exact unrestricted/no-prompt values from one immutable policy; start/resume response mismatch stops before `turn/start`.
- A capturing launcher proves the actual Codex app-server leader, not only its shell tools, uses SRT.
- Custom args/config cannot restore approval prompts, inner workspace sandbox, named profile, extra writable roots or security namespace owner.
- `CODEX_HOME` and session writes stay within exact state roots for fresh/resume/auth refresh/model discovery; shared auth/config sources remain unchanged.
- Local-directory follow-up either resumes from the exact issue root or follows the typed fresh path; it never writes shared `~/.codex/multica-sessions` unless that exact daemon-owned issue root is the configured state root.
- Any installation/policy/launcher/response/state failure returns the SRT error and never retries direct, named or legacy.
- Existing named-profile real smoke/tests remain green under the new selector and prove SRT was not active.
- Async subagent settings are unchanged; any Codex descendant that runs remains in the same SRT process tree.

## Provisional review tier

**High.** Concrete risk: Codex currently has launch config, app-server start/resume/turn projections and a named-profile security namespace. Missing one owner can produce the dangerous indistinguishable state “inner danger-full-access with no functioning outer SRT.”

## Decisions delegated to the implementer

- Internal closed-union implementation (private enum + validated fields or unexported variants).
- Reuse of existing Codex config transformation helpers.
- Exact task/issue state subdirectory names allocated through Slice 04.

No discretion is delegated over protocol policy values, response proof, mutual exclusion, shared-home write prohibition or fallback.

## Implementation record

- `CodexRuntimePolicy` is a closed private-enum value with legacy, named-profile and external-SRT constructors. The external variant captures one launcher that carries the external-sandbox marker together with one canonical `CODEX_HOME`; named and legacy policies reject a configured external launcher.
- The installed Codex app-server schema was generated locally to confirm the exact protocol projection: start/resume use `approvalPolicy = "never"` and `sandbox = "danger-full-access"`; turn uses `approvalPolicy = "never"` and `sandboxPolicy = {"type":"dangerFullAccess"}`. Start/resume responses must prove the same values before the verification callback or `turn/start`.
- The external policy launches the actual `codex app-server` leader through its captured launcher. Managed argument filtering, copied-config sanitization and project-config preflight reject competing approval, sandbox, profile, writable-root and native-network owners. Resume falls back only for the existing typed missing-rollout discriminator.
- Directed review tightened the resume and response gates: an external-SRT resume never enters the generic initialize/model-catalog retry loop, so an accepted turn cannot be replayed on a fresh thread; its sole resume-to-fresh path remains the typed missing-rollout response handled before prompt submission. `approvalsReviewer` is now a required exact `"user"` projection, with missing, empty, null and every other value rejected before the policy-verification callback or `turn/start`.
- `execenv` places `CODEX_HOME` at the exact issue state root when issue continuity exists, otherwise the task state root. It seeds a compile-time bounded manifest from the read-only shared home, republishes sanitized `config.toml`, preserves task-local auth/model refreshes, replaces shared skills with workspace versions on collision, and never copies the unvalidated legacy `config.json`.
- Focused agent/execenv/daemon tests, agent and execenv race tests, targeted vet, complete agent/execenv/daemon suites, and Linux/Windows amd64 test cross-compiles passed. The directed fixes additionally passed focused Codex SRT/resume/legacy retry tests, their race run, affected full suites and vet. The full agent suite required an unsandboxed rerun only because its existing Pi fixture writes `~/.multica/pi-sessions`; no real agent task was submitted. Directed Kimi recheck remains the integration owner's next gate.

## Must stay green

- Existing Codex protocol, capability, resume, cleanup, MCP, skills and named-profile tests.
- Slice 01 real boundary matrix and Slice 03 launcher lifecycle.
- Current legacy launch decisions when new config is absent.

## Feedback that changes this slice

Feedback changes this slice if Codex should use a different inner approval/reviewer posture under SRT or if named permission profile should be removed. Either is a product/security contract change, not an adapter detail.
