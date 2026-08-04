# Slice 00 — SRT installation and bridge contract

**Status:** completed; high-risk review clean

**Depends on:** none

**Unlocks:** Slice 01; freezes the low-level contract consumed by Slices 03–09.

## Contract unlocked

Multica can deterministically identify one supported user-installed SRT package and run an arbitrary fake runtime through a Multica-owned Node bridge without changing argv bytes, cwd, environment, stdio, exit status, or signal semantics.

This slice does **not** claim filesystem/network isolation yet. Its verdict is narrower: “the installed library can be driven safely enough to attempt a real policy.” Failure is a kill gate; do not replace it with the SRT CLI or a shell-spliced command.

## API seam and ownership

Add the stable process vocabulary to `server/pkg/agent`, even though providers migrate in Slice 03:

```go
type RuntimeProcessSpec struct {
    Executable string
    Args       []string
    Dir        string
    Env        []string
    Termination TerminationPolicy
}

type TerminationPolicy struct {
    Mode        TerminationMode // immediate-tree-kill or graceful-then-tree-kill
    GracePeriod time.Duration
    WaitDelay   time.Duration
}

type RuntimeProcess interface {
    StdinPipe() (io.WriteCloser, error)
    StdoutPipe() (io.ReadCloser, error)
    StderrPipe() (io.ReadCloser, error)
    SetStderr(io.Writer) error
    Start(ctx context.Context) error
    Wait() error
    PID() int
    Terminate(ctx context.Context) error
    Finish() error
}

type RuntimeProcessLauncher interface {
    Prepare(ctx context.Context, spec RuntimeProcessSpec) (RuntimeProcess, error)
}
```

Names may be adjusted to repository idiom, but this ownership and capability split is fixed: provider code owns protocol I/O and chooses a typed termination policy; the prepared process owns start/readiness, leader/tree termination, wait and final cleanup. It does not expose raw `*exec.Cmd` or raw SRT settings, so a backend cannot add a second signal owner.

`StderrPipe` and `SetStderr` are mutually exclusive before `Start`; other pipe/start/wait calls follow the same once-only state rules as `exec.Cmd`. `Finish` is idempotent and must be deferred immediately after a successful `Prepare`, including start/readiness failures. Codex/Kimi/Grok request immediate tree kill on cancellation; Claude requests its existing graceful TERM window followed by tree kill. Existing WaitDelay values remain typed data rather than mutable command fields.

Create `server/pkg/sandbox/srt` as the sole SRT adapter owner:

```go
type Installation struct {
    NodePath, SRTBinPath, PackageRoot, ModuleURL, DaemonPath string
    Version, NodeSHA256, PackageSHA256                      string
    Dependencies map[string]ExecutableIdentity
}

type ExecutableIdentity struct {
    Path, SHA256 string
}

type InstallationResolver interface {
    Resolve(ctx context.Context, pathEnv string) (Installation, error)
}
```

The package embeds a small `bridge.mjs`. A daemon-owned, non-writable control
directory materializes it; the target launch contract travels as JSON over a
dedicated inherited fd (fd 3 on Unix), not stdin, argv, a writable file, or an
env value. The unsandboxed Node process inherits only the trusted wrapper
environment. Requested target env stays in the fd payload until the inner
sandboxed supervisor removes `MULTICA_SRT_*` controls and spawns the target.
Stdout remains exclusively reserved for the runtime.

## Locked implementation decisions

- Normalize every daemon PATH directory to an existing canonical absolute path
  before resolving `node`, `srt`, or platform dependencies; store that trusted
  PATH in the installation identity and require Node `>=20.11`.
- Resolve `srt` to a package layout whose canonical target is the package `dist/cli.js`; locate and parse the adjacent `package.json`, require package name `@anthropic-ai/sandbox-runtime`, version `0.0.67`, and explicit `dist/index.js` exports.
- Import the canonical file URL for `dist/index.js`; never use a bare global-package import and never trust `srt --version`.
- Capture the canonical Node executable digest plus a deterministic SHA-256 identity over `package.json`, executable `dist/`, packaged `vendor/`, and the installed dependency closure under `node_modules/`, rejecting unexpected symlink escapes. Also resolve and hash the canonical host executable surface of the pinned release: fixed outer `/bin/bash`, `which`, `rg`, plus PATH-resolved `env` and fixed `sandbox-exec` on macOS or `bwrap`/`socat` on Linux. Hashing only `index.js` is insufficient because it imports the rest of SRT, platform helpers, and JavaScript dependencies. Revalidate immediately before each selected launch (a metadata cache may avoid re-reading unchanged files); identity drift is terminal.
- The bridge uses `SandboxManager.initialize(config, callback)` and `wrapWithSandboxArgv`. The callback is present in the private launch contract even though boundary behavior is proved in Slice 01.
- Convert structured target argv to SRT's command string with one audited POSIX quoting function. Do not invoke `shell: true` around unquoted user strings.
- Launch the unsandboxed Node/SRT wrapper only with daemon-trusted env, the
  normalized daemon PATH, and policy-owned HOME/temp. Carry the requested
  target env in the control fd and apply it only inside the wrapped supervisor,
  preserving SRT-generated proxy/CA variables. Spawn the wrapped descriptor
  with `shell: false`, transparent stdio and exact cwd. `Start` waits on a
  separate bridge status fd and returns only after SRT initialize/wrap and
  target spawn have acknowledged readiness.
