---
title: M0 基线架构评审观点与 20 项问题剖析
category: idea
date: 2026-12-13
status: archived
milestone: M0.5
---

# M0 架构评审观点与核心问题剖析

> **评审对象**：`origin/main` @ `193f250`（`docs/designs/2026-12-13-m0-baseline-architecture/*` 与 `proto/`、`hub/`、`daemon/`、`adapters/`、`gui/`、`deploy/` 骨架代码）  
> **配套产出**：
> - 详细设计修订规格见 [`designs/2026-12-13-m0.5-design-updates/design-updates.md`](../../designs/2026-12-13-m0.5-design-updates/design-updates.md)
> - 分阶段落地计划见 [`plans/2026-12-13-m0.5-revision-and-roadmap/plan.md`](../../plans/2026-12-13-m0.5-revision-and-roadmap/plan.md)

---

## 1. M0 现有逻辑架构的四平面拆解

通读全部 M0 设计文档与代码骨架后，其逻辑架构可清晰归纳为四个平面：

```mermaid
flowchart TB
  subgraph P1["1. 组织与配置平面（Hub 权威）"]
    L1["目标组 GoalGroup"]
    L2["机器组 MachineGroup (M:N)"]
    L3["智能体 AgentKind + AgentInstall"]
    L4["项目 Project + ProjectLocation"]
    L5["会话 Session + Dispatch + Approval"]
    L1 & L2 & L3 & L4 --> L5
  end

  subgraph P2["2. 可靠控制与同步平面（proto/ 唯一真相）"]
    CSEQ["Hub → Node: cseq 有序可靠指令流 (noop 补洞)"]
    ESEQ["Node → Hub: eseq 有序可靠事件流 (本地发件箱)"]
    FEED["Hub → GUI: 全局单调 hub_seq 变更流 (changes 表)"]
  end

  subgraph P3["3. 节点执行与观测平面（Node 权威）"]
    DM["fleet-daemon (出站 WSS / Ed25519 / policy.json)"]
    RN["独立脱离 runner (控制通道 + events.jsonl)"]
    AD["Adapter (claude / codex / zcode / deepseek / pty)"]
    OB["被动观测 (读取原生会话记录 → observed)"]
    DM --> RN --> AD
    DM -.-> OB
  end

  subgraph P4["4. 控制台交互平面（Web SPA → Tauri）"]
    UI["五层树 + 注意力收件箱 + 详情抽屉 + 终端接管"]
  end

  P1 --> P2
  P2 <--> P3
  P2 <--> P4
```

---

## 2. 值得保留的 5 大架构亮点

1. **技术栈与部署模型精准**：纯 Go（`CGO_ENABLED=0`）单文件二进制 + 纯 Go SQLite（WAL）+ React/TS（`tygo` 生成类型，后期 Tauri 套壳）+ 公网 VPS 出站 WSS，完美契合三平台百台机群低运维目标。
2. **`proto/` 单一真相 + `cmd/fsmdoc` 防漂移**：7 个核心状态机声明式写在 `proto/states.go`，文档中的 Mermaid 图与转换表自动生成并由单测门禁守护。
3. **清晰的权威边界与纵深安全（ADR D7 / D8 / D9）**：Hub 管意图与配置，Node 管执行事实（单调 `state_version`）；本地 `policy.json` 封顶限制爆炸半径；自更新包由离线发布密钥签名。
4. **自研脱离式 `runner`（ADR D5）**：摆脱对 `tmux` 的依赖，天然覆盖 Windows，并实现 Daemon 重启/升级不杀运行中任务。
5. **零侵入业务仓**：外部 worktree 目录 + 用户态路径 + 不碰 Agent 凭据。

---

## 3. 核心架构观点与四大高风险隐患

将 M0 文档与代码逐行交叉核对，并放到 **“百台异构机器 + Linux/macOS/Windows 三端 + 发完即走关机 12 小时”** 的真实生产场景中推演后，核心观点如下：**顶层方向完全正确，但在进入 M1 编码前，必须通过一次 M0.5 修订消除 4 类结构性隐患**。

