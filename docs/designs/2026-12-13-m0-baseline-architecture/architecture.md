---
title: agent-fleet 总体架构（M0 标准基线）
category: design
date: 2026-12-13
status: active
milestone: M0
---

# agent-fleet 总体架构

> 状态：**v1 草案（标准基线）**。本文件与同目录 `data-model.md`、`protocol.md`、`state-machines.md`、`adapters.md` 共同构成项目 M0 阶段的“标准”（文档管理体系与最新索引见 `docs/README.md`）。
> 代码层面的唯一真相是 `proto/` 包；文档中的状态机图由 `go run ./cmd/fsmdoc` 从代码生成，CI 测试保证二者一致。

## 1. 目标与非目标

**目标**

1. 一台控制端管理几十～上百台机器上的异构 AI Coding Agent（Claude Code、Codex、Zcode、DeepSeek Harness、任意 CLI）。
2. 五层组织：目标组 / 机器组 / 智能体类型 / 项目 / 会话，任意维度筛选、聚合、批量派发。
3. **发完即走**：GUI 下达指令后可关机；目标机在线即执行、离线则排队；重新打开 GUI 时增量同步。
4. 最小侵入：受控机零污染、业务仓零污染、Agent 零魔改、Daemon 重启不杀任务。

**非目标（v1）**

- Hub 不调用 LLM、不保管任何 Agent 的 API Key / OAuth 凭据。
- 不做工单审批流、不绑定特定 Git 平台。
- 不做 Hub 多活高可用（单实例 + 备份即可；存储层留好接口）。

## 2. 组件总览

```mermaid
flowchart LR
  subgraph Operator["控制端（可随时关机）"]
    GUI["GUI<br/>Web / Tauri"]
  end
  subgraph VPS["公网 VPS"]
    HUB["Hub<br/>REST + WSS<br/>SQLite→Postgres"]
  end
  subgraph Node["受控机 × N（Linux / macOS / Windows）"]
    D["fleet-daemon<br/>单文件静态二进制"]
    R1["runner (sess A)"]
    R2["runner (sess B)"]
    A1["claude -p ..."]
    A2["codex exec ..."]
    D -- "本地控制通道（AF_UNIX / 命名管道）<br/>+ events.jsonl" --> R1
    D --> R2
    R1 --> A1
    R2 --> A2
  end
  GUI -- "HTTPS REST<br/>WSS /v1/api/stream" --> HUB
  D -- "出站 WSS /v1/node/connect<br/>Ed25519 挑战鉴权" --> HUB
```

| 组件 | 职责 | 不做什么 |
|---|---|---|
| **Hub** | 持久化五层配置、派发与离线指令队列、会话状态、事件存档、变更流（sync feed）、节点鉴权与路由 | 不调 LLM，不存 Agent 凭据，不主动连节点 |
| **fleet-daemon** | 出站连 Hub；上报本机资源与 Agent 清单；接收指令并持久化；管理 runner；把会话事件写入本地发件箱并可靠上送 | 不监听网络端口，不需要 root，不写业务仓 |
| **runner** | 每个会话一个独立宿主进程（同一二进制的 `runner` 子命令，脱离 daemon 进程组），驱动 Adapter 执行回合，事件落盘 | 不直接与 Hub 通信 |
| **Adapter** | 把某种 Agent 的原生接口（stream-json / JSON / PTY）翻译为统一的会话事件 | 不修改 Agent，不接管凭据 |
| **GUI** | 五层树 + 多维筛选、注意力收件箱、会话详情抽屉、派发与审批 | 不直连节点 |

## 3. 关键架构决策（ADR 摘要）

| # | 决策 | 理由 |
|---|---|---|
| D1 | Hub / Daemon 用 **Go**；GUI 用 **Web（React + TS）**，后期 Tauri 套壳 | 静态交叉编译（含 Windows）、无 CGO；Web 生态在终端/diff 视图最成熟 |
| D2 | **单一 Monorepo**，`proto/` 是唯一真相；GUI 的 TS 类型从 Go 生成 | 协议改一次只发一个 PR |
| D3 | Hub 部署在**公网 VPS**，节点**纯出站 WSS**；Tailscale 只是可选网络层 | 跨家宽/机房/NAT 通用 |
| D4 | 存储 v1 用 **SQLite（modernc，纯 Go，WAL）**，通过 `hub/store` 接口隔离，后续可换 Postgres | 单实例零运维；百台规模足够 |
| D5 | 会话执行宿主统一为**自研 runner 进程**（三平台一致），不依赖 tmux | Windows 无 tmux；行为一致；tmux 可作为 PTY 适配器的可选后端 |
| D6 | 可靠投递采用**双向序号流 + 持久化发件箱 + 累计确认（at-least-once + 幂等）** | 离线排队、断线重连、Daemon 重启都不丢消息 |
| D7 | **节点是执行状态的权威**，Hub 是派发/配置/取消意图的权威 | 避免离线期间两端状态分叉无法收敛 |
| D8 | 节点本地 **policy 文件优先级高于 Hub**（允许的项目根、Agent 类型、最高自治档位） | Hub 被攻破时限制爆炸半径 |
| D9 | Daemon 自更新包由**独立发布密钥签名**，Hub 只分发不签名 | Hub 被攻破也不能推任意二进制 |
| D10 | GUI 同步采用**全局单调 `hub_seq` 变更流** + 可选快照 | 关机多日后打开也能一次增量拉齐 |

