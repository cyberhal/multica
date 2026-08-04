# Codex sandbox troubleshooting

Multica has three mutually exclusive Codex permission paths. The default
`legacy` path preserves the existing cross-platform compatibility behavior. A
macOS development-machine path uses a daemon-owned Codex named permission
profile. The macOS/Linux `anthropic-srt` path runs Codex behind Anthropic
Sandbox Runtime. See [Local agent sandboxing](../README.md#local-agent-sandboxing-opt-in)
for SRT installation, guarantees, and failure behavior; this document focuses
on the named-profile path.

The named-profile path is selected in the daemon's local profile config:

```bash
multica config set agent_sandbox.providers.codex codex-permission-profile
```

Clearing that key, or selecting `legacy`, restores the default path. There is
no flag or environment override for this setting.

## Symptom fingerprint

| Symptom | Likely layer |
| --- | --- |
| `dial tcp: lookup HOST: no such host` in a macOS legacy workspace-write sandbox | Codex Seatbelt blocked DNS despite the legacy network setting. |
| `dial tcp IP:PORT: connect: connection refused` | The target service is not listening; this is usually not a sandbox decision. |
| `dial tcp IP:PORT: i/o timeout` | A firewall, container policy, route, or unreachable target. |
| `x509: certificate signed by unknown authority` | TLS trust or CA configuration. |

On the named-profile path, a bare resolver call can still be rejected by
Seatbelt even when proxy-aware tools can reach the same hostname. Diagnose that
path with an actual proxy-aware HTTP client, not `net.LookupHost` alone.

## Why the named-profile and legacy paths differ

The legacy macOS failure is tracked upstream in
[openai/codex#10390][codex-10390]. Codex's Seatbelt policy can ignore the
legacy workspace-write network switch and disable DNS at the syscall layer.
Linux Landlock does not have that macOS-specific failure.

The default path remains unchanged for hosts that have not explicitly opted in:

- Linux uses Codex workspace-write isolation with its legacy network setting.
- macOS uses the existing compatibility decision, including the unsandboxed
  fallback when the installed Codex cannot prove working workspace-write
  networking.
- Windows keeps its separate compatibility behavior. Without a native sandbox
  selection, the default path uses its existing unsandboxed fallback. An
  explicit native Codex sandbox selection remains constrained; an invalid or
  unreadable selection does not justify loosening it.

The named-profile path does not combine a named permission profile with the legacy
`sandbox_mode` owner. Mixing both makes it unclear which policy is effective,
so an opted-in task refuses to start instead.

[codex-10390]: https://github.com/openai/codex/issues/10390

## Named-profile security boundary

For an opted-in Codex task, the daemon is the sole owner of the permission
profile, network proxy, granular approval policy, and reviewer selection.
Codex commands may write only the task workspace, the task-local `HOME`, and
that task's exact temporary directory. Another task's temp directory, the real
user home, and other workspace-external locations are not writable.

Network access is deliberately open. Proxy-aware commands may reach public
hosts, package registries, loopback services, link-local targets, and
private/LAN destinations, and may bind locally. This is a compatibility choice,
not an egress allowlist. Direct DNS sockets that bypass the Codex proxy are not
part of the guarantee.

Reads retain Codex's broad workspace-profile semantics. Broad reads combined
with open network mean a malicious command can read host data and exfiltrate
it. The opt-in boundary reduces unintended host writes; it is not a data-loss
prevention or read-confinement boundary.

The write ceiling covers local commands run inside the Codex sandbox. MCP
servers, apps, browser/computer-use capabilities, and other host-side tools use
their own authorization models and are outside this guarantee. Treat enabling
those integrations as a separate trust decision.

## Configuration and review ownership

The daemon preserves compatible non-security user settings, but removes the
security namespace from the task-local copy before publishing its own policy.
Shared config, profile-selection files, daemon arguments, runtime arguments,
and agent custom arguments cannot replace the managed profile, roots, network,
approval policy, or reviewer.

Project config has higher precedence and cannot be allowed to become a second
security owner. A project-level security setting or project `.codex/rules`
therefore blocks an opted-in task before Codex starts. The daemon does not
modify the source repository or the user's shared config; unrelated project
settings remain usable. Rules are treated as security input because an
`allow` or `prompt` rule can request execution outside the sandbox.

Every opted-in task uses Codex Auto-review. Requests to escape the sandbox or
expand permissions are denied, and an unexpected approval request reaching the
daemon is declined rather than echoed back as a grant. Reviewer unavailability,
denial, timeout, or an invalid response never widens the filesystem boundary.
MCP elicitations are declined in this phase; an Auto-review event would not make
an MCP server part of the local-command sandbox.

## Fail-closed diagnostics

The named-profile path must prove support from the actual Codex executable,
the final managed config, and the effective app-server response. If capability
probing, config sanitization, proxy startup, policy provenance, or project
conflict detection is inconclusive, the task does not start. It never falls
back to `danger-full-access` or silently resumes through the default path.

Capability errors should identify the selected executable, detected version,
missing capability, or conflicting config layer while redacting credentials
and unrelated sensitive paths. Upgrade that user-selected Codex installation
and retry the probe; Multica does not install a replacement, switch
executables, or reduce the requested security posture automatically. Keep the
named-profile selection disabled on a machine that cannot pass the gate.

Do not treat generated TOML or a successful version check as sufficient proof.
The current executable's behavior is authoritative.

## Real macOS smoke gate

Enabling the opt-in on a machine is a deployment gate backed by real macOS
Seatbelt behavior. The smoke must use the installed Codex and demonstrate both
positive usability and negative isolation: writes succeed in the three managed
roots and fail in pre-created external sentinels; proxy-aware networking reaches
public, loopback, and available private/LAN targets; the same boundary survives
resume; Auto-review outcomes remain visible without widening the boundary; and
project-rule conflicts fail before startup.

If any negative check unexpectedly succeeds, or any required positive check
fails, leave the opt-in disabled and update the capability facts before changing
policy. Expanding permissions to make the smoke pass violates the purpose of
the path.

## Where the policy lives

- Task-local paths and Codex config materialization belong in
  [`server/internal/daemon/execenv/`](../server/internal/daemon/execenv/).
- Opt-in, capability gating, and task lifecycle belong in
  [`server/internal/daemon/`](../server/internal/daemon/).
- Codex app-server policy, provenance checks, approvals, and review events
  belong in [`server/pkg/agent/`](../server/pkg/agent/).

These directories are the source of truth for current mechanics. This document
defines why the two paths exist and how to interpret their security boundary;
it intentionally does not mirror their helpers, flags, or test inventory.