### 观点一：协议与状态机存在 4 处会直接卡死或连不上的 P0 缺陷
1. **`outbox.dropped` 制造 `eseq` 空洞死锁（U-02）**：发件箱超限（512 MiB）时删掉已分配 `eseq` 的旧 `session.message` 会留下序号缺口；而协议规定 Hub 收到 `seq > last_eseq + 1` 一律丢弃并要求重发，会导致 Node → Hub 事件流永久死锁。
2. **浏览器原生 WS 无法携带 `Authorization` Header（U-03）**：`hub/server.go` 把 `/v1/api/stream` 挂在 `Authorization` Header 鉴权中间件下，Web SPA 浏览器端根本无法建连；同时绝不能把长期 Bearer Token 放进 URL Query。
3. **`gated` 审批与“发完即走 12 小时”存在根本矛盾（U-04）**：Claude Code `--permission-prompt-tool` 等 MCP/CLI 工具回调有数分钟级超时，不可能挂起等待人类离线 12 小时。如果不设计「短窗口热审批 + 超窗自动挂起回合 + 人类归来批准后 `--resume` 续跑」两段式机制，`gated` 模式在离线场景下必然批量超时失败。
4. **状态机遗漏关闭/恢复关键出边（U-05）**：`DaemonConnection` 在 `dialing/handshaking/syncing` 收到 `SIGTERM` 关机时缺少 `→ disconnected` 出边会直接报 `TransitionError`；`Session` 缺 `stopping` 失联对账与 `observed` 会话直接归档出边；`Command` 持久化到 `inbox.json` 但尚未 `accepted` 就崩溃时的启动重放及节点侧 `deadline` 校验均未定义。

### 观点二：跨平台（尤其 macOS & Windows）与 CLI 实操存在 4 处硬坑
1. **Prompt 走命令行参数（U-06）**：`adapters/claude/claude.go` 使用 `claude -p <spec.Prompt>`，在 Windows 撞 32,767 字符上限，全平台在 `ps` 中明文泄露提示词；且中断回合只杀父进程会遗留 `go test`/`npm`/`pytest` 孤儿进程树。
2. **控制通道路径矛盾与 104 字节上限（U-07）**：`architecture.md §5.2` 与 `daemon/paths.go` 路径定义矛盾；macOS 放在 `~/Library/Application Support/agent-fleet/state/s/*.sock` 在较长用户名下极易超过 104 字节硬限制；Windows 缺少同机多用户 ACL 隔离（Named Pipe + SDDL 更安全）。
3. **后台自启动服务拿不到用户 Shell `PATH`（U-13）**：`LaunchAgents`、`systemd --user`、Windows Scheduled Task 默认只有极简 `PATH`，`exec.LookPath("claude")` 在绝大多数真实机器上会直接失败；同时 Claude `full_auto` 用 `acceptEdits` 并不自动放行 Bash，跑测试仍会卡住。
4. **Windows 进程脱离与文件原子写陷阱（U-14）**：`writeFileAtomic` 缺少 `fsync` 且 Windows 上 `os.Rename` 覆盖易失败；`CREATE_BREAKAWAY_FROM_JOB` 在受限 Job Object 下会报 `ERROR_ACCESS_DENIED`；仅靠 PID 无法防 PID 复用。

### 观点三：M0 内部已经出现工具链阻塞与 6 处文档↔代码漂移
- **工具链阻塞（U-01）**：`go.mod` 写了 `go 1.27.0`，在本机 `go 1.26.2`（`GOTOOLCHAIN=local`）下直接无法跑 `go test ./...`。
- **6 处文档↔代码不一致（U-08）**：
  1. `protocol.md §4.3` 漏写 `session.start.turn_id`，且 `ProjectRef` 缺 worktree 基准分支 `default_branch`/`base_ref`；
  2. `data-model.md` 声称 `GoalGroup` 有默认指令模板，但 `proto/model.go` 与 `schema.sql` 均未定义；
  3. `approval.decide` 的 `note` 在 `runner.ControlRequest`、`adapters.Control`、`approvals` 表中全部被静默丢弃；
  4. `sessions` 表缺少 `git_summary` 和 `plan` 持久列，GUI `Snapshot` 无法展示；
  5. `protocol.md §5.1` 与 `hub/server.go` 路由表多处缺失，且 RPC 代理用了 `GET` 而非 `POST`；
  6. `protocol.md §3` 与 `proto/node.go:29` 对 `last_cseq` 是“已持久化接收”还是“已应用”表述矛盾。