## 4. 核心概念

- **Dispatch（派发）**：用户一次下达的意图 = 指令文本 + 目标选择器（目标组/机器组/节点/Agent 类型/项目）+ 自治档位。Hub 将其**扇出**为若干 Session，每个 Session 生成一条 `session.start` Command。
- **Command（指令）**：Hub→Node 的**投递单元**，生命周期只覆盖“送达 + 被节点应用”，见 `Command` 状态机。
- **Session（会话）**：长期存在的执行单元，绑定一台节点上的一个 Agent 与一个项目；由多个 **Turn（回合）** 组成，每个回合由一条指令（首条或追加）触发。执行进度由 `Session` 状态机表达。
- **Event（事件）**：Node→Hub 的可靠上送单元（会话消息、状态变化、审批请求、Git 摘要、节点清单……）。
- **Change（变更）**：Hub 内任何实体的变化写入全局有序变更流，GUI 用游标增量同步。
- **Attention Bucket（注意力分桶）**：由会话状态派生——`waiting` / `error` / `completed` / `running`，见 `proto/inbox.go`。

## 5. 关键流程

### 5.1 派发 → 离线排队 → 执行 → 增量同步

```mermaid
sequenceDiagram
  autonumber
  participant G as GUI
  participant H as Hub
  participant D as Daemon(离线→上线)
  participant R as Runner
  G->>H: POST /v1/api/dispatches (Idempotency-Key)
  H->>H: 扇出 Session(pending) + Command(queued, cseq=N)
  H-->>G: 201 {dispatch, sessions}
  Note over G: 用户关机离开
  D->>H: WSS connect + hello.auth(last_cseq=N-1)
  H->>D: cmd(seq=N, session.start)
  D->>D: 持久化指令，last_cseq=N
  D->>H: ack=N（传输确认 → Command.delivered）
  D->>H: evt command.accepted（Command.accepted, Session.starting）
  D->>R: 脱离式启动 runner
  R->>R: Adapter 执行回合，写 events.jsonl
  D->>H: evt session.message / plan.update / session.state(running)
  R->>R: 回合结束
  D->>H: evt turn.completed + session.state(idle)
  Note over G: 用户回来打开 GUI
  G->>H: GET /v1/api/sync?after=<cursor>
  H-->>G: changes[] + next cursor
```

### 5.2 Daemon 重启 / 升级不杀任务

1. runner 以脱离方式启动（Unix：`setsid`；Windows：`DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP | CREATE_BREAKAWAY_FROM_JOB`），不随 daemon 退出。
2. 每个会话的状态目录：`<state>/sessions/<session_id>/{spec.json, meta.json, turn.json, events.jsonl, runner.log}`；控制通道地址见 `daemon/ipc`。
3. daemon 启动时扫描该目录：控制通道可连 → 重新接管；`events.jsonl` 从已持久化的读取偏移继续读；pid 不存在且回合未结束 → 上报 `session.state = lost`。

### 5.3 审批（gated 档位）

Agent 请求权限 → Adapter 产出 `approval.request` → Session 进入 `awaiting_approval` → Hub 落 Approval(pending) → GUI 收件箱 Waiting → 用户决定 → Hub 发 `approval.decide` Command → runner 回传给 Agent → Session 回到 `running`。
`full_auto` 档位下由节点按策略直接自动批准，并上报一条 `auto_approved` 的 Approval 供审计。

## 6. 最小侵入约束 → 落地规则

