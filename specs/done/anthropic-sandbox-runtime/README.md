---
title: Anthropic Sandbox Runtime integration
type: security
date: 2026-08-04
feature: anthropic-sandbox-runtime
status: implementing
---

# Anthropic Sandbox Runtime integration

## Next Agent Prompt

你正在实现 Multica 的 Anthropic Sandbox Runtime（SRT）执行策略。先完整阅读本 README、当前 pickup slice，以及根目录 `CLAUDE.md`；使用 `implement-spec` 按 slice 推进，不要从聊天记录补设计。

- **状态（2026-08-04）：** Slices 00–09 已集成并定向复审 clean。Slice 09 的四个独立审查 finding 已由 `73928349a` 关闭，同一 reviewer 复核 CLEAN；修复后的 macOS 与 NUC/Linux 真实 SRT boundary/daemon-produced 矩阵均通过。Slice 10 的 README 运维文档已完成，等待全仓检查与 feature-wide 终审。用户已接受 macOS 主动 scrub marker 后 double-fork 属极少概率 task-lifecycle failure 的 residual。
- **已完成提交：** SRT bridge/boundary 为 `4360d2c6c`、`e1ace5948`；shared selection/launcher/path foundation 为 `380d6410a..259571b6d`；provider 与 daemon orchestration 已集成至 `24044f227`。
- **分支 / base：** provider integration 位于 `local/srt-daemon`；共享 foundation 位于 `local/multica-dev`。
- **未提交状态：** `apps/web/next-env.d.ts` 是用户已有修改，与本 feature 无关；不得改写、暂存或清理它。
- **下一 pickup：** 完成 Slice 10：提交 README/spec 文档，运行 `make test` / `make check` 与最终 config/failure/provider 回归，执行 feature-wide high-risk review，然后用 `close-spec` 归档并合并 `local/srt-daemon`。
- **已锁定：** macOS + Linux；仅 Codex、Claude Code、Kimi Code、Grok Build CLI；显式 opt-in；daemon-local config；SRT 包住 runtime leader 及全部 descendants；全读、限定写、proxy-mediated open network；失败不降级；Codex named permission profile 与 SRT 平行且互斥；依赖由用户安装。
- **当前证据：** production resolver/bridge 与真实 macOS/Linux boundary matrix 已落地；daemon selection、四-provider process launcher、canonical task paths/state seed 与全部四个 adapters 已实现。Daemon 对 Codex 只在 thread response 证明 `never + user + dangerFullAccess` 后调用 `StartTask`；Claude/Kimi/Grok 只在 SRT runtime ready 后、prompt 写入前调用。Snapshot resolver/launcher 各只调用一次，issue-state guard 在 materialize 前与 GC reservation 原子衔接，任一后续 path failure 回滚 task-local roots，SRT Codex resume/rollout 只使用 snapshot state home，SRT 日志不含完整 launch paths/env/args/token。修复后本机 affected full/race/vet、macOS 与 NUC/Linux real boundary、production daemon-produced smoke 均绿。真实四-provider authenticated smoke 因需要独立 account/quota 授权且 Kimi 未安装，明确记为未执行证据。
- **仓库级验证注记：** 完整 `pkg/agent` 需要允许既有 Pi fixture 在 `~/.multica/pi-sessions` 创建临时文件；在该测试既有权限下通过。Repository-wide `make test` / `make check` 留到 feature final closeout，不用局部 package 结果冒充全仓 verdict。
- **警告：** SRT 是 `0.0.x` research preview；`srt --version` 不能证明 package 版本；Linux user namespace/AppArmor、SRT 默认额外写路径、loopback 分流和 PID namespace cleanup 都是前两个 slice 的 kill gates。
- **已接受 residual：** macOS Seatbelt/SRT 没有 Linux PID namespace 等价物。继承 marker 的普通与 detached descendants 可清理；主动 scrub marker 后 double-fork 可能在 parent turn 结束后残留。用户将其视为极少概率 task failure 并接受，文档与最终 smoke 不得把它表述为内核级 complete-tree guarantee。

