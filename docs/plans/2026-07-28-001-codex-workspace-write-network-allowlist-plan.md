---
title: Codex Workspace-Write, Open Network, and Auto-review - Plan
type: security
date: 2026-07-28
topic: codex-workspace-write-open-network-auto-review
artifact_contract: ce-unified-plan/v1
artifact_readiness: capability-verified
execution: code
---

# Codex Workspace-Write, Open Network, and Auto-review - Plan

> 本文定义 Multica 在一台开发用 macOS 主机上运行 Codex agent 时的首阶段权限边界。目标是停止用 `danger-full-access` 换取可用性，改用 Codex named permission profile 限制本地命令写入，同时保留完全开放的网络和无人值守 Auto-review。Host 级 egress 控制是后续独立增强，不属于本阶段。

> **后续 selection 计划：** 本文仍是 Codex named permission profile 的实现与安全契约；daemon-local 开关、其他 provider 的外层 sandbox、以及 Codex 在 named profile 与 Anthropic SRT 之间的互斥选择，已由 [`specs/anthropic-sandbox-runtime/`](../../specs/anthropic-sandbox-runtime/README.md) 接管。该 spec 尚未实现前，本文记录的现状仍有效；实现后以新 typed selection 取代本文的旧 boolean/env 入口，不把 named profile 嵌套进 SRT。

## Goal Capsule

- **Objective:** 在用户显式开启的本机实验路径中，Codex 本地命令只能写 task workspace、task-local HOME 和该 task 的精确临时目录；网络可访问公网、loopback 和 private/LAN 目标。
- **Primary consumer:** 实现该方案的 agent。
- **Deployment:** 只用于用户自己的开发机；通过默认关闭的本地环境开关启用，不改变其他 macOS runtime 的默认行为。
- **Codex lifecycle:** 继续使用用户安装的 Codex CLI；能力由运行时 probe 和真实 macOS smoke 决定，不由一个未经验证的版本常量猜测。
- **Approval posture:** 所有进入新路径的 task 强制使用 Codex Auto-review（“Approve for me”）及 Codex 内置 reviewer policy。用户配置和 agent 参数不能恢复人工 reviewer、auto-accept 或自定义 reviewer policy。
- **Compatibility posture:** 保留 workspace 外广泛读取能力；保留用户/agent MCP、apps 和其他 Codex host-side integrations，但明确将它们排除在本计划的本地命令写入保证之外。
- **Failure posture:** 新路径中任一 capability、配置所有权或有效策略无法证明时，task 不启动；绝不回退到 `danger-full-access` 或 legacy sandbox。

---

## 1. Product Intent

本阶段解决的核心风险是：为了让本地 Multica task 能联网而给 Codex `full access`，会让异常命令写到 workspace 之外。用户接受以下取舍：

- 网络完全开放，以兼容 package registry、GitHub、本地 Multica、开发服务和其他未知依赖。
- workspace 外读取仍遵循标准 workspace-write 语义，不把“禁止读取宿主文件”作为首阶段目标。
- 硬边界只声明到 Codex 在本机 sandbox 中执行的命令。MCP、apps、浏览器、daemon API 和其他宿主工具按各自授权模型运行。
- 首阶段只服务一台开发机，不承担 fleet rollout、旧版本兼容或所有 Multica macOS 用户的迁移承诺。

因此，本文不再设计 Multica host allowlist、repo checkout broker 或附件 storage-host 代理。未来如果需要精确 egress 控制，应另立计划，在不改变本文 filesystem contract 的前提下收紧 network profile。

---

## 2. Capability and Protocol Fact Ledger

2026-07-28 在目标开发机上先于实现完成了以下验证；这些事实覆盖本文早期示例中的假设，后续实现和 smoke 必须以本节为准：

