---
title: SRT provider runtime repair
type: security
date: 2026-08-05
feature: srt-provider-runtime-repair
status: implementing
---

# SRT provider runtime repair

## Next Agent Prompt

你正在修复 Multica 在 Anthropic Sandbox Runtime（SRT）下启动 Claude Code、
Kimi Code 与 Grok Build CLI 的三个已复现故障。先完整阅读本 README、
[`choices.md`](choices.md)、当前 pickup slice 与根目录 `CLAUDE.md`，然后使用
`implement-spec` 按 slice 推进；不要从聊天记录补设计。

- **状态（2026-08-05）：** Slices 00–05 已完成并集成；macOS 与 NUC/Linux
  平台证据和全仓门槛已通过，当前只剩 feature-wide review 与归档。
- **分支 / base / 当前：** `local/multica-dev`；规划 base `701b311e4`，spec
  checkpoint `ccd157a01`，当前集成 commit `b26d56433`。
- **未提交状态：** `apps/web/next-env.d.ts` 是用户已有修改，与本 feature
  无关；不得改写、暂存或清理它。
- **已锁定：** Claude 继续使用精确的 bounded seed manifest；Kimi 直接切到
  exact `0.32.0`，删除 `0.29.2` 契约且不加兼容、迁移、双读或 fallback；
  Kimi 同时接受官方安装器的 native release 与官方 npm 安装；Grok 先尝试
  session，只有收到 ACP 标准 `auth_required`（code `-32000`）才执行一次
  headless `authenticate` 并重试 session；第三方/BYOK 配置不经 `grok.com`
  登录。
- **安全边界：** SRT 仍是唯一 outer sandbox；任何 provider probe、state、
  ACP setup 或 SRT failure 都是 terminal。不得扩大 writable roots、读取并记录
  provider secret 值、解析 Grok TOML 来复制其模型继承逻辑，或回退 direct/
  legacy execution。
- **当前证据：** Claude 失败发生在 shared state seed 的 whole-root overlap
  guard；Kimi 本机为官方 native `0.32.0`，而 Multica 只接受 npm
  `0.29.2`；Grok `0.2.118` 的 custom/BYOK 配置可直接 `session/new`，但
  Multica 把 `initialize.authMethods=[grok.com]` 错当成强制登录。ACP v1 明确
  规定 `authenticate` 只在 session 返回 `auth_required` 时需要。
- **已完成：** Claude `4430810be`、Kimi contract `d3099d632`、Kimi cutover
  `412c783ac`、ACP auth `a933e3318`、Grok cutover `a4a941a70`。所有 slice 的
  finding 已由原 reviewer 定向复验为 clean；Slice 02 中越出既有 npm trust
  boundary 的 transitive-closure finding 经用户范围纠正后明确 dismiss。
- **当前验证：** macOS 的真实 Kimi native/npm、Claude nested-home 与 Grok BYOK
  no-prompt probes 已通过；NUC Linux x86_64 的官方 Kimi 0.32 native/npm 制品、
  哈希契约与 initialize 已通过。NUC 登录 PATH 没有 SRT/Grok/Claude，现有 Kimi
  是 0.31.1，因此对应真实 provider rows 明确记为环境缺口。`make test`、完整
  `check.sh`（typecheck、Vitest、Go、29 Playwright）和 `git diff --check` 均通过。
- **警告：** 诊断过程中本地 Kimi 配置中的一个 secret 曾出现在工具输出；
  后续实现与测试禁止复制该值，操作者应轮换该凭据。

全局 TODO：

- [x] [00](slices/00-claude-manifest-scoped-seeding.md)：用 manifest-selected
  source boundary 修复 Claude 的 `$HOME -> $HOME/.multica/...` seed topology。
- [x] [01](slices/01-kimi-032-artifact-contract.md)：生成可复核的 Kimi 0.32.0
  native/npm 制品与 ACP contract fixture。
- [x] [02](slices/02-kimi-032-hard-cutover.md)：生产代码直接切到 Kimi 0.32.0，
  接受两种官方安装形态并删除 0.29.2 owner。
- [x] [03](slices/03-response-driven-acp-session-auth.md)：建立唯一的
  response-driven ACP session/auth state machine。
- [x] [04](slices/04-grok-runtime-and-discovery-cutover.md)：让 Grok task execution
  与 model discovery 共用该 state machine，并修正文档。
- [x] [05](slices/05-daemon-integration-and-platform-gates.md)：完成 daemon 回归、
  macOS + NUC/Linux no-prompt smokes 与全量验证。
- [ ] 完成 feature-wide independent review 后归档 spec。

每完成一次 implementation pass，更新上面的 compact status；每完成 2–3 个
slice，或发生 red pass、rebase、resume、context compaction、feature-area
变更时，立即刷新整个 handoff。若实现发现一个 slice 必须同时决定两个未锁定
变量，先在本目录 reslice，再写代码。

