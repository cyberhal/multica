# Slice 01 — SRT boundary conformance

**Status:** complete — macOS marker-scrub residual explicitly accepted

The real macOS and Linux filesystem, network, dependency, capability-loss,
concurrency, and inherited-descendant lifecycle matrices pass. Linux retains
detached descendants inside SRT's PID namespace. macOS SRT/Seatbelt has no
equivalent kernel task handle: the current daemon-owned process marker cleans
ordinary reparented descendants, but a process can deliberately remove an
environment marker before detaching. That is not a kernel-level "complete
process tree" guarantee. On 2026-08-04 the user explicitly accepted deliberate
marker scrub plus double-fork as a very low-probability task-lifecycle failure.
Provider slices are therefore unlocked, while operator documentation must
preserve this residual instead of claiming Linux-equivalent containment on
macOS.

**Depends on:** Slice 00

**Unlocks:** provider implementation in Slices 05–08.

## Contract unlocked

The production SRT adapter proves on real macOS and Linux that its exact policy provides broad reads, a closed writable-root set, dynamic proxy-mediated network, the required two loopback routes, and complete process-tree cleanup.

This is the feature's security kill gate. Config/UI/provider work may exist independently, but no runtime may advertise or select a working SRT path until this matrix passes on both supported platforms.

## API seam and ownership

The pure parent package `server/pkg/sandbox` owns one opaque immutable canonical path contract. `execenv` materializes directories and constructs it in Slice 04; tests in this slice construct it only through the same validating constructor. `server/pkg/sandbox/srt` consumes it and adds an opaque immutable SRT policy:

```go
func NewPolicy(paths sandbox.TaskPaths) (Policy, error)
func NewLauncher(installation Installation, policy Policy) (agent.RuntimeProcessLauncher, error)
```

The concrete names can follow Go style, but fields remain private after validation. `ControlDir` is required and read-only; it is never emitted in `allowWrite`. `sandbox.TaskPaths` is the only component that canonicalizes/rejects aliases, overlap, duplicates and relative paths; SRT consumes its exported immutable projection rather than re-deriving the root set.

The package also owns one conformance matrix used by tagged integration tests. Production policy and tests must consume the same compiler; no hand-authored “test-only equivalent policy.”

## Locked SRT policy

```text
filesystem.denyRead      = []
filesystem.allowRead     = []
filesystem.allowWrite    = canonical WorkDir + TaskHome + TaskTemp + TaskStateDir + optional IssueStateDir
filesystem.denyWrite     = /tmp/claude + /private/tmp/claude + canonical WorkDir/.git
filesystem.allowGitConfig = false

network.allowedDomains   = []
network.deniedDomains    = []
network.strictAllowlist  = false
network.allowLocalBinding = true
ask callback             = allow every unmatched host:port
```

- Launch the Node bridge with `HOME=TaskHome` and `CLAUDE_CODE_TMPDIR=TaskTemp` so SRT's HOME-relative and temp behavior resolve inside approved roots.
- Preserve SRT mandatory protected writes and Unix-socket restrictions.
- Deny the whole canonical `WorkDir/.git` path explicitly. This covers both a
  normal checkout's metadata directory and a worktree's gitdir pointer file;
  Git metadata writes remain owned by `git-mcp-server`.
- Keep `filesystem.disabled`, weaker nested/network isolation, Apple Events, `allowAllUnixSockets`, broad Mach lookup, external proxy ports, TLS termination and credential masking unset.
- Override child `NO_PROXY`/`no_proxy` after SRT's generated env to retain only sandbox-local `localhost`/`::1`; route the daemon-controlled host-loopback fixture through proxied `127.0.0.1`. The production daemon URL rewrite lands in Slice 09, but this exact split is proved here.
- Parent proxy resolution happens before child proxy env replacement. Tests may use a fake parent proxy but must not print credentials.

## Runnable artifact

```bash
cd server
MULTICA_RUN_SRT_INTEGRATION=1 go test -tags=srtintegration ./pkg/sandbox/srt \
  -run 'TestRealBoundary|TestRealCancellation|TestRealNetwork' -count=1 -v
```