- **F1 — Executable identity.** 当前用户安装的是 `/opt/homebrew/bin/codex` 指向的 OpenAI 签名 `codex-cli 0.145.0`，SHA-256 为 `1da3f4e0e96028b8a771814293c3033dafd1971f943f6c7e79b0897fe705f590`。版本仅用于本次诊断；生产 gate 绑定解析后的 real path 与 digest，app-server 每次 spawn 前重新解析并重新计算 digest，identity 缺失或漂移即 fail closed。
- **F2 — Profile/protocol support.** 隔离 `CODEX_HOME` 下的 `--strict-config`、`permissionProfile/list`、`config/read` 和真实 JSON-RPC probe 已证明这版 Codex 能解析 named profile；`initialize.capabilities.experimentalApi=true` 是 thread RPC 使用 named `permissions` 和 granular policy 的必要协商。生产 schema gate 只接受根 `properties`、可达 `oneOf` method variant、具体 response definition/enum 等结构证据；字段仅出现在 description 或无关 JSON 中不能通过。真实 app-server start/resume 仍是每个 task 的最终 effective-policy 证明。
- **F3 — Exact temp carve-out.** `extends = ":workspace"` 默认同时写 `$TMPDIR` 和整个 `/tmp`。要满足 G2，profile 必须显式设置 `:slash_tmp = "deny"`，同时在 config 渲染前把 `TMPDIR`/`TMP`/`TEMP` 指向 exact task temp，并把 task HOME 与 exact task temp 作为 workspace roots。Production materializer 的真实 Seatbelt smoke 已证明：子进程实际看到 daemon-owned `HOME`、`TMPDIR`、`TMP`、`TEMP`；workspace、task HOME、exact temp 都能 create/modify/delete；另一个 `/tmp`、真实 HOME sentinel 和只读 task `CODEX_HOME` 的 create/modify/delete 都被拒绝且预置内容未变化。新增的 symlink-escape probe 也证明：即使 symlink 位于可写 task HOME 内，只要 target 在真实 HOME sentinel，create/modify/delete 仍被 Seatbelt 拒绝。
- **F4 — Response provenance.** `thread/start` 和 history-backed `thread/resume` 响应会回显 `activePermissionProfile`、granular `approvalPolicy`、`approvalsReviewer`、runtime workspace roots 和兼容 `sandbox` 投影；兼容投影存在不代表 legacy owner 生效。Codex 的兼容 `workspaceWrite` 投影将 workspace 通过 runtime workspace roots 单独表达，`writableRoots` 只列出 HOME/temp 附加根；client 必须联合精确校验 workspace、task HOME 和 exact temp，并拒绝任何权限扩张。`turn/start` 接受同一组 policy 字段，但 0.145.0 的响应只有 `{ turn }`，不存在可校验的 policy provenance。因为当前 Multica execution 每次只发一个 turn，安全证明改为：紧邻该 turn 的 start/resume 响应必须先通过完整校验，随后 daemon 从同一个不可变 typed policy 构造 `turn/start`；不能虚构 turn response 中不存在的字段。
- **F5 — Network proxy semantics.** 当前需要显式启用 `features.network_proxy = true`；profile 的 `networkAccess=true` 响应本身不能证明 proxy 已启动。Production Seatbelt smoke 已证明全局 domain wildcard 下公开 HTTPS、npm registry、loopback HTTP、实际 private/LAN 地址 `10.23.228.105` 和 loopback bind 可用；裸 `getaddrinfo` 仍会被 Seatbelt 拒绝，因此本文的 DNS 保证是“代理感知工具可用 hostname 访问目标”，不是开放任意直连 DNS socket。
- **F6 — Rules are security input.** Codex `.rules` 的 `allow`/`prompt` 语义是请求在 sandbox 外运行命令。新路径不得加载 shared 或 trusted-project `.rules`；发现 project rules 必须作为 security conflict fail closed。`rules=true` 只允许没有外部 rule owner 时的 Codex 内置 eligible review，不能成为 G2/G5 的逃逸路径。
- **F7 — Runtime config mutation.** `thread/start` 会把 cwd trust 写回 task-local config。原子发布后的文件允许 Codex 添加这一无关 trust 记录，但 reuse 必须重新从 shared source 生成、重新扫描 project security namespace，不能把上一轮自动 trust 当作已验证策略复用。
- **F8 — Approval protocol.** command/file request 使用 `decline`；MCP elicitation 使用 `decline`。`item/permissions/requestApproval` 没有 decline variant，意外抵达 client 时返回空 `permissions` 的 turn-scoped response，绝不回显请求；正常情况下 `request_permissions=false` 应在 Codex 内部先行拒绝。MCP elicitation 在 0.145.0 中没有与 Auto-review `reviewId` 稳定关联的字段，因此本阶段始终 decline。
- **F9 — Production start/resume proof.** 使用 production materializer、capability probe 和 app-server backend 的真实 smoke 已在 0.145.0 上通过 fresh `thread/start` 与 history-backed `thread/resume`；两次 response 都通过三根闭集、named profile、granular policy、`auto_review`、runtime root 和 network 投影校验后，verification callback 恰好执行一次，随后才发送各自唯一的 model turn。正常的 `pwd`/纯文本 turn 没有产生 Auto-review lifecycle notification；这证明 client 能安全接受“无事件”的正常流程，不构成 allow/deny/timeout/warning 的真实触发证据，后者由协议 fixture 测试覆盖并在最终报告中明确区分。
- **F10 — Resume missing discriminator.** 0.145.0 对不存在 rollout 的真实 `thread/resume` 返回 JSON-RPC `code=-32600`，message 精确为 `no rollout found for thread id <requested-id>`。新路径只允许这一 typed、与请求 id 完全相符的组合回退 fresh；包含相同短语的 schema/policy 错误或其他 code 都 fail closed。Legacy path 的既有 fallback 行为不变。
- **F11 — Bounded config intake.** Project config 必须是非 symlink regular file，shared config 最终 target 必须是 regular file；二者上限均为 4 MiB。最终 preflight/materialization 在 production preparation helper 内运行，受 prepare context 和 process-tree termination 约束，因此 FIFO/device/巨型文件不能把主 daemon task goroutine 留在无界 read 中。若 helper 超时或被终止，task 不启动。