### 观点四：百台规模运维、SQLite 性能与“离屏归来”体验需前置补齐
- **防写爆 SQLite（U-09 / U-11）**：300 台节点每 20s 心跳/资源指标如果写入 `changes` 表会迅速撑爆同步流；同时 `OpenSQLite` 单连接 `MaxOpenConns(1)` 会导致读写互阻塞，应分离读写连接池并维护 `sync_meta.min_retained_seq`。
- **百台批量防误操作（U-12 / U-15）**：向几十上百台机器派发前必须有 `dispatches/preview` 干跑预览；派错指令必须能 `dispatches/{id}/stop` 一键急停；节点超出 `MaxConcurrent` 不应粗暴 `rejected` 变 `failed`，而应走槽位调度/有界排队。
- **离屏归来心智体验（U-20）**：针对“关机离开→重新打开”的核心场景，GUI 亟需独立的规格文档与 **「离屏期间摘要（Catch-up Digest）」** 视图。

---

## 4. 20 项问题完整索引（U-01 ~ U-20）

| 编号 | 级别 | 涉及模块 | 一句话问题摘要 |
|---|---|---|---|
| **U-01** | P0 | `go.mod`、`README.md` | `go 1.27.0` 阻塞稳定版工具链（如 `go 1.26.2`）直接编译测试 |
| **U-02** | P0 | `protocol.md`、`proto/node.go` | `outbox.dropped` 丢弃低优事件制造 `eseq` 空洞死锁 |
| **U-03** | P0 | `protocol.md`、`hub/server.go` | 浏览器 WS 无法发 `Authorization` Header，`/v1/api/stream` 无法建连 |
| **U-04** | P0 | `architecture.md`、`adapters.md`、`state-machines.md` | `gated` 审批遇离线 12 小时必然超时，缺两段式热审批+离线挂起续跑 |
| **U-05** | P0 | `proto/states.go`、`daemon/runner` | 状态机缺 shutdown 出边、stopping 对账、observed 退场、inbox 重放与 deadline 校验 |
| **U-06** | P0 | `adapters.md`、`adapters/claude` | Prompt 走 argv 有 32K 上限与 `ps` 泄露；缺进程组/Job Object 清理子进程树 |
| **U-07** | P0 | `architecture.md`、`adapters.md`、`daemon/paths.go` | `ctl.sock` 路径矛盾，macOS 易破 104 字节上限，Windows 缺 ACL 隔离 |
| **U-08** | P0 | 全仓文档与骨架 | M0 内部 6 处文档↔代码字段/路由/语义漂移 |
| **U-09** | P1 | `protocol.md`、`proto/api.go`、`schema.sql` | `Snapshot` 缺实体、高频心跳不得进 `changes`、缺 `min_retained_seq` 与墓碑规则 |
| **U-10** | P1 | `data-model.md`、`schema.sql`、`proto/model.go` | `sessions` 缺 `git_summary`/`plan` 列；`vcs_remote` 缺归一规则与 `NULL` 唯一索引 |
| **U-11** | P1 | `hub/store/store.go`、`architecture.md` | SQLite WAL 需读写连接池分离与表保留清理/热备份策略 |
| **U-12** | P1 | `protocol.md`、`daemon/config.go` | `Policy.MaxConcurrent` 溢出策略未定义；离线连发多条 `session.send` 缺串行互斥 |
| **U-13** | P1 | `adapters.md`、`daemon/config.go` | 后台自启动丢失用户 `PATH`；Claude `full_auto` 用 `acceptEdits` 不放行 Bash |
| **U-14** | P1 | `daemon/config.go`、`architecture.md` | 原子写缺 `fsync`/Windows 替换兼容；`CREATE_BREAKAWAY_FROM_JOB` 需降级；防 PID 复用 |
| **U-15** | P1 | `protocol.md`、`hub/server.go` | 缺百台刚需 API：派发 `preview`、整批 `stop`、批量审批与批量已读 |
| **U-16** | P1 | `protocol.md`、`proto/node.go`、`adapters.md` | `session.resume` / `session.adopt` 载荷过简；`adopt` 缺防双写冲突规则 |
| **U-17** | P2 | `protocol.md`、`proto/node.go` | `term.*` 终端接管缺少载荷结构、GUI WS 端点、并发控制与审计规范 |
| **U-18** | P2 | `architecture.md`、`protocol.md` | 安全加固：`env_allow` 封顶、单条消息截断脱敏、纳管限流、指纹去重、密钥轮换、`init-token` |
| **U-19** | P2 | `adapters.md` | 补齐 Codex/Zcode/DeepSeek/PTY 细节及 Worktree 防丢代码清理策略 |
| **U-20** | P2 | 新增 `gui.md` | 缺少 GUI 控制塔详细交互规格（离屏摘要 Catch-up Digest、五层树聚合、IndexedDB 重建） |