Review ledger：

```yaml
review:
  - pass_id: srt-00-installation-bridge
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
  - pass_id: srt-01-boundary-conformance
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
  - pass_id: srt-02-daemon-selection
    risk: medium
    lane: subagent
    effort_class: standard
    session_id: null
    initial_verdict: findings
    recheck_count: 1
  - pass_id: srt-03-runtime-launcher
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 3
  - pass_id: srt-04-task-paths
    risk: high
    lane: subagent
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 3
  - pass_id: srt-05-codex-adapter
    risk: high
    lane: kimi
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
  - pass_id: srt-06-claude-adapter
    risk: high
    lane: kimi
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 3
  - pass_id: srt-07-kimi-adapter
    risk: high
    lane: codex
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
  - pass_id: srt-08-grok-adapter
    risk: high
    lane: claude
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
  - pass_id: srt-09-daemon-orchestration
    risk: high
    lane: codex
    effort_class: critical
    session_id: null
    initial_verdict: findings
    recheck_count: 1
```

Slices 00–01 建立 bridge 与真实边界；Slices 02–04 建立一次性 typed selection、统一 process-tree owner 与不可重定向的 task path/state seed。所有 shared-foundation/provider/daemon review findings 均已由原 reviewer 复核关闭；Slice 01 的 macOS blocker 随用户 residual-risk 决策关闭。实现选择见 [choices ledger](choices.md)。

全局 TODO：

- [x] [00](slices/00-srt-installation-and-bridge-contract.md)：确定安装解析和 Node bridge transport。
- [x] [01](slices/01-srt-boundary-conformance.md)：用真实 SRT 证明 filesystem、network、loopback 与已接受的 macOS lifecycle residual。
- [x] [02](slices/02-daemon-sandbox-selection.md)：落 daemon-local typed policy selection，移除旧 bool/env owner。
- [x] [03](slices/03-runtime-process-launcher.md)：让四个 backend 共用一个 typed runtime process launcher。
- [x] [04](slices/04-task-sandbox-paths.md)：统一 task HOME/temp/control/state roots 与 env ownership。
- [x] [05](slices/05-codex-srt-adapter.md)：接入 Codex，保持 named profile 为互斥平行路径。
- [x] [06](slices/06-claude-srt-adapter.md)：接入 Claude Code，完成有效权限探针、task-state 与 final-spawn identity 定向复审。
- [x] [07](slices/07-kimi-srt-adapter.md)：接入 Kimi Code。
- [x] [08](slices/08-grok-srt-adapter.md)：接入 Grok Build CLI。
- [x] [09](slices/09-daemon-orchestration-and-platform-smokes.md)：daemon 单 snapshot 编排、独立复审与修复后 macOS/NUC smoke 完成。
- [ ] [10](slices/10-operator-docs-and-final-review.md)：README 依赖/配置文档、最终全量 review 与收尾。

每次实现 pass 后更新上面的 compact status；每完成 2–3 个 slice，或遇到 red pass、rebase、resume、context compaction、feature-area 改动时，立即刷新整个 handoff。若实现暴露一个 slice 同时改变多个未知量，先在本目录 reslice，再继续写代码。

## 1. Outcome

Multica daemon 可以为一次 agent task 选择 Anthropic SRT 作为唯一 OS sandbox，并让 SRT 包住 top-level runtime process 及其整个子进程树。首发支持以下四种 provider：

- Codex
- Claude Code
- Kimi Code
- Grok Build CLI

选择 SRT 的 task 具有下面的外层执行边界：

1. 宿主 filesystem 可广泛读取；接受 SRT mandatory protected paths 的既有保护。
2. 持久写入只允许到 daemon 解析并创建的 task workspace、task-local HOME、精确 task temp，以及 provider 明确需要的 task/issue-local runtime state roots。
3. TCP/HTTP(S)/SOCKS 网络通过 SRT proxy 开放到动态目标；支持 sandbox 内 local bind/connect 和 Multica host loopback endpoint 的明确分流。
4. runtime 使用无人值守的 unrestricted/no-prompt inner mode；它不再拥有第二层 OS sandbox。
5. 任一选择、probe、policy、bridge、state preparation、wrap 或 spawn 错误都令 task 失败；没有自动 fallback。