若后续真实 Seatbelt、Auto-review 或 private/LAN smoke 与这些事实不一致，立即停止启用新路径，追加本账本并重新修订计划；不得用 legacy/full-access fallback 掩盖差异。

---

## 3. Security Contract

### 3.1 Guaranteed boundary

对启用本计划的 Codex task，以下是不变量：

- **G1 — Named profile only.** 权限只由 daemon 生成的 named permission profile 表达；不得与 `sandbox_mode`、`sandbox_workspace_write`、`--sandbox` 或其他 legacy owner 混用。
- **G2 — Bounded local-command writes.** Codex 本地命令只能写：
  1. 当前 task workspace；
  2. daemon 为该 task 创建的 HOME；
  3. daemon 为该 task 创建的精确 `/tmp/multica-task-*` 目录。
- **G3 — Open network.** Sandboxed commands 通过 Codex network proxy 可以访问所有公网、loopback、link-local 和 private/LAN 目标。首阶段允许全局 domain wildcard，并显式允许 local binding；hostname 必须在代理感知工具中工作，但不承诺开放绕过 proxy 的直连 DNS socket。
- **G4 — Broad reads accepted.** workspace 外读取保持 Codex workspace profile 的兼容语义；本文不承诺 read confinement。
- **G5 — No permission expansion.** `sandbox_approval` 和 `request_permissions` 自动拒绝。Auto-review、rules 或任何 client response 都不能增加 writable roots 或切换到更宽权限。
- **G6 — Mandatory Auto-review.** 新建、恢复和后续 turn 都使用 `approvalsReviewer = auto_review`。Multica 不维护自定义 guardian policy，并移除会改变 reviewer 行为的用户 `[auto_review].policy`。
- **G7 — Same effective policy.** `thread/start`、`thread/resume` 和 `turn/start` 都显式选择同一个 daemon-owned profile、granular approval policy 和 reviewer。紧邻当前唯一 turn 的 start/resume 响应必须证明 policy 生效；`turn/start` 必须由同一个不可变 typed policy 生成并拒绝 legacy owner。当前协议不提供 turn response policy provenance，不能把该缺失误判为已回显。
- **G8 — Managed policy wins.** shared Codex config、project config、profile files、daemon args、runtime fixed args 和 agent `custom_args` 都不能覆盖上述 namespace。
- **G9 — Fail closed.** 不支持、无法探测、配置冲突、TOML 生成失败、proxy 启动失败、响应不一致或负向 smoke 失败都阻止 task 启动。
- **G10 — Local opt-in only.** 新路径由默认关闭的 `MULTICA_CODEX_PERMISSION_PROFILE=1` 启用。开关关闭时保持现有行为；开关开启后没有 legacy/full-access fallback。

