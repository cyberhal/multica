# Slice 04 — Grok runtime and discovery cutover

## Contract unlocked

Grok 0.2.118 task execution and model discovery both consume Slice 03's one
response-driven session/auth owner. Custom/BYOK config reaches session readiness
without a Grok Cloud login, while genuinely auth-gated xAI sessions retain headless
API-key/cached-token support.

## Dependencies

Slice 03 must be accepted.

## API seam and ownership

Consumers:

- `server/pkg/agent/grok.go`
- `server/pkg/agent/models.go`
- `server/pkg/agent/grok_test.go` and SRT/integration tests
- localized provider/runtime documentation

Delete `selectGrokAuthMethod` and discovery's string-returning
`selectAuthMethod` flow after both consumers migrate. They must call the same Slice 03
primitive; no temporary duplicate retry survives this slice.

### Task execution

After exact initialize verification and MCP capability filtering, construct the
fresh or resume session operation once and pass it to the helper. Only a successful
helper result may advance to model selection and `session/prompt`.

- Custom/BYOK: `session/new`/`session/load` success means ready even when initialize
  advertises only `grok.com`.
- xAI auth gate: exact `-32000` activates the proved method selector and one retry.
- Unsupported interactive auth: stable actionable failure before prompt.
- Session-not-found resume behavior remains owned by existing resume logic; do not
  turn auth retry into a prompt replay or fresh-session fallback.

### Model discovery

Adapt `discoverACPModels` through a typed optional session-setup policy rather than a
string method selector. Only Grok opts into response-driven auth in this feature;
other providers retain current behavior.

- A successful custom session parses its model catalog without authenticate.
- Auth-required discovery authenticates once and retries session/new once.
- Any discovery failure retains the existing static UI catalog fallback. This is not
  a task/runtime execution fallback.

### Documentation

Update all localized siblings found under:

- `apps/docs/content/docs/install-agent-runtime*.mdx`
- `apps/docs/content/docs/providers*.mdx`

State that Grok resolves custom model credentials itself; Multica attempts ACP
session setup first and authenticates only if the runtime returns auth-required.
Document xAI API-key/cached-token headless behavior and the actionable requirement to
pre-login when only interactive auth can satisfy an auth-gated session. Do not print
or suggest copying literal provider secrets.

## Runnable evidence

```bash
(cd server && go test ./pkg/agent -run 'Grok|ACPModelDiscovery' -count=1)
(cd server && go test -race ./pkg/agent -run 'Grok|ACPModelDiscovery' -count=1)
pnpm typecheck
```

Add an opt-in no-prompt real Grok setup smoke that uses a bounded temporary
`GROK_HOME`, copies only the existing daemon-approved state manifest, records method
names/order only, and stops after `session/new`/`session/load`. It must not send
`session/prompt`, expose config values or consume model quota.

## Required tests

- Fresh and resumed custom/BYOK fake runtimes advertise `grok.com`, never receive
  authenticate, reach the expected session operation, then accept exactly one prompt.
- API-key and cached-token fakes first return exact `-32000`; ordering is
  `initialize < session < authenticate < same session < prompt`.
- Initialize/version mismatch stops before session/auth/prompt.
- Non-auth session failure stops before auth/prompt.
- Auth failure and retry-session failure stop before prompt with sanitized external
  SRT diagnostics.
- Resume ID, MCP filters, model selection, late notifications, usage, subagent and
  deliverable behavior remain unchanged.
- Discovery custom path reaches session/new and parses models without auth.
- Discovery xAI path authenticates/retries; failure returns the existing static
  catalog without starting a task or prompt.
- Runtime and discovery tests assert they use the common helper/typed policy; no old
  selector or duplicate method table remains (`rg` gate).
- Localized docs no longer claim every initialize response requires authenticate.
- Real no-prompt local smoke for exact Grok 0.2.118 confirms custom config reaches
  session readiness without `authenticate`; transcript output is normalized and
  secret-free.

## Review tier

**High.** This changes credential protocol and session ordering on the production
task path. Require an independent review that traces both consumers and confirms no
prompt/replay/fallback regression.

## Delegated decisions

- Mechanical requester adapters for the goroutine-backed runtime client and scanner-
  backed discovery client.
- Localized wording consistent with each existing document's voice.

Auth semantics, one shared owner, method precedence, retry count and secret handling
are not delegated.

## Must stay green

- Grok exact SRT version/executable/command-surface admission.
- Legacy and SRT process ownership, cancellation and cleanup.
- Static discovery fallback semantics only.
- All other ACP provider discovery and task tests.

## Human feedback that would change this slice

Only adding interactive browser/device auth to Multica's issue-driven execution or
removing static model discovery fallback changes the contract; both are out of scope.