这不是 confidentiality boundary。“全读 + 全网”允许被污染进程读取宿主凭据并外传；本 feature 只限制宿主写破坏面。

## 2. Locked product decisions

### Platforms and providers

- macOS 与 Linux 是首发支持平台。
- Windows 只实现 deterministic、actionable、fail-closed unsupported response；不得初始化 SRT 或启动 runtime。
- 只支持 Codex、Claude Code、Kimi Code、Grok Build CLI。对其他 provider 选择 `anthropic-srt` 必须失败，不能静默 direct launch。

### Boundary ownership

- SRT 包住 `Backend.Execute` 启动的实际 runtime leader，而不是只包 runtime 后续执行的 shell command。
- runtime leader 启动的 stdio MCP、subagent、tool 和其他 descendants 继承同一 SRT boundary。
- Multica daemon 自己执行的 MCP / remote tools 不在本 feature 的限制范围内。
- source repo `.git` 写入继续由外部 `git-mcp-server` broker 负责；SRT 不为 external gitdir 开 writable root。
- async subagent transport / parent-turn completion semantics 不在本 feature 内改变。

### Filesystem

- `denyRead: []`；不添加 credential masking 或 read confinement。
- `allowWrite` 只从 daemon-owned canonical path value object 生成，不能接收 project、agent、runtime profile、custom args 或 custom env 的路径；daemon 另将 canonical `WorkDir/.git` 整体放入 `denyWrite`，普通 checkout 的 metadata directory 与 worktree gitdir pointer 都只能经 `git-mcp-server` 修改。
- SRT mandatory write denies 保留，包括 `.git/config`、`.git/hooks`、shell rc、`.ripgreprc`、`.mcp.json`、`.vscode`、`.idea`、`.claude/commands` 和 `.claude/agents`；这些路径即使位于 writable workspace 内也可能不可写，用户已接受。
- SRT `getDefaultWritePaths()` 中 HOME-relative defaults 必须通过 bridge 的 task-local `HOME` 落在 task HOME 内；`/tmp/claude` 与 `/private/tmp/claude` 必须放入 `denyWrite` 以抵消全局 compatibility grant。
- `/dev/stdout`、`/dev/stderr`、`/dev/null`、`/dev/tty` 等 SRT 所需 pseudo-device write 是明确的非持久 operational carve-out，不得把它描述成普通宿主目录写权限。
- 禁止 `filesystem.disabled`、`allowGitConfig`、weaker nested sandbox、`allowAllUnixSockets`、Apple Events 或 broad Mach lookup，除非未来独立 spec 明确改变这个决定。

### Network

- 必须使用 library API，而不是 SRT CLI：`SandboxManager.initialize(config, askCallback)` 的 callback 对未知 `{host, port}` 返回 allow。
- 初始 config 使用空 `allowedDomains` / `deniedDomains`、`strictAllowlist: false`、`allowLocalBinding: true`；不得用无效的 bare `"*"` allow pattern 冒充 allow-all。
- SRT proxy 仍是 network mediator；不承诺 raw UDP、绕过 proxy 的协议或忽略 proxy env 的程序可联网。
- Linux 必须同时证明两条 loopback 路径：sandbox 内 `localhost` bind/connect 用于开发服务；daemon-owned Multica loopback URL 通过 host proxy 路径可达。实现不得用一个含 private CIDR/`127.0.0.1` 的 inherited `NO_PROXY` 让 host endpoint 绕过 proxy，也不得为了 host endpoint 破坏 sandbox-local `localhost`。
- host 对 Linux sandbox 内 dev server 的反向可达性不在首发保证内；保证的是 sandbox process tree 内部的 bind/connect。
- ambient corporate parent proxy 在 SRT 覆盖 child proxy env 之前解析；其凭据不得出现在日志。