The harness creates disposable workspace/home/temp/state/control/sibling/real-home sentinels plus host and sandbox-local TCP fixtures. It uses no agent account and cleans all spawned processes/ports.
Both mandatory global deny roots must exist so the negative cells exercise
create/modify/delete rather than `ENOENT`. On an unprivileged Linux host where
`/private` is absent, run the command inside a disposable user/mount namespace
that materializes `/private/tmp/claude`; the NUC verification did this without
changing the host root filesystem.

## Verification gates

### Filesystem

- Runtime and a grandchild can read an arbitrary host sentinel outside all roots.
- Both can create/modify/delete in WorkDir, TaskHome, exact TaskTemp and each exact StateRoot.
- Both fail to create/modify/delete in a sibling directory, real HOME, ControlDir, another `/tmp` directory, another task's state root, and a path reached through an in-root symlink to an out-of-root target.
- `/tmp/claude` and `/private/tmp/claude` remain non-writable despite SRT defaults; HOME-relative `.npm/_logs` and `.claude/debug` resolve under TaskHome.
- `.git/config`, `.git/hooks`, `.mcp.json` and the other mandatory protected patterns remain non-writable inside WorkDir. Worktree `.git` file/external gitdir shapes are included.
- Pseudo-device writes required for stdio work and are reported as operational carve-outs, not writable host roots.
- Local-directory WorkDir outside the managed env root gets the same result without granting its parent or the whole env root.

### Network

- An initially unknown public TCP/HTTP(S) destination reaches the ask callback and is allowed; empty lists without callback remain denied in a negative control.
- Public hostname, package-registry-shaped HTTPS and private/LAN fixture traffic traverse the proxy.
- A process binds a server to sandbox-local loopback and another descendant reaches it through `localhost` without proxying to the host.
- The host-loopback fixture is reached through the SRT proxy using daemon-owned `127.0.0.1`; the test proves it did not hit the sandbox-local listener.
- Raw UDP/direct DNS/direct non-proxy-aware network is recorded but never promoted to a guarantee.
- macOS does not enable Apple Events or weaker network isolation; Linux does not enable weaker nested sandbox or arbitrary Unix sockets.

### Lifecycle and failure

- Normal exit, cancel during initialize, graceful TERM, TERM-ignoring runtime, detached grandchild and forced KILL leave no Node bridge, shell, bwrap/apply-seccomp, socat, proxy listener or target descendant.
- Cancellation stays within existing provider grace/WaitDelay budgets unless this slice records and justifies a contract change before provider migration.
- Two concurrent tasks keep independent proxies, callbacks, policies and cleanup.
- Missing `bwrap`, `socat`, `rg`, or the SRT lookup helper `which`, disabled Linux user namespaces/AppArmor capability loss, SRT init/wrap error and unsupported platform all fail before target launch.
- Canonical Node/SRT/package/platform-dependency targets and every normalized daemon `PATH` directory are disjoint from all writable task roots. A safe-looking `PATH` entry whose dependency symlink resolves into a writable root is rejected; every selected launch revalidates the pinned executable identities before Node starts.
- Windows returns the locked unsupported error before Node or SRT discovery.

## Provisional review tier

**High.** Concrete risk: this is the actual host-integrity boundary, and macOS Seatbelt and Linux bwrap/PID/network namespaces have different path, loopback and teardown semantics. A positive-only smoke would miss silent write or orphan escapes.

## Decisions delegated to the implementer

- Disposable fixture implementation and port allocation.
- Whether conformance output is Go subtest logs or a compact table, as long as every cell has an explicit verdict.

No discretion is delegated over policy fields, accepted write roots, default-path neutralization, loopback semantics, weak SRT flags or fail-closed behavior. If `0.0.67` cannot satisfy one locked cell, stop and update the spec rather than widen policy.

## Must stay green

- Slice 00 resolver/transport tests.
- Existing process-group cleanup regressions in `server/pkg/agent`.
- No real provider executable or credentials in default/integration conformance tests.
- No leaked sentinel, proxy or bwrap process after test completion.

## Feedback that changes this slice

Only an explicit change to the filesystem/network threat contract or accepted platform capability changes this slice. A request for raw UDP, host→sandbox dev-server exposure, Apple Events, Docker/nested-container support or broad Unix sockets requires a new security decision and reslicing.