- One Node bridge process per task. SRT's module-global manager/proxy state is never shared between concurrent tasks.
- SRT/bridge diagnostics go only to stderr and must be bounded/sanitized. No prompt, token, full env, URL query, or control payload is logged.
- Unsupported install layouts fail with the observed canonical paths and remediation, not a guessed alternate import. Support for another layout/version is a later explicit expansion backed by this slice's same test matrix.
- Linux accepts only x86_64/arm64 when the matching executable package-local `vendor/seccomp/<arch>/apply-seccomp` asset is present and contained by the hashed package root. Reject an incomplete asset set before wrapping so SRT cannot enter its pre-boundary bare `npm root -g` fallback.

## Runnable artifact

Two test surfaces use the production resolver and bridge:

```bash
cd server
go test ./pkg/sandbox/srt -run 'TestResolver|TestBridgeTransport' -count=1
MULTICA_RUN_SRT_INTEGRATION=1 go test -tags=srtintegration ./pkg/sandbox/srt -run TestInstalledSRTBridge -count=1 -v
```

Default tests create a fake npm-style package and fake ESM exports; they must never resolve an ambient agent CLI. The tagged test may resolve installed Node/SRT but runs only a fake echo/fork runtime and needs no provider credentials.

## Verification gates

- npm symlink layout resolves to the expected package/module identity.
- Missing Node/SRT, old Node, broken symlink, wrong package name/version, missing export, unreadable package, ambiguous layout, and identity drift each return distinct actionable errors.
- `checkDependencies` can be called through the imported module; it is not silently skipped.
- Args including empty strings, spaces, single/double quotes, Unicode, newlines, `$()`, backticks, semicolons, backslashes and leading dashes reach the fake runtime byte-for-byte and cannot create a sentinel side effect.
- At least 8 MiB of binary stdin/stdout round-trips without line buffering or deadlock; stderr remains separate; closing stdin reaches the target as EOF.
- Exit codes `0`, `1`, `42` and signal termination remain distinguishable by Go; pre-readiness failure is distinguishable from a runtime exit.
- Two concurrent bridge instances load independent manager/config fixtures and do not mix stdout, cwd, env, callback or cleanup.
- Init/import/wrap errors occur before the target process starts and have no direct-launch fallback.
- `bridge.mjs`, its control channel and resolved SRT module are outside the target's future writable-root set.

## Provisional review tier

**High.** Concrete risk: SRT `0.0.67` is ESM/global-installed, its CLI lacks the required callback, and its POSIX wrapper ultimately accepts a shell command string. Module confusion, injection, stdout contamination or lifecycle distortion would invalidate every provider protocol.

## Decisions delegated to the implementer

- Internal file split and unexported helper names.
- Choice of standard-library JSON framing on the dedicated control fd.
- Exact wording of actionable errors, provided tests pin the dependency and remediation without leaking secrets.

No discretion is delegated over install/version acceptance, transport channel, argv quoting semantics, stdout ownership or fallback behavior.

## Implementation record

- Added the typed runtime-process seam in `server/pkg/agent` and the production resolver/bridge in `server/pkg/sandbox/srt`.
- The installed package is hashed before and after semantic/module probe; every selected `Start` revalidates Node, manifest/bin/module semantics, package closure and the embedded bridge immediately before launch.
- fd 3 carries structured target JSON, persistent fd 4 carries actual-target readiness and signal acknowledgements, and fd 5 carries TERM/KILL requests. Go waits for the inner private-group KILL acknowledgement before cleaning the outer SRT tree.
- The daemon-owned control directory is owner-checked and held at `0500` while prepared processes are active. Bridge diagnostics use stable error classes and canary tests prove raw URL/token/control values are not propagated.
- Default and elevated unit suites, race tests, macOS installed-SRT smoke, `server/pkg/agent` tests, Linux/Windows compile boundaries, and `git diff --check` passed on 2026-08-04.
- Independent high-risk review reached `clean` after two targeted rechecks. Hostile macOS `setsid` plus immediate reparent remains explicitly unproven and is a Slice 01 real-boundary kill gate.

## Must stay green

- Existing `server/pkg/agent` tests and compile boundaries.
- Standard tests must not discover or execute installed `codex`, `claude`, `kimi`, or `grok` binaries.
- `apps/web/next-env.d.ts` remains untouched.

## Feedback that changes this slice

Human feedback changes this slice only if the operator wants to support another SRT installation layout/version now, or explicitly accepts a different bridge transport. If the tagged artifact disproves byte-exact stdio/argv or safe import, record the evidence in the feature README and reslice; do not continue to Slice 01.
