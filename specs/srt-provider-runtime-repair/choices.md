# Choices ledger

This ledger records product and architecture decisions that implementation must
inherit. Mechanical choices left to a slice are listed in that slice's delegated
decisions section.

| ID | Decision | Rationale | Rejected alternatives | Confidence |
| --- | --- | --- | --- | --- |
| C-01 | Directly replace Kimi 0.29.2 with exact 0.32.0. Add no compatibility or data migration. | The user explicitly chose a hard cut; the repository is not asking for mixed-version deployment behavior. | Semver range, dual digests, 0.29 fallback, state conversion, versioned compatibility adapter. | Explicit user decision |
| C-02 | Admit both official Kimi 0.32.0 install forms: native release and npm package. | Kimi documents both; the user's working local install is the official native executable. npm-only admission would preserve the observed failure under a new version number. | npm-only, native-only, `--version`-only detection. | High |
| C-03 | The checked-in Kimi contract fixture is the artifact-data owner; a deterministic generated Go table feeds one capability that owns version, distribution variant, executable bytes, package evidence where applicable, and final-spawn identity. | Unrestricted inner execution is safe only after exact artifact proof; duplicated handwritten version/hash constants already drifted. | Independent constants in `agent` and `execenv`, runtime JSON decoding, caller-authored version strings, ACP self-report as identity. | High |
| C-04 | Permit a state seed source root to contain the destination only when all compile-time-selected source nodes are disjoint from it. | Claude's ordinary topology has both under `$HOME`, while the fixed source files are siblings of the destination. Whole-root rejection is over-broad; blanket overlap allowance is unsafe. | Move state outside home, copy the whole home, provider-local staging, boolean `allowOverlap`. | High |
| C-05 | Grok session creation/loading is attempted before ACP authentication; only exact `auth_required` code `-32000` triggers authentication and one retry. | This is the ACP v1 contract and supports model-owned BYOK credentials without guessing configuration. | Always authenticate; treat `grok.com` as an implicit no-auth marker; branch on error text; parse Grok config. | High |
| C-06 | On auth-required, only advertised `xai.api_key` with a present child key or `cached_token` are headless-selectable. `grok.com` remains interactive and therefore fails closed. | Multica has no interactive console/browser turn. A successful BYOK session never reaches this selector. | Invoke browser auth, accept unknown method IDs, infer login from the method list. | High |
| C-07 | Grok execution and model discovery share one response-driven session/auth primitive. | The current duplicated selector caused identical failures in both paths; one owner prevents future protocol drift. | Two local fixes, a discovery-only special case, parsing provider config in model discovery. | High |
| C-08 | No raw provider configuration, endpoint, environment value, token, ACP error data or stderr is persisted in diagnostics or fixtures. | These paths handle third-party and first-party secrets. A secret was exposed during diagnosis, demonstrating the failure mode. | Truncation-only logging, fixture snapshots of full config/transcripts. | High |
| C-09 | Default and platform validation remains prompt-free; authenticated prompt smokes require the existing explicit account/quota opt-in. | Artifact, initialize and session-readiness behavior can be proved without spending quota or making CI account-dependent. | Routine live prompts in default CI; claiming unrun account evidence. | High |
| C-11 | The Kimi 0.32 cutover preserves the existing npm admission boundary: exact package manifest plus exact entrypoint bytes. It does not redefine trust for the transitive Node/npm dependency graph. | The task is a version/distribution cutover, and the user explicitly corrected an independent review that expanded it into a new npm supply-chain project. | Pinning optional dependency trees, Node interpreters or host-built native modules in this slice; dropping npm support because of that expanded boundary. | Explicit user decision |

## Consequences

- Slice 01 must collect the native artifact matrix before Slice 02 can change
  production admission.
- Slice 03 owns the protocol primitive before either Grok consumer is edited.
- If implementation discovers upstream 0.32 bytes or ACP shapes differ from the
  official artifacts, it stops and updates the fixture/spec; it must not broaden
  admission to “make the test pass.”
- If a Grok runtime returns a non-standard auth error instead of `-32000`, it fails
  closed. Supporting that generation requires new exact evidence and a spec update.

## Audited implementation choices

### Sound

#### C-10 — Selected seed inputs may not cross a filesystem mount

- **When:** Slice 00, integrated as `4430810be`.
- **The choice:** Suppose a user's home is one filesystem, but `.claude` is a
  separate mounted volume or a bind mount. The copier now refuses that selected
  input instead of trying to decide whether the mount aliases old task state. A
  normal `.claude` directory on the same filesystem continues to work. The unbuilt
  alternative was to allow mount crossings and build a platform-specific proof that
  every mounted descendant is disjoint from every destination descendant.
- **The gap:** The spec required physical alias protection, including bind aliases,
  but did not say whether legitimate cross-mount provider state had to remain
  supported.
- **The reach:** Operators who deliberately mount a provider state directory must
  keep that provider on a non-SRT path or move the bounded seed files onto the home
  filesystem until a separately specified cross-mount proof exists. Future state
  seed manifests inherit this fail-closed boundary.
- **Verdict:** **Sound.** Rejecting an ambiguous filesystem trust boundary is safer
  than importing destination content into a privileged runtime, and SRT setup fails
  before prompt or fallback.
- **Confidence:** Medium; the security direction is strong, but cross-mounted
  provider homes were not explicitly discussed with the user.