| 约束 | 落地规则（代码评审检查项） |
|---|---|
| 受控机零污染 | daemon 单文件；只写 `UserConfigDir/agent-fleet` 与 `UserStateDir/agent-fleet`；用户态自启动（systemd --user / LaunchAgents / 计划任务“登录时”）；不监听任何网络端口（本地控制通道：Linux/macOS 用 AF_UNIX，Windows 用仅限当前用户的命名管道） |
| 业务仓零污染 | 任何代码不得在项目目录创建文件；worktree 放在 `<data>/worktrees/<project_id>/<session_id>`；项目元数据只存 Hub |
| Agent 零魔改 | 只调用官方 CLI 的公开参数；复用本机已登录环境；从 `PATH` 探测 |
| 进程解耦 | runner 与 daemon 进程组分离；daemon 与 runner 间只通过文件 + 本地控制通道交互（见 `daemon/ipc`） |
| 心智最小侵入 | 自治档位 `full_auto` / `gated`，按 会话 > 目标组 > 项目 > 全局默认 逐级覆盖 |

## 7. 目录布局

```text
agent-fleet/
├── proto/           # 唯一真相：信封、消息、实体、枚举、状态机表（Go）
├── hub/             # 中心控制面：store（存储接口 + SQLite 实现 + schema）、api、nodegw、sync
├── daemon/          # 节点守护：config、identity、conn（连接状态机）、outbox、runner、policy
├── adapters/        # Adapter 接口 + claude / codex / zcode / deepseek / pty 实现
├── cmd/
│   ├── fleet-hub/       # Hub 入口
│   ├── fleet-daemon/    # Daemon 入口（含 runner 子命令）
│   └── fsmdoc/          # 从 proto 状态机表生成文档中的 Mermaid 图
├── gui/             # Web 控制台（React + TS），TS 类型由 proto 生成
├── deploy/          # docker-compose、systemd/launchd/计划任务模板、一键纳管脚本
└── docs/            # 标准文档
```

## 8. 节点本地文件布局

| 用途 | Linux | macOS | Windows |
|---|---|---|---|
| 配置 + 身份密钥 + policy | `~/.config/agent-fleet/` | `~/Library/Application Support/agent-fleet/` | `%APPDATA%\agent-fleet\` |
| 状态（发件箱、会话目录） | `~/.local/state/agent-fleet/` | `~/Library/Application Support/agent-fleet/state/` | `%LOCALAPPDATA%\agent-fleet\state\` |
| 数据（worktree、升级暂存） | `~/.local/share/agent-fleet/` | `~/Library/Application Support/agent-fleet/data/` | `%LOCALAPPDATA%\agent-fleet\data\` |

文件：`daemon.json`（Hub 地址、node_id）、`node.key`（Ed25519 私钥，0600）、`policy.json`（本地硬限制）、`state/outbox/`、`state/inbox.json`（已应用的 cseq）、`state/sessions/<id>/`。

## 9. 安全模型

- **传输**：非 loopback 一律 TLS（WSS/HTTPS）。
- **节点身份**：纳管时本地生成 Ed25519 密钥对，公钥登记到 Hub；每次连接做挑战签名（见协议 §3）。
- **纳管令牌**：一次性、TTL 默认 1 小时、Hub 只存哈希；可绑定预设的机器组与标签。
- **操作员**：v1 使用 Bearer API Token（Hub 存哈希）；后续 OIDC。
- **爆炸半径**：节点 `policy.json` 限制允许的项目根目录、Agent 类型、最高自治档位、是否允许终端接管；Hub 下发的指令超出则 `rejected(policy_denied)`。
- **自更新**：二进制 + 清单由离线发布密钥签名，daemon 内置公钥校验。
- **审计**：所有 Command、Approval 决策、操作员 API 调用落库，不可由 API 删除。

## 10. 规模与性能预算（v1）

- 节点 ≤ 300，并发会话 ≤ 2000，事件写入峰值 ≤ 500/s —— 单 SQLite（WAL）+ 批量事务足够。
- 心跳 20s，3 次未达标记离线；发件箱单批 ≤ 256 条或 ≤ 1 MiB。
- 大体积内容（完整 transcript、diff）不进事件流，按需经 RPC 拉取或以分块附件上送。

## 11. 里程碑

| 阶段 | 内容 |
|---|---|
| **M0 标准基线（当前）** | 文档 + `proto/` + 状态机表与测试 + 各组件骨架可编译 |
| **M1 闭环（已完成）** | 纳管、连接状态机、可靠指令/事件流、runner、Claude Code 适配器、内嵌 Web 控制台；`e2e/` 端到端测试覆盖离线排队、追加、审批、中断、重启、崩溃恢复、送达前取消与增量同步 |
| M2 异构 | Codex / PTY 兜底适配器、被动观测本地会话、审批流 |
| M3 运维 | 自更新灰度、worktree 并行、终端接管、Tauri 桌面端 |