### Installation and failure

- 用户负责预装 Node、SRT 和平台依赖；Multica 不下载、安装、bundle、publish、升级或卸载它们。
- 首次实现只接受通过 Slice 00/01 验证的 `@anthropic-ai/sandbox-runtime` `0.0.67` package contract。扩展版本范围必须重新跑相同 behavioral matrix，并更新 allowlist 与 README。
- `srt --version` 不作为证据。解析 `srt` executable 的 canonical package layout、`package.json`、ESM exports 和文件 identity。
- SRT 未被选择时，不要求依赖存在。SRT 被选择而 probe 不通过时，task 在 runtime 接收 prompt 前失败；daemon 可继续服务不使用 SRT 的 task。
- 不提供 container、Docker、额外 Seatbelt/bwrap layer 或 named-profile fallback。

### Compatibility

- 没有 DB schema/data migration、deploy-order dance、compat shim 或 dual config owner。
- 新 config 完全缺失时保持当前 legacy behavior。
- 删除 `MULTICA_CODEX_PERMISSION_PROFILE` 和 `Config.CodexPermissionProfileEnabled`；旧 env var 不再解析，单独设置它与未设置相同。
- Codex named permission profile 的实现和 capability proof 保留，但改由新 daemon-local selection 的 `codex-permission-profile` value 选择。

## 3. Daemon-local configuration contract

唯一持久 owner 是本机 profile 对应的 `~/.multica[/profiles/<name>]/config.json`。不新增 server/project/agent/runtime-profile 字段，也不新增 sandbox selection env 或 daemon flag。

```json
{
  "agent_sandbox": {
    "default": "legacy",
    "providers": {
      "codex": "anthropic-srt",
      "claude": "anthropic-srt",
      "kimi": "anthropic-srt",
      "grok": "anthropic-srt"
    }
  }
}
```

CLI writes the same local structure:

```bash
multica config set agent_sandbox.default anthropic-srt
multica config set agent_sandbox.providers.codex codex-permission-profile
multica config set agent_sandbox.providers.claude legacy
```

Resolution is `provider override > default > legacy`。合法 values：

| Value | Meaning |
| --- | --- |
| `legacy` | 当前 provider 行为，不启用 SRT；Codex 也不启用 named permission profile |
| `anthropic-srt` | 外层 SRT 是唯一 OS sandbox；只对四个首发 provider 合法 |
| `codex-permission-profile` | 现有 Codex named permission profile；只对 Codex 合法 |

`default` 同样经过 provider/value validation。例如 default 为 `anthropic-srt` 时，未 override 的其他 provider task 必须报 unsupported，而不是落回 `legacy`。

## 4. End-state architecture

```text
local CLI config
      │
      ▼
daemon SandboxPolicySet ── resolves once per task
      │
      ├── legacy / codex-permission-profile ── existing mutually-exclusive path
      │
      └── anthropic-srt
              │
              ├── sandbox.TaskPaths (execenv materializes it)
              │      ├── WorkDir
              │      ├── TaskHome
              │      ├── TaskTemp
              │      ├── provider TaskStateDir / optional IssueStateDir
              │      └── read-only ControlDir
              │
              ├── provider inner-policy adapter
              │      └── unrestricted + no prompt
              │
              └── agent RuntimeProcessLauncher
                     └── srt Launcher → Node bridge → SRT → runtime tree
```

### Single-owner invariants