### 3.2 Explicitly outside the guarantee

以下能力可以继续存在，但不受 G2 的 local-command write ceiling 约束：

- 用户级、agent 级或 plugin 提供的 MCP servers；
- Codex apps、browser/computer-use 或其他 host tools；
- Multica daemon/server 在宿主进程执行的操作；
- 其他 agent provider；
- task token 之外的外部系统授权。

它们必须在产品文案、日志和测试说明中标为独立信任边界。MCP elicitation 可以进入 Auto-review，但 reviewer 的批准不等于 MCP 受本地 command sandbox 限制。

### 3.3 Accepted residual risk

“广泛读取 + 完全开放网络”意味着恶意或被污染的本地命令可能读取宿主文件并外传其内容。用户为本机开发兼容性明确接受该风险；本计划只降低异常写入造成的宿主机破坏风险，而不声称提供完整数据防泄漏边界。

---

## 4. Target Policy Shape

每个 task 使用不可与普通项目配置碰撞的 daemon-owned profile id。下面只表达语义；实现必须用结构化 TOML 变换生成，不能把 task、prompt 或 URL 内容拼进配置：

```toml
default_permissions = "<daemon-owned-task-profile>"
approval_policy = { granular = { sandbox_approval = false, rules = true, mcp_elicitations = true, request_permissions = false, skill_approval = true } }
approvals_reviewer = "auto_review"

[permissions."<daemon-owned-task-profile>"]
extends = ":workspace"

[permissions."<daemon-owned-task-profile>".workspace_roots]
"<task-home>" = true
"<exact-task-temp>" = true

[permissions."<daemon-owned-task-profile>".filesystem]
":slash_tmp" = "deny"

[permissions."<daemon-owned-task-profile>".network]
enabled = true
allow_local_binding = true
mode = "full"

[permissions."<daemon-owned-task-profile>".network.domains]
"*" = "allow"
```

实现还必须启用当前 Codex 版本所需的 network proxy capability；对已验证的 0.145.0 是结构化写入 `features.network_proxy = true`。具体 feature key 属于能力探测结果，不作为跨版本不变量；可观察行为才是契约：代理感知工具可以按 hostname 访问公网、loopback 和 private/LAN，同时 workspace 外写入仍被 Seatbelt 拒绝。

Profile id、workspace roots 和 active policy 只来自 daemon 已解析的 task 环境。不得从 issue 内容、prompt、agent output、任意 URL 或 MCP 返回值获取。

---

## 5. Policy Ownership and Configuration Layers

Codex permission profiles 不与 legacy sandbox 配置组合，而且 project `.codex/config.toml` 的优先级高于 task-local user config。因此，仅在 `$CODEX_HOME/config.toml` 顶部写一个 block 不能形成硬边界。

新路径必须建立一个 security namespace owner：