当前 review ledger：

```yaml
reviews:
  - pass_id: srt-provider-claude-slice-00
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
    final_verdict: clean
  - pass_id: srt-provider-grok-slice-03
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
    final_verdict: clean
  - pass_id: srt-provider-kimi-slice-01
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
    final_verdict: clean
  - pass_id: srt-provider-kimi-slice-01-auth-repro
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
    final_verdict: clean
  - pass_id: srt-provider-kimi-slice-02
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 2
    scope_correction: transitive npm closure dismissed by explicit user scope
    final_verdict: clean
  - pass_id: srt-provider-grok-slice-04
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 2
    final_verdict: clean
```

## 1. Outcome

在现有 daemon profile 选择 `anthropic-srt` 时：

1. Claude Code 能从用户 home 的固定 credential/client-state 文件构建位于同一
   home 子树下的 issue/task state，同时保持 state copier 的 no-follow、owner、
   budget、atomic publication 与 destination isolation 保证。
2. Kimi Code 只接受 exact `0.32.0`，并能识别官方安装器产生的当前平台 native
   executable 或官方 npm package entrypoint；两者都绑定到 final in-sandbox
   spawn identity。
3. Grok Build CLI 的 third-party/BYOK model config 可以直接创建或加载 ACP
   session；需要 xAI auth 的环境仍在标准 `auth_required` 响应后完成一次受支持的
   headless authentication。
4. 三种 runtime 在 setup 完成前都不会收到 prompt；任一失败不降级到 legacy、
   direct launch 或另一种 sandbox policy。

本 feature 不改变 Codex、SRT 本身、daemon-managed MCP/remote tools、subagent
生命周期、数据库、API 或 UI。

## 2. Verified problem ledger

| Runtime | Observed failure | Verified owner | Required correction |
| --- | --- | --- | --- |
| Claude | `seed Claude task state: state seed source and destination roots overlap` | [`seedRuntimeState`](../../server/internal/daemon/execenv/state_seed.go) compares the whole user home with issue/task state before considering the fixed manifest. | Trust only manifest-selected source entries; an ancestor source root is allowed only when every selected node is outside and does not contain the destination. |
| Kimi | Installed `0.32.0` works directly, but SRT admission rejects it. | [`kimi_srt.go`](../../server/pkg/agent/kimi_srt.go), [`kimi_state.go`](../../server/internal/daemon/execenv/kimi_state.go), fixtures, tests and diagnostics pin npm `0.29.2` and assume `dist/main.mjs`. | Hard-cut all owners to exact 0.32.0 and recognize both official 0.32.0 distribution forms with separate exact identity evidence. |
| Grok | Custom vendor config works from the shell; Multica rejects advertised `grok.com` before session setup. | [`runGrokACP`](../../server/pkg/agent/grok.go) and [`discoverGrokModels`](../../server/pkg/agent/models.go) unconditionally select and call `authenticate`. | Attempt session first; authenticate and retry exactly once only for structured ACP `auth_required`. |

Additional verified facts:

- Claude's fixed seed manifest contains only `.claude/.credentials.json` and
  `.claude.json`. Existing copier code already owns source/destination no-follow
  traversal, current-user ownership, depth/file/byte budgets, destination validation
  and atomic publication.
- Kimi `0.32.0` was released on 2026-08-04. Its release publishes signed native
  archives for macOS/Linux `arm64` and `x64`; official docs also support global npm
  installation. `KIMI_CODE_HOME` remains the owner of config, credentials, sessions
  and logs; only `config.toml` and `credentials/` need seeding.
- Kimi ACP remains `kimi acp`; `initialize` can be exercised without sending a
  model prompt. Exact artifact hashes, installed executable hashes, initialize fields
  and permission options are evidence owned by Slice 01, not values an implementer
  may guess.
- ACP v1 assigns `-32000` to `AuthRequired`. `authMethods` advertises available
  methods, but the protocol says clients call `authenticate` when the agent requires
  authentication before session creation.
- Grok's official configuration supports custom models with their own `base_url` and
  `env_key`, and resolves credentials per model. Multica must not become a second
  owner of that resolution algorithm.

## 3. Locked decisions

### Kimi hard cut

- The admitted version is exactly `0.32.0`; version ranges, multiple accepted
  generations and a `0.29.2` fallback are forbidden.
- No old-state conversion, version marker migration, dual read, destructive cleanup
  or deploy-order mechanism is added. Existing bounded issue state is presented to
  0.32 as-is; incompatibility is a normal provider failure, not a migration trigger.
- Both installation methods documented by Kimi are product-supported: official
  native release and official npm package. They share behavior/version proof but
  have different filesystem identity contracts.
