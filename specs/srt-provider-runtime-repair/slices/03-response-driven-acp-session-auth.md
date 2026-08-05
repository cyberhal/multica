# Slice 03 — Response-driven ACP session authentication

## Contract unlocked

One small ACP protocol primitive owns the sequence “try session, authenticate only
after exact auth-required, retry once.” It is independently testable before either
Grok production consumer is migrated.

## Dependencies

None. This slice can run in parallel with Slices 00 and 01.

## API seam and ownership

Add a focused internal module under `server/pkg/agent/` (for example
`acp_session_setup.go`; exact name delegated) rather than expanding `grok.go` or the
already broad `hermes.go`/`models.go`.

The primitive accepts:

- the normalized initialize result / advertised auth method IDs;
- one exact session operation (`session/new` or `session/load`) with immutable params;
- a request function implemented by the caller's ACP transport;
- a provider policy callback that can select a headless auth method from advertised
  IDs and already-resolved child-environment presence (never values).

It returns a successful session result or a stable classified error. It owns exactly
this state machine:

1. Call the supplied session operation once.
2. If it succeeds, return without consulting/selecting/authenticating.
3. If it returns structured `*acpRPCError` code `-32000`, select one advertised
   headless method.
4. Call `authenticate` once and wait for success.
5. Retry the exact same session operation once and return its result.
6. Any non-`-32000` error, selector failure, authenticate failure, second session
   failure or cancellation is terminal. Never loop.

The helper must branch only on the structured error code. It must not parse message,
`data`, stderr or config. It must not expose raw error content in external-SRT
diagnostics.

Grok's selector policy is also defined here once:

- advertised `xai.api_key` + non-empty `XAI_API_KEY` presence wins;
- otherwise advertised `cached_token` is used;
- advertised API-key without key, exact `grok.com`, empty and unknown-only sets are
  stable headless-auth failures—but only if the session actually returned
  auth-required;
- duplicates/whitespace are normalized deterministically; arbitrary future IDs are
  never selected.

Do not alter other ACP providers in this slice. Slice 04 supplies the two Grok
consumers and removes their old selectors.

## Runnable evidence

```bash
(cd server && go test ./pkg/agent -run 'ACP.*Session.*Auth|Grok.*Auth.*Plan' -count=1)
(cd server && go test -race ./pkg/agent -run 'ACP.*Session.*Auth|Grok.*Auth.*Plan' -count=1)
```

## Required tests

Use a deterministic request recorder, not subprocesses:

- Successful session with `authMethods=[grok.com]` produces exactly one session call
  and no selector/authenticate call.
- Exact `-32000` then `xai.api_key` with key presence produces
  `session -> authenticate -> same session`; params are byte/structure equivalent.
- Exact `-32000` then cached token uses `cached_token`.
- API-key-only without key, `grok.com`-only, empty and unknown-only method sets fail
  after one session attempt and before authenticate.
- Non-auth RPC error never authenticates or retries.
- Authenticate error never retries session.
- Second `-32000` or another error after authenticate is terminal; no loop.
- Cancellation at each boundary preserves cancellation status and stops later calls.
- Error canaries in message/data are absent from the returned external-SRT
  classification and recorded logs.
- The helper never sends or accepts a `session/prompt` method.

## Review tier

**High.** The risk is replaying a stateful session operation or invoking an
interactive/wrong credential flow. Require independent protocol/state-machine review.

## Delegated decisions

- Internal function/type names and whether the requester is a function type or tiny
  interface.
- Stable error classification identifiers consistent with current external-SRT
  diagnostics.

Method order, exact error code, one retry, Grok precedence and content-free behavior
are not delegated.

## Must stay green

- Existing `acpRPCError` session-not-found behavior.
- All ACP providers not yet consuming the helper.
- Cancellation/status classification and no-prompt setup gates.

## Human feedback that would change this slice

A decision to support interactive `grok.com` authentication inside issue-driven
turns would require a separate user-interaction design. It must not be smuggled into
this headless helper.

## Implementation evidence

- Focused gate: `go test ./pkg/agent -run 'ACP.*Session.*Auth|Grok.*Auth.*Plan' -count=1` — pass.
- Race gate: `go test -race ./pkg/agent -run 'ACP.*Session.*Auth|Grok.*Auth.*Plan' -count=1` — pass.
- Frontend compatibility gate: `pnpm typecheck` — pass.
- Mutation canary proves the retry restores an immutable JSON snapshot; error canaries prove RPC message/data and unknown advertised IDs do not enter the stable error or unwrap chain.

## Review ledger

- Risk: high.
- Independent lane: fresh local subagent, protocol/auth boundary review.
- Initial verdict: findings — the safe wrapper erased the actionable headless-auth reason.
- Resolution: added a closed typed reason set for missing API-key presence versus missing API-key-or-cached-login availability; arbitrary selector and RPC content remains discarded.
- Directed recheck count: 1.
- Final verdict: clean.