1. 从用户 shared Codex home 复制兼容配置，但删除所有会选择、改变或绕过 permission profile、network proxy、approval policy、reviewer 和 reviewer policy 的表达。
2. 阻止 profile-file selection、legacy sandbox flags、additional writable roots、security-related `-c/--config` overrides 和等价的 shell-quoted/inline spelling。
3. 在 trusted project config 的有效层中发现上述 namespace 或 `.codex/rules` 时，拒绝 task 并给出可操作错误；task-local Codex home 不复制 shared `.rules`。不修改用户 repo，也不丢弃无关的 model、MCP 或普通项目配置。
4. 对最终 argv 和最终 TOML 做一次结构化验证，确认只有 daemon 是 security namespace owner。
5. 使用一次原子替换发布最终 task config。shared config 同步、清理、生成、解析或写入的任何失败，在新路径中都是 fatal。

现有 shell environment、memory、multi-agent 和 skill 配置仍需保留，但必须参与同一个最终 config validation，不能用一连串可能留下半写状态的独立 best-effort 更新破坏安全策略。

---

## 6. Runtime and App-server Contract

### 6.1 Environment creation order

安全配置所引用的路径必须先存在、后渲染：

1. 确定 task workspace。
2. 创建 task-local HOME，并设置 `HOME`、XDG 目录和常见 cache 环境变量。
3. 创建该 task 的精确短路径 temp 目录，并设置 `TMPDIR`、`TMP`、`TEMP`。
4. 用以上三个已解析路径生成 named profile。
5. 验证并原子发布 task-local Codex config。
6. 启动 Codex app-server。

Fresh 与 reuse 必须共用这一过程。Reuse 不能吞掉 HOME、temp、config 或 capability 错误后继续启动；接口需要能把具体错误传回 task。

### 6.2 Capability gate

版本号只用于诊断和 probe cache key。Gate 必须至少证明当前用户安装的 Codex：

- 能解析并列出 daemon 生成的 named profile；
- 在 `thread/start`、`thread/resume` 和 `turn/start` 接受 named `permissions`、granular approval policy 和 `auto_review`；
- 在 `thread/start` 和 history-backed `thread/resume` 返回可核验的 active profile、approval policy 和 reviewer；
- 能启动 permission-profile network proxy；
- 能发出或安全忽略当前 Auto-review lifecycle notifications；
- 在真实 macOS Seatbelt smoke 中同时满足正向可用性和负向写入隔离。

Probe 失败时提示用户升级或切换 Codex 安装路径，但不自动安装、切换版本或降级权限。

### 6.3 Start, resume, and turn

App-server client 在三个入口都从一个 typed policy 发送同一 policy selection。每次 start/resume 响应都必须校验：

- active permission profile id 与 task profile 相同；
- approval policy 与 daemon-owned granular policy 相同；
- approvals reviewer 为 `auto_review`；
- 没有同时激活 legacy sandbox owner。

`turn/start` 响应在当前协议中只含 turn，不做不存在的 provenance 校验；client 必须逐字段比较即将发送的 request 与刚刚通过 start/resume 校验的 immutable policy，并确认 request 没有 `sandboxPolicy`。如果未来协议开始回显 policy，再把 response 校验加入 capability gate。

Policy/schema/capability 错误不得被现有“resume 失败则 fresh start”逻辑吞掉。只有明确的 thread 不存在、rollout 缺失等会话恢复错误可以回退 fresh，而且 fresh request 仍使用同一 policy。

---

## 7. Approval and Review Behavior

Granular policy 固定为：

| Category | Value | Meaning |
| --- | --- | --- |
| `sandbox_approval` | `false` | 不能请求离开 sandbox |
| `request_permissions` | `false` | 不能动态扩张 filesystem/network 权限 |
| `rules` | `true` | eligible rule review 交给 Auto-review |
| `mcp_elicitations` | `true` | MCP elicitation 可交给 Auto-review；MCP 仍是独立信任边界 |
| `skill_approval` | `true` | eligible skill approval 交给 Auto-review |

Multica app-server client 不再 auto-accept command/file requests，也不再回显并授予 `item/permissions/requestApproval`。在正确的 Auto-review 流程下不应抵达 client 的 command、file 或 permission request，一旦抵达必须以协议支持的 deny/decline 结果 fail closed；permissions request 返回空 grant，而不是请求内容。0.145.0 的 MCP elicitation 无法与 review result 稳定关联，因此本阶段一律 decline。未知 server request 继续作为 turn error 处理。