- SRT remains macOS/Linux only, so the initial native matrix is darwin/linux ×
  arm64/x86_64. Windows release assets are recorded only as upstream context and are
  not admitted.

### Grok authentication

- `initialize.authMethods` is advisory capability data, not proof that every session
  needs authentication.
- The closed state machine is:

  ```text
  initialize
      -> session/new or session/load
          -> success: ready
          -> exact auth_required (-32000): select headless method
              -> authenticate success
                  -> retry the same session operation once
                      -> success: ready
                      -> any error: terminal
          -> any other error: terminal
  ```

- On auth-required, prefer advertised `xai.api_key` only when the child has a
  non-empty `XAI_API_KEY`; otherwise use advertised `cached_token`. Exact
  `grok.com`, empty methods and unknown-only methods are not headless-selectable and
  fail with a stable actionable class.
- A custom/BYOK session that succeeds is accepted even if `grok.com` is advertised,
  because the runtime already resolved its model-owned credential.
- Do not parse ACP error message text, Grok stderr, `base_url`, `env_key` or secret
  values to choose the state transition.

### Security and lifecycle

- The existing external-SRT launcher and final executable identity enforcement stay
  mandatory. No provider gets a direct retry.
- Prompt submission follows verified executable/runtime initialization and successful
  session readiness. Session retry is legal only after exact `auth_required`, whose
  protocol meaning is that session creation was gated rather than completed.
- Raw config, environment values, API endpoints, tokens, ACP error `data`, child
  stderr and full paths must not enter logs, task results or fixtures. Tests use
  canaries and assert content-free diagnostics.
- Async/subagent behavior, process-tree cleanup, resume semantics, late-message
  draining, deliverable tracking and usage accounting remain unchanged.

## 4. End-state architecture and single owners

```text
daemon SRT snapshot
   ├─ Claude -> execenv stateSeedManifest
   │              └─ one manifest-selected source-boundary validator/copier
   ├─ Kimi   -> canonical 0.32 contract fixture
   │              └─ mechanically generated Go identity table
   │                    └─ agent KimiSRTCapability
   │                          ├─ native release variant (GOOS/GOARCH)
   │                          └─ npm package variant (manifest + entrypoint)
   └─ Grok   -> ACP session readiness helper
                  ├─ task execution requester
                  └─ model-discovery requester
```

The final code must read as if these owners were designed this way originally:

1. `execenv` has one state copier. Claude does not add a provider-local copy path or
   an `allowOverlap` escape hatch.
2. The checked-in Kimi 0.32 contract fixture is the one artifact-data owner; a
   deterministic generator produces the Go admission table consumed by the one
   `agent` capability snapshot. Tests reject a stale generated table. Native and npm
   are closed variants, not two provider implementations or manually duplicated
   constant sets.
3. ACP session/auth sequencing has one helper consumed by both Grok execution and
   discovery. Neither consumer keeps a copied method-selection table or its own
   retry loop.
4. Kimi's version is not independently restated by unrelated packages. If an
   `execenv` gate needs the version, it consumes an exported immutable capability
   value or one shared constant instead of becoming a second source of truth.
5. No transitional adapter survives Slice 02 or Slice 04. Old `029` names, fixtures,
   comments and behavior are deleted in the same cutover.

## 5. Slice graph

```text
00 Claude manifest-selected seed boundary ----------------------┐
                                                               │
01 Kimi 0.32 artifact/ACP contract -> 02 Kimi hard cutover -----┼-> 05 daemon + platform gates
                                                               │
03 response-driven ACP session/auth -> 04 Grok consumers/docs --┘
```

| Slice | Focused verdict | Provisional risk |
| --- | --- | --- |
| [00](slices/00-claude-manifest-scoped-seeding.md) | Nested source/destination roots are safe only when selected sources are disjoint. | High — filesystem trust boundary |
| [01](slices/01-kimi-032-artifact-contract.md) | A reproducible fixture proves every admitted 0.32 native/npm artifact and ACP behavior. | High — supply-chain admission |
| [02](slices/02-kimi-032-hard-cutover.md) | Only the exact proved 0.32 variants can reach final SRT spawn. | High — unrestricted inner runtime |
| [03](slices/03-response-driven-acp-session-auth.md) | One typed state machine retries only exact auth-gated sessions. | High — auth/retry protocol |
| [04](slices/04-grok-runtime-and-discovery-cutover.md) | Execution and discovery use that one state machine; BYOK and xAI paths both work. | High — task credentials and prompt ordering |
| [05](slices/05-daemon-integration-and-platform-gates.md) | Integrated daemon behavior and macOS/Linux evidence satisfy all invariants. | High — feature-wide security review |

## 6. Scope firewalls

- Do not change daemon sandbox selection, SRT network/filesystem policy, Codex named
  permission profiles, or the four-provider support list.
