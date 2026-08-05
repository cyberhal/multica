# Slice 05 — Daemon integration and platform gates

## Contract unlocked

The three repairs work through the real daemon-produced SRT snapshot on macOS and
Linux, preserve every original sandbox/lifecycle invariant, and are ready for final
feature-wide review.

## Dependencies

Slices 00, 02 and 04 must be accepted. Slice 01/03 evidence is transitively required.

## Integration surface

Primary orchestration owner:

- `server/internal/daemon/srt_launch.go`
- daemon SRT launch/integration tests
- shared runtime/SRT identity and diagnostics tests
- root/operator docs where exact provider admission is described

No new daemon selection or provider-specific fallback is expected. Add only the
tests or minimal wiring needed to prove that the existing one-shot
`anthropicSRTLaunchSnapshot` carries:

- Claude's corrected manifest-selected state;
- Kimi's opaque exact 0.32 native/npm capability and final executable identity;
- Grok's unchanged exact 0.2.118 runtime policy plus response-driven session setup.

Update root SRT operator documentation if it names supported Kimi generation or
installation prerequisites. Explain that exact provider admission can reject an
otherwise runnable CLI and point to the supported exact Kimi 0.32 forms. Keep the
existing broad-read/open-network and macOS descendant residual language unchanged.

## Daemon acceptance scenarios

- Claude state source is a synthetic real home and issue state is under that same
  home; snapshot preparation succeeds, `StartTask` readiness remains before prompt,
  and cleanup preserves issue state.
- Kimi native and npm capability variants produce otherwise identical state,
  environment and ACP policy snapshots; both carry exact final-spawn identity.
- A Kimi 0.29 executable fails capability proof before SRT target launch and before
  task start; there is no legacy retry.
- Grok custom/BYOK reaches task start/session readiness without authenticate;
  auth-required xAI flow authenticates once; neither can prompt before ready.
- Every setup/identity/auth failure returns content-free external-SRT diagnostics and
  cleans the selected runtime tree/task-local roots according to existing ownership.
- Codex named permission profile and all non-SRT legacy paths are unchanged.

## Platform evidence

### macOS

Run the targeted and full Go gates, then opt-in no-prompt probes for:

- the locally installed official Kimi 0.32 native artifact;
- Kimi 0.32 npm artifact in a temporary isolated install;
- Claude capability/state readiness with nested home state;
- Grok 0.2.118 custom/BYOK initialize + session readiness with no authenticate and no
  prompt.

### Linux / NUC

Use the user's passwordless `nuc` host. Transfer/checkout the exact commit under test
without changing the user's unrelated checkout state. Run:

- targeted/full Go gates;
- official Linux Kimi 0.32 native asset probes for the host architecture and npm
  variant;
- Claude nested-home state regression;
- SRT boundary/daemon-produced no-prompt smoke using installed SRT dependencies;
- Grok no-prompt setup only if exact 0.2.118 and a sanitized test configuration are
  available. Otherwise record that real-provider row as an evidence gap; fake
  transcript and protocol gates remain mandatory.

Do not copy macOS credential homes to Linux. Do not send a real model prompt under
the no-prompt matrix.

## Final commands

```bash
(cd server && go test ./internal/daemon/execenv ./internal/daemon ./pkg/agent)
(cd server && go test -race ./internal/daemon/execenv ./pkg/agent)
(cd server && go vet ./internal/daemon/execenv ./internal/daemon ./pkg/agent)
(cd server && go test ./...)
make test
make check
git diff --check
```

Run `rg` gates for stale `0.29.2`/`029` Kimi ownership, mandatory Grok authenticate
claims, duplicated Grok auth selectors and forbidden raw-secret fixtures.

Any real `session/prompt` smoke is a separate optional command guarded by
`MULTICA_RUN_REAL_AGENT_SMOKE=1` and requires explicit account/quota authorization.
Its absence is recorded honestly and does not get relabeled as no-prompt evidence.

## Review tier

**High.** This is the final integrated security/lifecycle verdict across two
platforms and three provider contracts. Run one complete feature-wide independent
review after narrow slice reviews are clean. Recheck every finding before closeout.

## Delegated decisions

- Exact temporary checkout/transfer mechanics on NUC, provided they are recoverable
  and do not modify unrelated user work.
- Which existing daemon integration harness hosts each scenario.

Platform rows, no-prompt boundary, exact versions, cleanup, diagnostics and no
fallback are not delegated.

## Must stay green

- All SRT installation, boundary, policy, lifecycle and daemon snapshot tests.
- All four provider adapters, including unchanged Codex behavior.
- Task/issue state GC and active-task guards.
- Repository docs localization/type checks.
- User-owned `apps/web/next-env.d.ts` remains untouched and uncommitted.

## Human feedback that would change this slice

Explicit authorization for authenticated prompt smokes adds evidence but does not
change production design. A Linux host lacking prerequisites changes the recorded
real-host evidence, not the required deterministic contract tests.

## Closeout

After all commands and the feature-wide review are clean:

1. update the README handoff and choices ledger with commits/evidence;
2. run `close-spec` to archive the completed plan under `specs/done/`;
3. preserve unrelated worktree changes throughout commit/merge handoff.