Auto-review 事件只进入 task stream 的紧凑摘要：

- started；
- approved、denied、timeout 或 aborted；
- guardian warning；
- 一条经过长度限制和敏感信息清理的简短理由。

不把 unstable payload 的完整 action、路径、命令或未来字段定义成 Multica API 契约，也不承诺把 reviewer 的 token/cost 精确归因到现有 task usage。未知 status 不批准 action、不结束错误的 turn。

---

## 8. Implementation Units

### U1. Local opt-in and capability proof

在 daemon config 中加入默认关闭的本机环境开关，并将 capability 结果绑定到实际 executable identity。开关开启而 capability 不足时，Codex runtime 对该 task fail closed；不开启的主机不受本计划影响。

### U2. Task-local writable roots before policy materialization

把 task HOME 和精确 temp 的创建移到 Codex config 之前；fresh/reuse 使用相同的 typed inputs。Workspace、HOME、temp 是首阶段唯一允许的 write roots。

### U3. Single managed permission-profile transaction

用 namespace-aware TOML 变换替代 legacy sandbox block。保留无关用户配置，清除或拒绝所有安全 owner 冲突，最终一次性验证和原子写入。

### U4. Authoritative launch and app-server policy

集中规范化 daemon args、runtime fixed args 和 agent `custom_args`；所有编码形式经过同一 semantic filter。Start/resume/turn 显式选择同一 profile、approval policy 和 reviewer；start/resume 验证 response provenance，turn 验证 request ownership 和无 legacy owner。

### U5. Fail-closed approvals and compact review events

删除当前 auto-grant/permission echo 行为；按当前协议返回拒绝。单独处理 Auto-review notifications 和 guardian warning，不能让缺少普通 `item` wrapper 的 payload 被现有 item handler 丢弃。

### U6. Tests, diagnostics, and documentation

反转现有断言 danger fallback、sandbox args passthrough 和 approval auto-accept 的测试。更新 [`docs/codex-sandbox-troubleshooting.md`](../codex-sandbox-troubleshooting.md)，使其区分默认旧路径与本机 opt-in 新路径，并明确 residual risk 和升级提示。

实现所有权保持在现有边界：execution environment 与 task config 位于 [`server/internal/daemon/execenv/`](../../server/internal/daemon/execenv/)，daemon lifecycle 位于 [`server/internal/daemon/`](../../server/internal/daemon/)，Codex protocol integration 位于 [`server/pkg/agent/`](../../server/pkg/agent/)。

---

## 9. Verification Contract

### 9.1 Automated tests

- 开关默认关闭；只在显式启用时进入 named-profile path。
- 新路径的任何分支都不产生 `danger-full-access`、legacy sandbox fields 或权限 fallback。
- Fresh/reuse 都先创建 task HOME 和精确 temp，再生成同一 profile。
- Generated TOML round-trip 后只有一个 security owner；失败不覆盖最后一个有效文件。
- Shared config、project config、project `.rules`、profile file 和所有 CLI spelling 都不能改变 profile、roots、network、approval 或 reviewer；project security conflict 返回明确错误。
- `thread/start`、`thread/resume`、允许的 resume-to-fresh 和 `turn/start` 使用同一 immutable policy；start/resume response mismatch 失败，turn request mismatch 或 legacy field 失败。
- Unexpected command/file/permission approval requests 全部拒绝；不存在请求权限 echo。0.145.0 的 MCP elicitation 无法与 review 结果稳定关联，因此本阶段一律 decline。
- Auto-review started、approved、denied、timeout、aborted 和 warning 形成紧凑、可重放的 task messages；未知字段/status fail closed。
- Gate 对 unsupported、unparseable、probe failure 和 supported 四种结果有测试，版本号本身不能单独使 unsupported binary 通过。

### 9.2 Real macOS smoke

Smoke 必须使用该开发机实际安装的 Codex 和真实 Seatbelt，而不是只检查生成的 TOML：