- Do not relocate all state outside the user's home merely to avoid the Claude
  overlap; fix the selection-level invariant.
- Do not stage/copy the whole Claude or Kimi home, follow source symlinks, relax
  ownership checks, or add runtime/user-authored seed paths.
- Do not use `kimi --version`, ACP self-report, package metadata or release archive
  digest alone as executable identity. The installed bytes reaching final spawn must
  match the checked-in exact contract.
- Do not admit Kimi 0.29.2, prereleases, build variants, unknown platforms, an npm
  shim pointing elsewhere, or an unverified native binary.
- Do not call `authenticate` merely because a method was advertised, treat
  `grok.com` as “already authenticated”, or retry a non-auth error.
- Do not add runtime fallback to Grok's static model catalog. The existing static
  catalog remains model-discovery UI fallback only.
- Do not run authenticated model prompts in default tests. Real prompt smokes require
  the repository's explicit account/quota authorization gate.
- No schema, database, server API, frontend or visual changes.

## 7. Known unknowns and owners

| Unknown | Owner | Exit evidence |
| --- | --- | --- |
| Exact installed native executable size/SHA for four Kimi 0.32 Unix assets and exact npm entrypoint/manifest identity | Slice 01 | Checked-in provenance fixture regenerated from official release/npm artifacts |
| Exact Kimi 0.32 initialize fields and permission option shapes Multica depends on | Slice 01 | Sanitized ACP/source-derived fixture plus no-prompt real initialize probe |
| Best internal descriptor-relative implementation for validating selected sources against a descendant destination | Slice 00 | Adversarial unit/platform tests; behavior is locked, only internal naming/layout is delegated |
| Whether a specific operator's custom Grok backend needs ACP auth | Runtime-owned, intentionally not inferred | Session result decides; exact `-32000` is the only transition to authenticate |
| Authenticated one-prompt behavior for every account/provider combination | Slice 05 optional evidence | Explicitly authorized smoke or a recorded evidence gap; never silently claimed |

## 8. Review and validation map

Each high-risk slice receives one independent diff review under `implement-spec` and
the original reviewer rechecks any findings. Slice 05 additionally receives a
feature-wide high-risk review after all consumers and docs are integrated.

Minimum final commands from repository root:

```bash
(cd server && go test ./internal/daemon/execenv ./internal/daemon ./pkg/agent)
(cd server && go test -race ./internal/daemon/execenv ./pkg/agent)
(cd server && go test ./...)
make test
make check
git diff --check
```

Default tests must not resolve ambient agent CLIs. Opt-in native/npm artifact probes
and no-prompt ACP handshakes follow the `agentintegration` + environment gate rules in
`CLAUDE.md`; only an explicitly authorized separate test may send `session/prompt`.

## 9. Sources

- [ACP v1 Authentication](https://agentclientprotocol.com/protocol/v1/authentication)
- [ACP v1 schema](https://agentclientprotocol.com/protocol/v1/schema)
- [Kimi Code 0.32.0 release](https://github.com/MoonshotAI/kimi-code/releases/tag/%40moonshot-ai%2Fkimi-code%400.32.0)
- [Kimi Code installation options](https://moonshotai.github.io/kimi-code/en/guides/getting-started.html)
- [Kimi Code data locations](https://moonshotai.github.io/kimi-code/en/configuration/data-locations.html)
- [Kimi Code ACP/IDE contract](https://moonshotai.github.io/kimi-code/en/guides/ides.html)
- [Kimi Code 0.32.0 changelog](https://moonshotai.github.io/kimi-code/en/release-notes/changelog.html#0320-2026-08-04)
- [Grok Build custom models](https://docs.x.ai/build/overview#custom-models)
- [Grok Build enterprise credential precedence](https://docs.x.ai/build/enterprise#authentication)
- [Grok Build authentication source/docs](https://github.com/xai-org/grok-build/blob/main/crates/codegen/xai-grok-pager/docs/user-guide/02-authentication.md)
- Existing SRT rationale: [`specs/done/anthropic-sandbox-runtime`](../done/anthropic-sandbox-runtime/README.md)

## 10. Planning provenance

The canonical graph synthesizes three independent repository-aware drafts with
fewest-slices, risk-first and seam-quality biases. They agreed on the Claude
manifest boundary, exact Kimi cutover and a single Grok auth owner. The synthesis
changed two draft assumptions:

- npm-only Kimi admission was rejected because the user's working 0.32.0 install is
  the official native distribution and upstream officially supports both forms.
- `grok.com => skip authenticate` was rejected in favor of ACP's response-driven
  state machine; this preserves custom/BYOK sessions without misclassifying an
  actually auth-gated session.

An attempted Claude Opus review of the Grok state machine produced no answer before
the CLI turn limit. The three completed drafts plus primary ACP/xAI evidence were
used; this limitation is recorded rather than represented as a fourth review.
