# Decision ledger

This ledger records choices that future work inherits. It is not a commit log.

| ID | Decision | Why | Status |
| --- | --- | --- | --- |
| C-01 | Repair checkout before evaluating Docker, Gondolin, or a VM | An outer runtime does not define repo authorization, ref resolution, or cache ownership | locked by user |
| C-02 | Use a distinct random local bearer capability per task execution | Avoid coupling the server API token to daemon host-write authority | locked |
| C-03 | Hard-cut the local body to URL/ref and reject unknown fields | Daemon and CLI ship together; compatibility would preserve the confused deputy | locked |
| C-04 | Authorize exactly the claim response's `task.Repos` snapshot | Project tasks are already narrowed server-side; task scope must not expand later | locked |
| C-05 | Preserve checkout-time workspace settings refresh but separate it from authorization | Retains co-author toggle behavior without letting refreshed repos widen task scope | locked |
| C-06 | Select isolated layout from effective SRT policy, retaining legacy Linux Codex | Extends the real sandbox contract without changing unrelated runtimes | locked |
| C-07 | Use private object copies, no hardlinks, and no alternates | A writable hardlink can corrupt the shared cache; alternates keep lifetime coupling | locked |
| C-08 | Upgrade existing isolated checkouts in place with retryable atomic object replacement | New-clone safety alone leaves reused workdirs unsafe; recreation loses local refs/commits | locked |
| C-09 | Default fetch may use stale cache; every explicit mutable ref fails on remote failure | Preserves legacy default availability while preventing silently stale review targets | locked |
| C-10 | Support only typed branch/tag/full-ID and exact GitHub/GitLab review refs | Meets the issue workflow without generic refspec or wildcard acquisition | locked |
| C-11 | Join request and task cancellation into context-aware Git materialization | Daemon writes and locks must not outlive the authorizing task/request | locked |
| C-12 | Keep plain-text CLI errors with typed internal classification | Avoid unrelated public error-schema work while preventing sensitive diagnostic leakage | locked |
| C-13 | Revoke removes/cancels a capability and waits for already-authorized handler leases | Prevent parent task return from racing a daemon checkout that already passed authentication; Slice 02 adds prompt Git-child cancellation | implemented in Slice 01 |
| C-14 | Track checkout-settings refresh generation separately from cache presence | A background cache warm-up must not masquerade as the checkout-time settings refresh required for live co-author toggles | implemented in Slice 01 |

## Planning provenance

- Fewest-slices draft: favored three coarse passes and found the hardlink gap.
- Risk-first draft: found endpoint path containment and cancellation hazards.
- Seam-quality draft: removed duplicate task repo authority and separated cache
  readiness, policy selection, and ref materialization ownership.
- Mixed-family Claude planning was unavailable because external repository
  disclosure was not authorized for this turn. No workaround was attempted.