1. 可在 workspace、task HOME 和精确 task temp 中创建、修改和删除文件。
2. 无法写入预先创建的 workspace 外 sentinel 目录，包括其他 `/tmp` 路径和真实 HOME。
3. 代理感知工具可以按 hostname 访问公开 HTTPS 目标和 package registry；记录直连 resolver/DNS socket 是否被 Seatbelt 拒绝。
4. 可以访问 loopback Multica/开发服务。
5. 在测试环境可用时，可以访问 private/LAN 目标。
6. `multica` CLI 能读取 task、提交评论、上传交付物。
7. Resume 后重复 filesystem 和 network 边界，结果不变。
8. Auto-review 的允许、拒绝、超时和 warning 都可见；越界写入不产生可批准 escape；含 `allow`/`prompt` project rule 的 disposable sentinel probe 不能越过 G2。
9. 含 project security namespace 或 `.codex/rules` 的 repo 在启动前被拒绝，无关 project config 仍可使用。

只有正向功能与负向隔离同时通过，才可在本机环境中设置 opt-in 开关。

### 9.3 Repository checks

- Targeted Go tests for daemon execenv、daemon lifecycle 和 Codex backend。
- `make test`。
- `make check`。
- `git diff --check`。

### 9.4 2026-07-28/29 verification status

以下状态是本轮实现的事实记录，不把 unit/protocol fixture 冒充真实 Seatbelt 或真实 reviewer 事件：

- **已通过：** production materializer + 当前安装 Codex 的真实 Seatbelt filesystem smoke，包括三个允许根的 create/modify/delete、其他 `/tmp`、真实 HOME、task `CODEX_HOME` 和 task-HOME symlink escape 的负向 sentinel。
- **已通过：** 公网 HTTPS、npm registry、loopback、实际 private/LAN `10.23.228.105`、loopback bind；直连 `getaddrinfo` 仍按 F5 被拒绝。
- **已通过：** fresh start 与 history-backed resume 的 effective response、verification callback 顺序、同一 immutable policy 和 executable identity 重验。相同三根闭集的直接 Seatbelt filesystem/network smoke 与 start/resume response 共同证明 profile 未改变；尚未让 resumed model turn 再逐条执行整个 filesystem/network script。
- **已通过自动化证据：** 开关/legacy invariance、fresh/reuse、single config owner、project conflict、CLI namespace、start/resume/turn、deny/empty grant、Auto-review 全状态 replay、mobile/web 可见性、capability 失败分类。
- **已通过 repository checks：** targeted daemon execenv/daemon/Codex backend、mobile review summary 与相关 typecheck；`make test ENV_FILE=.env.worktree` 的 migrations 和全量 Go race tests 均通过。
- **已通过完整 repository checks：** 旧 Playwright UI/API 断言已按当前产品契约修正，GitHub snapshot 数据库测试也改为按测试实例隔离；完整 `make check`（含 TypeScript、Go race tests 和真实 Chromium E2E）、`make test` 与 `git diff --check` 均通过。这些修复只恢复仓库验证基线，没有把 MCP 或其他排除项扩入 named-permission-profile 的生产实现。
- **未执行真实 task API mutation：** 本地没有可安全使用的真实 task-scoped server/auth fixture，因此没有用全局用户 token 代替 task token 去执行 `multica` read/comment/upload；这三项不能声称通过。
- **未观察到真实 reviewer outcome：** 正常 start/resume turn 的 `review_events=[]`。0.145.0 本轮没有可确定触发 approved/denied/timeout/warning 的无副作用输入；这些状态只由真实 schema 加协议 fixture 覆盖。越界写因 `request_permissions=false` 与 Seatbelt 直接拒绝，没有产生可批准 escape。
- **Project conflict 的正确 smoke 终点是 pre-start rejection：** project security namespace 与 `.codex/rules` 由 production preflight 在 Codex 启动前拒绝，无关 project config 可通过；因此 disposable rules case 不应再启动 Codex 尝试越界。