1. `server/internal/daemon` 的 typed `SandboxPolicySet` 是唯一 selection owner；它为每个 task 只 resolve 一次并传递 immutable snapshot。
2. `server/internal/daemon/execenv` 是目录 materialization/seed 的唯一 owner；纯 `server/pkg/sandbox.TaskPaths` 是 canonical path contract 的唯一 owner。SRT package 和 provider backend 都不自行拼路径。
3. `server/pkg/agent` 的 `RuntimeProcessLauncher` 是实际 task runtime process creation、readiness 与 process-tree lifecycle 的唯一 seam；四个 backend 不直接调用 `exec.CommandContext` 启动 task runtime，也不取得 raw `*exec.Cmd` 后另行 signal。
4. `server/pkg/sandbox/srt` 是 SRT install resolution、module identity、Node bridge、policy serialization、ask callback、proxy lifecycle、argv quoting 和 cleanup 的唯一 owner。
5. provider adapter 只拥有该 runtime 的 inner approval/sandbox mode 与 state seed；它看不到 SRT config shape。
6. Codex 一次 run 恰有一个 OS policy owner：legacy、named permission profile 或 SRT；union type 使 nested combination 无法构造。
7. custom env 的 managed security names 在用户值之后由 daemon 覆盖；custom args/fixed args 不得选择、关闭或重配 outer sandbox。
8. SRT runner/module/control data 位于 writable roots 外；runtime 不能修改自己的 wrapper 或 launch policy。
9. selected SRT path 的每个错误都是 terminal；不存在 direct retry、provider fallback 或 “best effort” root widening。
10. 最终代码读起来应像从一开始就有 `SandboxPolicySet`、`sandbox.TaskPaths` 和 `RuntimeProcessLauncher`，而不是旧 Codex bool 外再套一层 SRT branch。

## 5. Verified fact ledger

以下为 2026-08-04 规划时的 verified facts；行为会变化的外部事实必须由对应 slice 重新 probe：

- **F1 — Four direct spawn points.** Claude、Kimi、Codex、Grok 的 task runtime 分别在 [`claude.go`](../../server/pkg/agent/claude.go)、[`kimi.go`](../../server/pkg/agent/kimi.go)、[`codex.go`](../../server/pkg/agent/codex.go)、[`grok.go`](../../server/pkg/agent/grok.go) 直接调用 `exec.CommandContext`，所以 wrapper 必须提升到一个 typed launcher seam。
- **F2 — Current selector is Codex-only bool.** [`daemon/config.go`](../../server/internal/daemon/config.go)、[`daemon.go`](../../server/internal/daemon/daemon.go) 与 [`execenv`](../../server/internal/daemon/execenv/) 以 `MULTICA_CODEX_PERMISSION_PROFILE` / `CodexPermissionProfileEnabled` 分支；新 selection 会替换它而不是平行保留。
- **F3 — Existing local roots.** [`task_home.go`](../../server/internal/daemon/execenv/task_home.go) 已有 task HOME/XDG redirect 与 credential symlink pattern；`Environment` 已有 `TaskHome`、`TaskTempDir`、`CodexHome`，但仍是 Codex-centric。
- **F4 — SRT research baseline.** 官方 [sandbox-runtime source snapshot](https://github.com/anthropic-experimental/sandbox-runtime/tree/295f0e1af832131efe40db22f2c65a57f461d849) 为 package `0.0.67`、Node `>=20.11`、research preview。
- **F5 — CLI cannot express open callback.** SRT CLI 调用 `SandboxManager.initialize(runtimeConfig)` 而不传 ask callback；library API 接受 callback。Multica 必须使用薄 Node bridge 调 library。
- **F6 — Installed module discovery is non-standard.** 当前已安装 `srt` 是指向 package `dist/cli.js` 的 symlink；相邻 `dist/index.js` 可 import，而 repo 内 bare `import('@anthropic-ai/sandbox-runtime')` 无法解析 global npm package。`srt --version` 当前显示 `1.0.0` fallback，不是 package `0.0.67`。
- **F7 — SRT widens writes unless neutralized.** `getDefaultWritePaths()` 总会 union `/tmp/claude`、`/private/tmp/claude`、HOME-relative npm/Claude debug 路径与 pseudo-devices；`denyWrite` 优先于 `allowWrite`，因此全局 temp defaults 可被 exact deny neutralize。
- **F8 — Linux is a namespace/proxy boundary.** SRT 在 Linux 使用 bwrap network/PID namespaces、socat bridge 与 proxy env。它默认设置的 `NO_PROXY` 含 loopback/private ranges，不能未经测试直接用于 host-loopback + sandbox-local-loopback 双契约。
- **F9 — Existing inner autonomy.** Claude 已用 `bypassPermissions`，Grok 已用 `--always-approve`，Kimi ACP 由 protocol handler 处理 permission requests；Codex 有 app-server policy projection。每个 adapter 仍须证明“无人值守”与“无第二 OS owner”。
- **F10 — Existing Codex named-profile contract stays valid.** [`2026-07-28 Codex plan`](../../docs/plans/2026-07-28-001-codex-workspace-write-network-allowlist-plan.md) 与当前 implementation 是 SRT 的平行选项，不应被改造成 SRT 内层或 compatibility wrapper。
- **F11 — The supported package has no exports map.** 实装的 `0.0.67` package 用 `type=module`、`main=./dist/index.js` 和 `dist/index.js` 具名导出暴露 library API，但 `package.json` 没有 `exports` 字段；resolver 验证真实 module contract，不能要求不存在的 exports map。
- **F12 — POSIX proxy env is part of the wrapped command.** `wrapWithSandboxArgv` 在 macOS/Linux 将 proxy/TMPDIR/`NO_PROXY` 烘进 shell command，而不是只放在返回的 `env`；host-loopback split 因此必须在最内层、同一 audited quoting path 中覆盖 `NO_PROXY`。同时 SRT mux socket 位于 `CLAUDE_CODE_TMPDIR`，macOS 的 Unix socket path limit 要求 daemon 创建短路径 task temp，不能直接复用深层 worktree temp。
- **F13 — Linux conformance host is capable.** NUC 是 x86_64 Arch Linux，Node、bwrap、socat、rg、unprivileged user/PID/network namespaces 与 seccomp capability probes 已绿，且无 AppArmor userns 限制。Slice 01 使用 exact `0.0.67` package 的临时副本完成真实矩阵；`/private/tmp/claude` 通过一次性外层 user/mount namespace 物化，避免用 `ENOENT` 冒充 deny 成功，未修改宿主 root filesystem。
- **F14 — Claude Code 2.1.212 has the required external-boundary controls, subject to an effective-policy gate.** 实装 generation 暴露 `CLAUDE_CONFIG_DIR`、`--permission-mode bypassPermissions`、`--settings`、`--setting-sources`、`--mcp-config`、`--strict-mcp-config` 与 top-level `--bg/--background`。`CLAUDE_CONFIG_DIR` 接管 `.claude.json` 和 Claude mutable state；daemon-owned settings 的 `sandbox.enabled=false` 与 `CLAUDE_CODE_FORCE_SANDBOX=0` 请求关闭 runtime-native OS sandbox。实际测试还证明无 prompt 的 stream-json `set_permission_mode` control request 会回报有效 bypass，而 admin policy 可拒绝它；因此 selected launch 在 SRT 内先执行该 control proof，并在存在 file/MDM、remote 或 `policyHelper` managed source 时 fail closed。默认测试以 fake CLI pin 此 capability contract；credential-requiring real smoke 留在 Slice 09。

## 6. Slice graph

```text
00 SRT installation + bridge contract
 └── 01 real boundary conformance (kill gate)

02 daemon-local selection ─────────────────────────────┐
03 runtime process launcher ───────────────────────┐    │
04 task sandbox paths ─────────────────────────┐   │    │
00 + 01 ───────────────────────────────────────┼───┘    │
                                               │        │
                          ┌────────────────────┼────────┤
                          ▼                    ▼        ▼
                      05 Codex             06 Claude  07 Kimi  08 Grok
                          └──────────────┬─────┴──────────┘
                                         ▼
                           09 daemon orchestration + platform smokes
                                         │
                                         ▼
                           10 operator docs + final full review
```

Slices 02、03、04 在 00 的 public contract 确定后可以相互独立推进；provider slices 只有在 01 的双平台 security matrix 通过后才可开始。

## 7. Review map

| Slice | Provisional tier | Fact setting the tier | Primary verdict |
| --- | --- | --- | --- |
| 00 | High | 0.0.x ESM/global install + string shell wrapper | 能否稳定加载并无损代理 runtime protocol |
| 01 | High | 真正的 filesystem/network/PID boundary | 是否同时满足正向可用性与负向隔离 |
| 02 | Medium | selector 错误会静默选错 owner | typed config 是否穷尽并 fail closed |
| 03 | High | 四个 backend 有不同 stdio/cancel lifecycle | 是否只有一个 launch/lifecycle owner |
| 04 | High | writable root 或 credential symlink 可越界 | 路径闭集是否 canonical、可复用且不可重定向 |
| 05 | High | Codex 有三个已有 policy layer | named profile 与 SRT 是否构造级互斥 |
| 06 | High | Claude state/MCP/termination 都是 process-tree sensitive | state 与 descendants 是否留在边界内 |
| 07 | High | Kimi permission 是 ACP protocol 行为且 state env 有版本漂移 | installed generation 是否可证明无人值守 |
| 08 | High | Grok ACP late-message/state 与外层 supervisor 交互 | inner sandbox/approval owner 是否唯一 |
| 09 | High | daemon branch 可绕过正确组件 | selected SRT 是否端到端无 fallback |
| 10 | High | security feature 需要 feature-wide verdict | docs 与实际 probes 是否同一事实 |

实现时按实际 diff 重新分级；任何扩大 blast radius 的 slice 向上调整。Slice 10 必须执行完整 feature-wide review，不能用各 slice 的局部 review 代替。

## 8. Recursive fog audit and kill gates

以下未知量不能留到 provider 接入时“顺便解决”：

1. **安装 layout / identity：** npm symlink 已知可行；pnpm、Homebrew wrapper 或 shim 只有被 Slice 00 明确支持并测试才可接受，否则给 actionable rejection。
2. **argv 与 stdio：** SRT 的 POSIX API最终进入 shell string。空参数、换行、引号、Unicode、`$()`、backticks、leading dash 必须 byte-exact；任何 stdout diagnostic 都会破坏 JSON-RPC/ACP。
3. **process tree：** Node → shell → bwrap/apply-seccomp → runtime 的 cancel 必须清理 grandchildren、proxy 和 socat；不能仅观察原有 process group。
4. **默认写 grant：** `/tmp/claude` 与 `/private/tmp/claude` 的 deny 是否在 macOS/Linux 真正优先，HOME-relative defaults 是否确实落入 task HOME。
5. **loopback split：** child-local dev service 与 host-local Multica endpoint 必须同时工作；测试要区分两者，不能只 `curl 127.0.0.1` 一次。
6. **Linux host prerequisites：** bwrap/socat/rg、user namespaces、Ubuntu AppArmor restriction 与 nested container 环境必须产生明确 capability verdict；首发禁止 weaker nested mode。
7. **runtime state：** 每个 provider 的 login refresh、fresh、resume、model discovery 和 subprocess write set 需由自己的 slice census；新路径出现未知写根时失败，不自动 widen。
8. **runtime version drift：** Claude/Kimi/Grok 的 state env 或 inner sandbox flag 若无法在已安装 generation 上证明，那个 provider 的 SRT selection 失败；其他 provider 不因此 fallback。

Slice 00 或 01 的 kill gate 失败时，唯一合法进展是把 finding 写回本 README、重新切 slice，并保持 `anthropic-srt` 不可选；不是继续做 UI/config 或先接一个 provider。

## 9. Scope firewalls

- 不做通用图形化 workflow，也不改变 Symphony/workspace design。
- 不做 multi-repo workspace sync；本 spec 只消费 daemon 已解析的 `WorkDir`。
- 不改 async subagent 开关、transport 或 parent-turn 生命周期。
- 不限制 daemon-executed MCP / remote tools，不重新设计 `git-mcp-server`。
- 不保证 confidentiality、secret non-readability 或 data-loss prevention。
- 不保证 raw UDP、direct DNS socket、host→Linux-sandbox dev-server reachability、Apple Events、Docker socket或任意 Unix socket。
- 不增加 Windows SRT、container fallback、dependency installer、auto-update、vendored Node/SRT 或 release package。
- 不增加数据库表、server-side policy、frontend setting、agent/project/runtime-profile setting。
- 不迁移旧 env、旧 session/state 数据；不做 compatibility alias。
- 不触碰 `apps/web/next-env.d.ts` 的用户修改。

## 10. Synthesis record and rejected alternatives

本计划综合了 three independent drafts：fewest-slices、risk-first、seam-quality，并混用了 Codex 与 Claude model families。

- **拒绝 two-slice vertical cut。** 它让 library discovery、shell quoting、process cleanup、四个 state adapter 和 daemon selection 共用一次验收；任何失败都无法定位，也会迫使实现者在单个 slice 内发明架构。
- **保留 risk-first 的两级 kill gate。** 先证明 bridge transport，再证明真实 OS boundary，能在触碰四个 provider 前否定错误前提。
- **保留 seam-quality 的 provider separation。** Codex、Claude、Kimi、Grok 的 inner policy 与 state semantics 不同；共享 launcher，但不共享一个模糊的“provider support” slice。
- **拒绝四套 SRT wrapper。** 四个 backend 只消费 `RuntimeProcessLauncher`；SRT argv/config 不进入 provider 文件。
- **拒绝把整个 env root / real HOME 设为 writable。** `local_directory` 使 WorkDir 可在 env root 外，而 env root 内还有 control/config sidecars；写根必须是 named exact paths。
- **拒绝直接调用 `srt` CLI。** CLI 无法提供动态 allow callback，且 `--version` 不是可信 package identity。
- **拒绝默认启用或自动 fallback。** SRT 是显式 opt-in；健康检查失败即 task failure。

## 11. Definition of done

Feature 完成需要同时满足：

- 四个 provider 均可通过 local config 选择 `anthropic-srt`，并在 macOS/Linux 运行真实 task smoke。
- filesystem positive/negative、symlink escape、mandatory deny、network callback、host/sandbox loopback split、process-tree cancellation 在两平台的 real SRT matrix 全绿。
- Codex matrix 证明 `legacy` / `codex-permission-profile` / `anthropic-srt` 恰有一个 owner。
- config、custom args/env、project、runtime profile 无法选择、关闭或扩大 SRT。
- 所有 SRT phase failures 在 prompt 前或 task 内 fail closed，且测试证明没有 direct/named/legacy retry。
- Windows 与 unsupported provider 给 deterministic unsupported errors。
- 根 README 列出用户要安装的 Node/SRT/macOS/Linux dependencies、显式 opt-in、支持版本/平台、network 限制、residual risk、MCP 与 git broker 边界；没有 installer code。
- Targeted tests、`make test`、`make check`、tagged macOS/Linux SRT smokes、`git diff --check` 与最终 high-risk full review 完成。
- `apps/web/next-env.d.ts` 保持用户原状。

所有 slice 完成后使用 `close-spec` 将本计划归档为 durable rationale，而不是把 build ladder 永久留作实现文档。

## 12. Sources

- [Anthropic Sandbox Runtime repository](https://github.com/anthropic-experimental/sandbox-runtime)
- [SRT research snapshot used for planning](https://github.com/anthropic-experimental/sandbox-runtime/tree/295f0e1af832131efe40db22f2c65a57f461d849)
- [Existing Codex named permission-profile plan](../../docs/plans/2026-07-28-001-codex-workspace-write-network-allowlist-plan.md)
- [Agent backend boundary](../../server/pkg/agent/agent.go)
- [Daemon configuration](../../server/internal/daemon/config.go)
- [Execution environment](../../server/internal/daemon/execenv/execenv.go)
- [Local CLI configuration](../../server/internal/cli/config.go)