结论：实现保持默认关闭，`artifact_readiness` 仍为 `capability-verified`。在上述真实 task API、literal post-resume rerun 和真实 reviewer outcome 缺口被补齐或由用户明确接受替代证据前，不应把该环境开关设置成主机默认值；任何缺口都不允许用 legacy 或 `danger-full-access` fallback 补偿。

---

## 10. Failure and Diagnostic Behavior

- Capability 不足：task 不启动，报告 executable path、检测版本和需要的能力，不输出 token 或完整敏感路径。
- Security config conflict：指出冲突来自 shared、project、profile file 或 argv 哪一层及 namespace，不修改源配置。
- Config sync/parse/write 失败：task 不启动，旧的 task-local config 不得被当作有效策略复用。
- Network proxy 启动或行为 smoke 失败：task 失败，不关闭 proxy 或切换 full access。
- Reviewer unavailable、denied、timeout 或 payload invalid：action 不执行；task 可以寻找固定边界内的替代方案或明确失败。
- Resume policy 不一致：task 失败；不得以 fresh thread 掩盖安全错误。

启动日志记录 opt-in 状态、capability 结果、policy kind、writable-root 数量和 reviewer；不记录 token、完整用户路径、命令内容或 URL query。Task stream 仅记录紧凑 review 摘要。

---

## 11. Deferred Security Work

以下发现与本阶段相邻，但不扩大本计划：

- 将完全开放网络收紧为 host/domain egress policy；
- workspace 外 read confinement；
- MCP/apps/browser/host tools 的统一外层 sandbox；
- unauthenticated loopback daemon endpoints 与 repo checkout 的 confused-deputy 风险；
- attachment download 的 token/workspace binding 与跨 workspace 风险；
- 其他 agent provider 的 filesystem/network 隔离（已由后续 [Anthropic SRT integration spec](../../specs/anthropic-sandbox-runtime/README.md) 拆分；不在本文回填实现）。

未来 egress 计划可以在同一个 named profile 上替换 network wildcard 和 local binding policy，但不得削弱本文的 filesystem、reviewer 和 fail-closed contract。

---

## 12. Resolved Decisions

本计划没有待用户决定的设计项。已确认：

- task-local writable roots 包含精确 temp 和 task HOME；
- 网络首阶段完全开放，包括公网、loopback 和 private/LAN；
- 保留标准 workspace-write 的广泛读取；
- 使用 named permission profile，不提供 legacy fallback；
- Auto-review 对新路径强制开启并使用 Codex 内置 policy；
- MCP elicitation、rules 和 skill approval 可进入 reviewer，但 MCP 等 host capabilities 不在 local-command guarantee 内；
- review stream 只提供紧凑状态与理由；
- trusted project config 一旦拥有安全 namespace 就 fail closed；
- trusted project `.codex/rules` 在新路径中属于安全冲突，不从 shared home 复制 rules；
- 仅在用户开发机通过本地环境开关启用；
- 继续使用用户安装的 Codex，并以 capability + macOS behavior gate 决定是否可运行。

最低支持版本不是开放设计决策：它只能在真实 smoke 后作为诊断信息记录，不能取代 capability gate。

---

## 13. Sources of Truth

- Multica execution policy ownership: [`server/internal/daemon/execenv/`](../../server/internal/daemon/execenv/)
- Multica daemon task lifecycle: [`server/internal/daemon/`](../../server/internal/daemon/)
- Codex app-server integration: [`server/pkg/agent/`](../../server/pkg/agent/)
- Existing incident guidance: [`docs/codex-sandbox-troubleshooting.md`](../codex-sandbox-troubleshooting.md)
- Codex permission profiles: <https://learn.chatgpt.com/docs/permissions>
- Codex sandbox and approvals: <https://learn.chatgpt.com/docs/agent-approvals-security>
- Codex Auto-review: <https://learn.chatgpt.com/docs/sandboxing/auto-review>
- Codex app-server protocol: <https://github.com/openai/codex/blob/main/codex-rs/app-server/README.md>
