# M0 架构评审、核心观点与全量更新方案（M0.5 修订清单）

> **评审基线**：`origin/main` @ `193f250`（`M0: establish architecture, protocol and state machine standards`）  
> **覆盖范围**：`docs/{architecture,data-model,protocol,state-machines,adapters}.md`、`proto/*`、`hub/*`、`daemon/*`、`adapters/*`、`gui/README.md`、`deploy/README.md`、`go.mod`  
> **文档用途**：汇总当前逻辑架构分析、工程评审观点，以及**所有建议更新、修补与补充的完整落地内容**，作为进入 M1 编码前的 **M0.5 标准修订依据**（不直接覆盖原标准文档，便于逐项审阅合入）。

---

## 1. 现有 M0 逻辑架构总览与总体评价

### 1.1 现有逻辑架构的四平面拆解

当前 M0 仓库已建立起非常清晰的“**代码即真相 + 三段四层解耦**”架构：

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
    RN["独立脱离 runner (AF_UNIX ctl.sock + events.jsonl)"]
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

### 1.2 M0 已经做对的核心亮点（强烈建议保留）

1. **技术栈与部署模型精准命中目标**：纯 Go（`CGO_ENABLED=0`）单二进制 + 纯 Go SQLite（WAL）+ React/TS（`tygo` 生成类型，后期 Tauri 套壳）+ 公网 VPS + 纯出站 WSS，完美契合“Linux / macOS / Windows 三端全覆盖 + 50～100+ 台低运维成本”的场景。
2. **`proto/` 单一真相 + `cmd/fsmdoc` 防漂移**：7 个核心状态机以声明式表写在 `proto/states.go`，文档中的 Mermaid 图和转换表自动生成并由 CI 校验一致性，这是极佳的工程纪律。
3. **清晰的权威边界与纵深安全（ADR D7 / D8 / D9）**：Hub 管意图与配置，Node 管执行事实（单调 `state_version`）；节点本地 `policy.json` 强封顶限制 Hub 爆炸半径；自更新包由离线发布密钥签名。
4. **自研脱离式 `runner` 替代强绑 `tmux`（ADR D5）**：彻底解决 Windows 无 `tmux` 的难题，并保证 Daemon 重启/升级不杀运行中的 Agent 回合。
5. **零侵入项目目录**：工作树放外部 `<data>/worktrees`，配置放用户态目录，不碰 Agent 凭据。

### 1.3 核心评审结论（为什么要做一次 M0.5 修订）

M0 的顶层框架已经达到很高水准，但在把文档与代码骨架逐行交叉对照、并放到 **“百台异构机器 + Linux/macOS/Windows 三端 + 离线关机 12 小时后再回来”** 的真实运行环境中推演后，发现了 **4 类高风险隐患**：

1. **工具链与 M0 内部漂移**：`go.mod` 写了尚未普及的 `go 1.27.0` 导致本机 `go 1.26.2` 无法直接跑测试；且文档与 `proto/`、`hub/`、`daemon/` 之间已出现 6 处字段/路径/路由不一致。
2. **协议与状态机存在致命死锁/卡死点**：
   - 发件箱超限丢弃事件时直接删掉已分配 `eseq` 的事件会制造序号空洞，导致 **Node → Hub 事件流永久卡死**；
   - 浏览器原生 WebSocket 不支持自定义 `Authorization` Header，当前 `/v1/api/stream` 鉴权方式会让 **Web GUI 根本连不上实时推送**；
   - **`gated` 审批与“发完即走关机离开”存在根本矛盾**：Claude Code 等 CLI 的 MCP/工具审批回调不可能挂起等待 12 小时不超时，必须设计两段式“热审批 + 挂起续跑”机制；
   - `DaemonConnection`、`Session`、`Command` 状态机仍有 shutdown 报错、stopping 失联、`delivered` 未应用崩溃恢复等缺口。
3. **跨平台（尤其 Windows & macOS）与 Agent 实操陷阱**：
   - `claude -p <prompt>` 把指令放进 argv 会在 Windows 撞 32K 上限并在全平台暴露给 `ps`；
   - `LaunchAgents` / `systemd --user` / `Scheduled Task` 后台运行拿不到用户的 shell `PATH`，`exec.LookPath("claude")` 极易失败；
   - macOS 上 `~/Library/Application Support/agent-fleet/state/s/*.sock` 极易撞破 104 字节 AF_UNIX 路径硬上限；Windows 上 `CREATE_BREAKAWAY_FROM_JOB`、`os.Rename`、NTFS socket 权限与子进程树清理都有实坑。
4. **百台规模运维与 GUI 体验缺口**：缺派发前 `dry-run` 预览、整批派发一键中止、并发槽位超限处理、高频心跳剥离 `changes` 表（防写爆 SQLite）、终端接管完整协议定义，以及用户重新开机后的“离屏摘要（Catch-up Digest）”视图。

---

## 2. 全部待更新项总览表

| 编号 | 级别 | 目标文件 | 问题摘要 | 建议处理阶段 |
|---|---|---|---|---|
| **U-01** | **P0** | `go.mod`、`README.md` | `go 1.27.0` 阻塞 `go 1.26.2` 等稳定工具链直接编译测试 | M0.5 立即修 |
| **U-02** | **P0** | `docs/protocol.md`、`proto/node.go` | `outbox.dropped` 丢弃低优先级事件会造成 `eseq` 序号空洞死锁 | M0.5 立即修 |
| **U-03** | **P0** | `docs/protocol.md`、`hub/server.go` | 浏览器 WS 无法传 `Authorization` Header，`/v1/api/stream` 无法建连 | M0.5 立即修 |
| **U-04** | **P0** | `docs/architecture.md`、`docs/adapters.md`、`docs/state-machines.md` | `gated` 审批遇离线 12 小时必然触发 Agent CLI/MCP 超时，缺两段式挂起续跑机制 | M0.5 立即修 |
| **U-05** | **P0** | `proto/states.go`、`docs/state-machines.md`、`daemon/runner/runner.go` | 状态机缺口：`Conn` 缺 shutdown 出边、`Session` 缺 `stopping→stopped` 容错与 `observed` 退出边、`Command` 缺 `delivered` 崩溃重放与 `expired` 校验 | M0.5 立即修 |
| **U-06** | **P0** | `docs/adapters.md`、`adapters/claude/claude.go` | Prompt 走 argv 存在 Windows 32K 限制与 `ps` 泄露；缺进程组/Job Object 子进程树清理 | M0.5 立即修 |
| **U-07** | **P0** | `docs/architecture.md`、`docs/adapters.md`、`daemon/paths.go` | `ctl.sock` 路径在文档内矛盾，且 macOS 易破 104 字节上限、Windows 缺 ACL 隔离 | M0.5 立即修 |
| **U-08** | **P0** | `docs/*`、`proto/*`、`hub/*`、`daemon/*` | M0 内部 6 处文档↔代码漂移（`turn_id`、`note`、`GoalGroup` 模板、`base_ref`、`last_cseq` 语义、路由表） | M0.5 立即修 |
| **U-09** | **P1** | `docs/protocol.md`、`proto/api.go`、`hub/store/schema.sql` | `Snapshot` 缺实体、高频心跳/metrics 不能进 `changes` 表、缺 `min_retained_seq` 与墓碑保留规范 | M1 前定稿 |
| **U-10** | **P1** | `docs/data-model.md`、`hub/store/schema.sql`、`proto/model.go` | `sessions` 表缺 `git_summary`/`plan` 持久列；`projects.vcs_remote` 缺 URL 归一规则与空值 `NULL` 约束 | M1 前定稿 |
| **U-11** | **P1** | `hub/store/store.go`、`docs/architecture.md` | SQLite WAL 单连接复用导致读写互阻塞，需读写分离连接池 + 数据保留清理策略 | M1 |
| **U-12** | **P1** | `docs/protocol.md`、`proto/node.go`、`daemon/config.go` | `Policy.MaxConcurrent` 超限行为未定义；同一 Session 离线连发多条 `session.send` 缺串行规则 | M1 |
| **U-13** | **P1** | `docs/adapters.md`、`daemon/config.go` | 用户态后台服务丢失 shell `PATH`，需 Login Shell 探测 + `policy.extra_paths`；修正 Claude `full_auto` 权限参数 | M1 |
| **U-14** | **P1** | `daemon/config.go`、`docs/architecture.md` | `writeFileAtomic` 缺 `fsync` 且 Windows 覆盖不安全；Windows `CREATE_BREAKAWAY_FROM_JOB` 需降级；防 PID 复用 | M1 |
| **U-15** | **P1** | `docs/protocol.md`、`hub/server.go`、`proto/api.go` | 百台规模刚需接口：派发前 `preview`（dry-run）、整批 `dispatches/{id}/stop`、批量审批/已读 | M1/M2 |
| **U-16** | **P1** | `docs/protocol.md`、`proto/node.go`、`docs/adapters.md` | 补全 `session.resume` / `session.adopt` 载荷及 `observed → managed` 防双写锁规则 | M2 |
| **U-17** | **P2** | `docs/protocol.md`、`proto/node.go` | 补全终端接管（`term.*`）完整信封载荷、GUI WS 端点、并发控制与审计规则 | M2/M3 |
| **U-18** | **P2** | `docs/architecture.md`、`docs/protocol.md` | 安全加固：`env_allow` 由节点 policy 封顶、单条消息截断与脱敏、`/v1/enroll` 限流、重复纳管指纹、密钥轮换、`init-token` 引导 | M1/M2 |
| **U-19** | **P2** | `docs/adapters.md` | 补齐 Codex / Zcode / DeepSeek Harness / PTY 兜底适配矩阵与 Worktree 回收防丢代码策略 | M2/M3 |
| **U-20** | **P2** | 新增 `docs/gui.md` | 补充 GUI 控制塔详细规格：离屏摘要（Catch-up Digest）、五层树聚合、IndexedDB 重建、高密度交互与快捷键 | M1 |

---

## 3. 详细更新内容（按目标文件给出可直接合入的规范与代码修订）

### 3.1 `go.mod` 与 `README.md` 更新（对应 U-01）

#### 问题
当前 `go.mod` 声明 `go 1.27.0`，在本机 `go 1.26.2`（`GOTOOLCHAIN=local`）下执行 `go test ./...` 直接失败：
```text
go: go.mod requires go >= 1.27.0 (running go 1.26.2; GOTOOLCHAIN=local)
```

#### 更新内容
- 将 `go.mod` 调整为当前稳定基线版本（如 `go 1.26` 或团队统一安装的最低稳定版，不锁死超前次版本）；仅保留代码实际用到的特性。
- `README.md` 第 36 行同步改为对应稳定版本，并在 `CLAUDE.md` 中注明 CI 与本地保持同一最小 Go 版本。

---

### 3.2 `docs/architecture.md` 更新内容（对应 U-04、U-07、U-11、U-14、U-18）

#### 1) 修正 §5.2「Daemon 重启 / 升级不杀任务」与 §8「节点本地文件布局」

将原 §5.2 替换为以下精确规范（解决文档矛盾、macOS 104 字节上限、Windows 脱离与 PID 复用）：

```markdown
### 5.2 Daemon 重启 / 升级不杀任务（跨平台精确规范）

1. **进程脱离启动**：
   - Unix（Linux / macOS）：使用 `SysProcAttr{Setsid: true}` 创建新会话与进程组。
   - Windows：优先尝试 `DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP | CREATE_BREAKAWAY_FROM_JOB`；若当前宿主 Job Object 未授予 breakaway 权限导致 `ERROR_ACCESS_DENIED`，自动降级为 `DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP` 并记录告警（同时在安装 Scheduled Task 时显式配置独立非约束任务）。
2. **会话状态目录与控制通道路径**：
   - 持久化状态目录：`<state>/sessions/<session_id>/{meta.json, events.jsonl}`（统一取消在 `sessions/<id>/` 下直接放 `ctl.sock` 的写法）。
   - 控制通道（解决 macOS AF_UNIX 104 字节路径硬上限与 Windows 权限隔离）：
     - Linux：优先 `$XDG_RUNTIME_DIR/agent-fleet/<short>.sock`，回退 `/tmp/agent-fleet-<uid>/<short>.sock`（目录权限 `0700`）。
     - macOS：`/tmp/agent-fleet-<uid>/<short>.sock`（目录权限 `0700`，路径恒定 < 50 字节；禁止放在 `~/Library/Application Support/...` 下）。
     - Windows：优先使用本地命名管道 `\\.\pipe\agent-fleet-<user_sid>-<short>`（通过安全描述符 SDDL 限制仅当前用户 SID 可读写）；若使用 AF_UNIX，必须显式设置文件 DACL 仅允许当前用户访问并在 bind 前校验清理陈旧 socket 文件。
3. **启动对账与防 PID 复用**：
   - Daemon 启动扫描 `<state>/sessions/*`：不仅检查 PID，**必须**通过控制通道发送 `op: "status"` 校验返回的 `{session_id, started_at}` 与 `meta.json` 一致，方可判定 `alive = true` 并重新接管。
   - 若 `!alive`：
     - 原状态为 `stopping` → 直接上报 `session.state = stopped`（runner 已退出）。
     - 原状态为 `starting` / `running` / `awaiting_approval` / `awaiting_input` 且回合未结束 → 上报 `session.state = lost`，并取消关联未决审批。
     - 原状态为 `idle` / `failed` / `stopped` → 保持原状态（无常驻进程正常）。
4. **安全原子写规范**：
   - 所有状态文件（`node.key`、`daemon.json`、`inbox.json`、`meta.json`、`upgrade.json`）必须执行 `CreateTemp(同目录) → Write → File.Sync() → Close → 跨平台原子替换（Unix rename + 父目录 fsync；Windows MoveFileExW(MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH)）`。
```

#### 2) 升级 §5.3「审批（gated 档位）」为两段式“热审批 + 离线挂起续跑”

在 §5.3 补充以下核心设计，彻底打通“**`gated` 审批**”与“**发完即走关机 12 小时**”之间的矛盾：

```markdown
### 5.3 审批（gated 档位：在线热审批 + 离线异步续跑）

Agent CLI 的交互式权限回调（如 Claude Code `--permission-prompt-tool` MCP 调用）受底层进程与上游 API 超时限制，无法挂起等待用户离线 12 小时。因此 `gated` 审批采用**两段式机制**：

1. **阶段 A：在线热等待窗口（默认 `hot_wait_sec = 300`，可配置）**
   - Agent 请求权限 → Adapter 发出 `approval.requested` → Session 进入 `awaiting_approval`，Hub 落 `Approval(pending)` 并推送至 GUI `Waiting` 收件箱。
   - 若用户在热窗口内做出决定（`approve` / `deny` + 可选 `note`），runner 直接向挂起中的 Agent 回调返回结果，回合零中断继续执行（`awaiting_approval → running`）。
2. **阶段 B：超窗自动离线挂起（Suspended Approval）**
   - 若超过 `hot_wait_sec` 用户仍未响应（例如控制端已关机）：
     - runner **不**将 Approval 标为过期，而是向当前 Agent 进程返回一个受控暂停拒绝（终止本轮 CLI 进程并安全保存 `native_session_id` 与待批操作上下文），**保持 `Session` 状态为 `awaiting_approval`、`Approval` 状态为 `pending`**，并记录 `approval.suspended = true`。
     - 待用户数小时或数日后重新打开 GUI 点击批准/拒绝时：
       - `approve`：Hub 下发 `approval.decide`，节点检测到 runner 当前处于离线挂起态，自动通过 `--resume <native_session_id>` 拉起新回合（携带“用户已批准 `<tool>/<summary>`（备注：`<note>`），请继续原任务”系统续跑提示，并在本回合为该工具放行）。
       - `deny`：可通过 `--resume` 告知 Agent 拒绝原因及用户 `note`，让其换方案或直接进入 `idle`。
   - 仅当超过全局**审批硬 TTL**（默认 7 天，或用户主动 `stop` / `interrupt`）时，Approval 才进入 `expired` / `canceled`。
3. **无原生 Resume 能力的 Agent（如 PTY 兜底）**：
   - 不支持离线挂起续跑，超过 `hot_wait_sec` 后按配置进入 `expired` 或保持 PTY 挂起等待人工终端接管（由 Adapter `Capabilities` 明确告知 GUI）。
```

#### 3) 补充 §9「安全模型」加固条目

在 §9 增补 5 条硬性安全规范：
- **环境变量最小权限**：`SessionStartBody.EnvAllow` 不得超越节点本地 `policy.json` 中定义的 `env_allow_cap`；同时节点内置默认黑名单 `env_deny`（屏蔽 `AWS_SECRET_*`、`GITHUB_TOKEN` 等非 Agent 必需高危变量，除非本机 `policy.json` 显式放行）。Agent 自身已登录态通过继承其原生配置目录维持，不经由 Hub 传递任何凭据。
- **纳管与握手防暴力破解**：`POST /v1/enroll` 与 `GET /v1/node/connect` 实施按 IP 与 `node_id` 的令牌桶限流；连续验签失败触发指数退避锁定并写入 `audit_log`。
- **节点密钥轮换与防重复纳管**：支持 `node.rotate_key` 指令（双公钥过渡窗口，签发新钥后原子切换）；纳管请求可选携带 `machine_fingerprint`（仅哈希后的本机稳定标识），同一物理机重装重新纳管时 GUI 可提示“替换原离线节点”或“新建节点”，避免百台机群堆积僵尸节点。
- **操作员引导与最小权限**：提供 `fleet-hub init-token --name admin --scopes admin` 一次性引导命令；`api_tokens` 预留 `scopes`（`admin` / `operator` / `viewer`）字段，支持创建只读大屏 Token。
- **单条消息截断与敏感脱敏**：runner 在写入 `events.jsonl` 前强制单条 `session.message.text` 上限（默认 `64 KiB`，超长标 `truncated: true` 并将完整日志保留在本地供 `rpc: session.transcript` 按需拉取）；提供可选正则脱敏过滤器（屏蔽常见私钥/Bearer Token 形态误打印）。

#### 4) 补充 §10「规模、存储性能与数据保留策略」

- **SQLite WAL 读写分离**：`OpenSQLite` 打开两个独立 `*sql.DB`：写池 `MaxOpenConns(1)` + 读池 `mode=ro&MaxOpenConns(8)`，统一配置 `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000; PRAGMA temp_store=MEMORY;`。
- **高频指标不落 `changes` 表**：节点 `resources`（CPU/内存/磁盘）与 `last_seen_at` 心跳走独立内存态 + `metrics` 实时推送，**绝不写入 `changes` 表**；仅当 `presence`（online/offline）、`admin_state`、`agents`/`projects` 清单发生实质变化时才写 `changes`，防止 300 节点每 20s 心跳写爆 SQLite 与同步流。
- **数据保留与在线备份**：
  - `changes`：保留 30 天，按 `(entity, entity_id)` 压缩历史 `upsert`，`delete` 墓碑保留满 30 天，维护 `sync_meta.min_retained_seq`。
  - `events`：保留 90 天（或单节点上限配额），超期归档/裁剪。
  - `idempotency_keys`：保留 24 小时后定期清理。
  - `audit_log`：追加只读，提供按月导出归档机制。
  - 备份：提供 `fleet-hub backup --out <path>`（基于 SQLite `VACUUM INTO` 热备份，不阻塞在线写入）。

---

### 3.3 `docs/data-model.md`、`proto/model.go` 与 `hub/store/schema.sql` 更新内容（对应 U-08、U-09、U-10）

#### 1) 实体与表结构补齐清单

| 实体 / 表 | 缺失项 | 建议新增字段 / 索引 |
|---|---|---|
| `GoalGroup` / `goal_groups` | 文档写了“默认指令模板”，代码与表漏掉 | 新增 `default_instruction_template TEXT NOT NULL DEFAULT ''` |
| `Session` / `sessions` | `git.summary` 与 `plan.update` 仅在事件流中，无持久化快照列，GUI 冷启动/Snapshot 拿不到 | 新增 `git_summary TEXT`（`GitSummaryBody` JSON）、`plan TEXT`（`[]PlanItem` JSON） |
| `Approval` / `approvals` | 丢弃用户审批备注；不支持离线挂起标记 | 新增 `note TEXT NOT NULL DEFAULT ''`、`suspended INTEGER NOT NULL DEFAULT 0`、`expires_at TEXT` |
| `Project` / `projects` | 无 remote 项目若存 `""` 会触发 `UNIQUE` 冲突；未定义 URL 归一规则 | 将 `vcs_remote TEXT UNIQUE` 改为可 `NULL` + 部分唯一索引：`CREATE UNIQUE INDEX projects_vcs_remote_uniq ON projects(vcs_remote) WHERE vcs_remote IS NOT NULL AND vcs_remote != '';` |
| `Node` / `nodes` | `Policy.MaxConcurrent` 与 `MaxAutonomy` Hub 不可见，无法在派发预览与调度时感知节点上限 | 在 `InventoryBody` 与 `nodes` 中增加只读上报的 `policy_summary`（`max_autonomy`、`max_concurrent`、`allow_terminal`、`allowed_agents`） |
| `sync_meta`（新表） | `changes` 压缩/清理后无法可靠判断 `410 cursor_expired` | 新建单行元数据表 `sync_meta(id INTEGER PRIMARY KEY CHECK(id=1), min_retained_seq INTEGER NOT NULL DEFAULT 0)` |
| `api_tokens` | 缺少权限域与 WS 一次性票据支持 | `api_tokens` 新增 `scopes TEXT NOT NULL DEFAULT '["operator"]'` |

#### 2) 补充 `Project.vcs_remote` 规范化规则（写入 `docs/data-model.md §3`）

```markdown
### Git Remote 规范化规则
为避免同一仓库在不同机器上因 SSH / HTTPS 协议不同被识别为两个项目，Node 探测与 Hub 入库时必须按以下规则规范化 `vcs_remote`：
1. 去除首尾空白、去除协议头（`https://`、`http://`、`ssh://`、`git://`）、去除用户信息（`git@`、`user@`）。
2. 将 SCP 风格的 `host:org/repo` 转为 `host/org/repo`。
3. 主机名转为小写；去除末尾 `.git` 与多余 `/`；保留路径大小写（区分大小写的 Git 托管平台）。
4. 示例：`git@GitHub.com:Org/Repo.git`、`https://github.com/Org/Repo.git`、`ssh://git@github.com:22/Org/Repo` → 统一归一为 `github.com/Org/Repo`。
5. 无 Git 远端的本地目录：`vcs_remote` 置为 `NULL`（不可存空字符串），由 `(node_id, path)` 或用户手动命名关联项目。
```

#### 3) 补全 `proto.Snapshot`（写入 `proto/api.go` 与 `docs/protocol.md §5.1`）

```go
type Snapshot struct {
	HubSeq           uint64            `json:"hub_seq"`
	MinRetainedSeq   uint64            `json:"min_retained_seq"`
	Nodes            []Node            `json:"nodes"`
	MachineGroups    []MachineGroup    `json:"machine_groups"`
	GoalGroups       []GoalGroup       `json:"goal_groups"`
	Projects         []Project         `json:"projects"`
	ProjectLocations []ProjectLocation `json:"project_locations"`
	Dispatches       []Dispatch        `json:"dispatches"` // 最近 N 天或含活跃会话的派发
	Sessions         []Session         `json:"sessions"`
	Approvals        []Approval        `json:"approvals"`  // pending only
}
```
> 同步补充 `EntityProjectLocation EntityType = "project_location"` 到 `proto/api.go`，避免节点新发现项目路径后 GUI 无法增量感知。

---

### 3.4 `docs/protocol.md` 与 `proto/node.go` 更新内容（对应 U-02、U-03、U-08、U-12、U-15、U-16、U-17）

#### 1) 修复 `outbox.dropped` 导致 `eseq` 空洞死锁（P0，替换 §4.2 相关条目）

```markdown
**发件箱淘汰与 `eseq` 连续性规则（防空洞死锁）**：
- 发件箱超限（默认 512 MiB）需要淘汰最旧的低优先级事件（如 `session.message`）时，**禁止直接物理删除导致 `eseq` 出现缺口**。
- 采用**“区间合并事件（Range-Advance）”规则**：
  1. Daemon 将连续一段可淘汰的旧事件 `[from_seq, to_seq]` 替换为**单条** `evt(seq = to_seq, kind = outbox.dropped, body = {from_seq, to_seq, count})`（若区间内混有状态类高优事件，先保留状态事件，仅对连续的低优子区间做折叠）。
  2. Hub 在接收 `evt` 时：正常期望 `seq == last_eseq + 1`；**唯一合法的跳号例外**是当 `kind == outbox.dropped` 且 `body.from_seq == last_eseq + 1` 且 `envelope.seq == body.to_seq`（且 `to_seq >= from_seq`）时，Hub 接受该事件并在同一事务中将 `nodes.last_eseq` 原子推进至 `to_seq`，然后回 `ack = to_seq`。
  3. 其余任何 `seq > last_eseq + 1` 一律视为真缺口，丢弃并回复当前 `ack = last_eseq`。
```

#### 2) 澄清 `last_cseq` 语义与 `inbox.json` 崩溃重放（P0，更新 §3 与 §4.2）

- 统一 `docs/protocol.md §3`、`§4.2` 与 `proto/node.go:29` 注释：`last_cseq` 定义为 **“节点已持久化到 `inbox.json` 的最高连续 `cseq`（即传输层已确认，不一定已应用完成）”**。
- `inbox.json` 必须持久化 `{last_cseq, pending: [{seq, payload, applied}]}`。
- Daemon 启动（或重启恢复）时，**先于读取新 WS 指令之前**，按 `seq` 升序扫描 `inbox.json` 中 `applied == false` 的指令：
  - 若指令已过 `deadline` → 写 `command.rejected{code: expired}` 到 outbox 并标记 `applied = true`；
  - 否则继续应用（幂等校验 `command_id` / `session_id`）并标记 `applied = true`；
  - `applied = true` 的历史条目可截断清理，仅保留 `last_cseq` 与最近窗口的 `command_id` 去重集。

#### 3) 修复浏览器 WebSocket 鉴权（P0，更新 §5）

```markdown
### 5.0 GUI 认证与 WebSocket 鉴权
浏览器原生 `WebSocket` API 不支持设置自定义 `Authorization` Header，且严禁将长期 Bearer Token 拼入 URL Query（会泄露至反向代理日志与浏览器历史）。因此 GUI ↔ Hub 采用以下标准机制：
- **REST API**：
  - 支持 `Authorization: Bearer <operator_token>`（供 CLI / 脚本 / Tauri 原生客户端使用）；
  - 同时支持 Web 登录态：`POST /v1/api/auth/session`（提交 operator token 换取 `HttpOnly; Secure; SameSite=Strict` 会话 Cookie），并配套 `POST /v1/api/auth/logout`。
- **WebSocket 端点（`/v1/api/stream`、`/v1/api/sessions/{id}/terminal`）**：
  - 优先校验 `HttpOnly` 会话 Cookie + 强制 `Origin` 白名单校验（防 CSWSH 跨站 WebSocket 劫持）；
  - 或先通过已认证的 `POST /v1/api/ws-ticket` 获取 **30 秒有效、单次使用、绑定端点** 的短时票据，再连接 `WSS /v1/api/stream?ticket=<one_time_ticket>&after=<hub_seq>`。
```

#### 4) 补齐指令载荷字段（`docs/protocol.md §4.3` & `proto/node.go`）

1. **`session.start`**（补齐文档漏写的 `turn_id` 及 worktree 必需的 `base_ref`）：
   ```go
   type ProjectRef struct {
       ID            string `json:"id"`
       VCSRemote     string `json:"vcs_remote,omitempty"`
       Path          string `json:"path,omitempty"`
       DefaultBranch string `json:"default_branch,omitempty"` // worktree 基准分支
       BaseRef       string `json:"base_ref,omitempty"`       // 可选显式 commit/tag/branch
   }
   ```
   并在 `docs/protocol.md §4.3` 的 `session.start` 表格中补出 `turn_id`。
2. **`session.resume`**（由 `EmptyBody` 升级为结构化载荷）：
   ```go
   type SessionResumeBody struct {
       TurnID          string `json:"turn_id"`                     // 恢复回合 ID
       Prompt          string `json:"prompt,omitempty"`            // 可选恢复提示词（为空则由适配器使用默认继续提示）
       NativeSessionID string `json:"native_session_id,omitempty"` // 节点本地 meta 缺失时由 Hub 兜底提供
       Workdir         string `json:"workdir,omitempty"`
   }
   ```
3. **`session.adopt`**（支持采纳时指定自治档位与可选首条托管指令）：
   ```go
   type SessionAdoptBody struct {
       NativeSessionID string    `json:"native_session_id"`
       AgentKind       AgentKind `json:"agent_kind"`
       Workdir         string    `json:"workdir"`
       Autonomy        Autonomy  `json:"autonomy"`
       TurnID          string    `json:"turn_id,omitempty"`      // 可选：采纳后立即追加的首条指令
       Instruction     string    `json:"instruction,omitempty"`
   }
   ```
4. **新增 `proto.ErrorCode`**：增加 `ErrExpired ErrorCode = "expired"`（HTTP `410` 或 `409`，用于节点侧校验指令 `deadline` 超时拒收）与 `ErrCapacityExceeded ErrorCode = "capacity_exceeded"`（HTTP `429` / `503`）。

#### 5) 补全终端接管（`term.*`）完整协议（新增至 §4.6 与 `proto/node.go`）

当前 `proto/envelope.go` 仅声明了 `MsgTermOpen/Data/Input/Resize/Close` 常量，缺少载荷与 GUI 侧定义。建议补全：

```go
type TermOpenBody struct {
    TermID    string `json:"term_id"`    // 每次终端附加会话唯一 ID
    SessionID string `json:"session_id"`
    Cols      int    `json:"cols"`
    Rows      int    `json:"rows"`
    ReadOnly  bool   `json:"read_only,omitempty"` // 支持只读围观，避免多人同时敲键盘
}
type TermDataBody struct {
    TermID string `json:"term_id"`
    Data   string `json:"data"` // base64 编码原始字节流（避免非法 UTF-8 破坏 JSON 帧）
}
type TermInputBody struct {
    TermID string `json:"term_id"`
    Data   string `json:"data"` // base64
}
type TermResizeBody struct {
    TermID string `json:"term_id"`
    Cols   int    `json:"cols"`
    Rows   int    `json:"rows"`
}
type TermCloseBody struct {
    TermID string `json:"term_id"`
    Reason string `json:"reason,omitempty"` // client_closed | session_ended | policy_denied | timeout
}
```
- **GUI 侧端点**：`GET(WS) /v1/api/sessions/{id}/terminal?read_only=false`（须通过 WS 鉴权）。
- **规则**：
  - 节点收到 `term.open` 必须校验本地 `policy.allow_terminal == true`，否则直接回 `term.close{reason: "policy_denied"}`；
  - 同一 Session 同一时刻最多允许 **1 个可写终端** + 多个 `read_only` 观察者；
  - 每次 `term.open` 与 `term.close`（含操作员身份、时长）写入 Hub `audit_log`，但终端字节流本身不落库。

#### 6) 补全 GUI ↔ Hub REST API 路由表（同步更新 `docs/protocol.md §5.1` 与 `hub/server.go`）

| 变更 | 方法与路径 | 说明 |
|---|---|---|
| 修正 | `POST /v1/api/nodes/{id}/rpc/{method}` | 将原 `GET` 改为 `POST` 传 JSON `params`，避免路径字符与长参数编码问题 |
| 补全 | `POST /v1/api/auth/session`、`POST /v1/api/auth/logout`、`POST /v1/api/ws-ticket` | Web SPA 登录态与 WS 一次性票据 |
| 补全 | `GET /v1/api/dispatches`、`GET /v1/api/dispatches/{id}` | 派发历史与聚合成绩单 |
| **新增（百台刚需）** | `POST /v1/api/dispatches/preview` | 派发前干跑预览：返回命中节点（在线/离线）、跳过原因、每节点最终生效自治档位 |
| **新增（百台刚需）** | `POST /v1/api/dispatches/{id}/stop` | 一键中止该派发下所有未终态 Session（未送达直接 `noop` 取消，已运行下发 `session.stop`） |
| **新增（百台刚需）** | `POST /v1/api/approvals/batch-decision`、`POST /v1/api/sessions/batch-read` | 批量审批与批量标记已读 |
| 补全 | `GET /v1/api/approvals` | 按状态/目标组查询审批列表 |
| 补全 | `PATCH/DELETE /v1/api/machine-groups/{id}`、`goal-groups/{id}`、`projects/{id}` | 与 `protocol.md §5.1` 对齐 |
| 补全 | `GET /v1/api/enroll-tokens`、`DELETE /v1/api/enroll-tokens/{id}` | 查看与撤销未使用的纳管令牌 |
| 补全 | `POST /v1/api/nodes/{id}/upgrade`、`POST /v1/api/nodes/{id}/rotate-key` | 灰度自更新与密钥轮换触发入口 |
| 补全 | `GET(WS) /v1/api/sessions/{id}/terminal` | 实时终端接管通道 |

---

### 3.5 `docs/state-machines.md` 与 `proto/states.go` 更新内容（对应 U-05、U-12）

修改 `proto/states.go` 后必须执行 `go run ./cmd/fsmdoc` 自动刷新 `docs/state-machines.md`：

1. **`DaemonConnection` 补全关闭出边（修复优雅退出必报错的 Bug）**：
   ```go
   {ConnDialing, ConnDisconnected, "shutdown"},
   {ConnHandshaking, ConnDisconnected, "shutdown"},
   {ConnSyncing, ConnDisconnected, "shutdown"},
   ```
2. **`Session` 补全 3 条真实场景迁移**：
   - `{SessionStopping, SessionLost, "runner unresponsive / died before exit"}` 或在 `ReconcileOnDaemonStart` 明确：`m.State == SessionStopping && !alive` 直接上报 `SessionStopped`（同时允许 `stopping → stopped` 覆盖重启发现已退出场景）。
   - `{SessionIdle, SessionStopped, "observed session vanished / archived"}`（被动观测会话无 runner 进程，不需要经过 `stopping` 即可归档终结）。
   - `{SessionPending, SessionRunning, "fast-path start (optional)"}` 不建议跳步，保持 `pending → starting → running`；但建议明确 **节点接受 `session.start` 但超出 `Policy.MaxConcurrent` 时的策略**：
     - **推荐方案（最简且对百台最友好）**：**Hub 侧软流控 + 节点侧有界本地队列**。节点上报 `policy_summary.max_concurrent` 与活跃会话数；若仍并发到达超限，节点将其暂存在本地有界待启动队列（Session 保持 `starting`，原因 `queued_for_slot`）而非直接 `rejected` 变 `failed`，仅当超过 `deadline` 或本地队列满时才 `command.rejected{code: capacity_exceeded}`。
3. **同一 Session 离线/运行中追加指令的串行规则（写入 `docs/protocol.md §6` 与 `docs/state-machines.md §3`）**：
   - 当 Session 处于 `idle` / `awaiting_input` / `failed` 时，若 Hub 已为该 Session 创建了一条尚未终结的 `session.send` Command（`queued` / `delivered` / `accepted`），Hub **默认拒绝**第二条并发 `session.send` 返回 `409 conflict`（或显式提供 `queue_if_busy: true` 排队标记），防止离线期间重复点击“发送”导致同一会话乱序跑出两个冲突回合。
4. **`Command` 补充节点侧 `deadline` 校验**：
   - 节点在应用任何来自 `inbox.json` 或新送达的 Command 前检查 `deadline`；若已过期，回 `command.rejected{code: expired}`（`Command: delivered → rejected`），Hub 联动对应 `Session(pending) → failed`。
5. **`Approval` 联动补充**：
   - 当 `Approval` 进入离线挂起态时，状态仍为 `pending`（通过 `suspended: true` 标识，**不破坏现有状态机简洁性**），待用户决策后再经 `approval.decide` 走 `pending → approved / denied`。

---

### 3.6 `docs/adapters.md`、`daemon/` 与 `adapters/` 更新内容（对应 U-06、U-07、U-08、U-13、U-14、U-16、U-19）

#### 1) 补齐 `runner.ControlRequest` 与 `adapters.Control` 的 `Note` 字段

- `daemon/runner/runner.go` `ControlRequest` 新增 `Note string`（`json:"note,omitempty"`）。
- `adapters/adapter.go` `Control` 新增 `Note string`。
- `adapters/adapter.go` `TurnSpec` 建议新增 `PolicyCaps PolicyCaps`（把节点 `policy.json` 中允许的工具/命令边界传给 Adapter，而不是由 Adapter 硬编码猜权限）。

#### 2) Prompt 一律走 `stdin`，严禁走命令行参数（P0）

修正 `adapters/claude/claude.go:48-57` 与 `docs/adapters.md §4`：
- **反例（现状）**：`claude -p <spec.Prompt> ...` —— 在 Windows 超过 32,767 字符直接 `CreateProcess` 失败，且全平台通过 `ps` / 任务管理器明文泄露 Prompt 内容。
- **修正**：统一改为 `claude -p --output-format stream-json --verbose [--resume <id>]`，将 `spec.Prompt` 通过子进程 `stdin` 写入后关闭写端（或按 CLI 支持的 stream-json stdin 协议写入）。Codex (`codex exec --json -`) 同理走 `stdin`。

#### 3) 跨平台子进程树干净中断（防孤儿测试/构建进程）

在 `docs/adapters.md` 新增 §2.1「子进程树生命周期与中断规范」：
- **Unix（Linux / macOS）**：为每个回合启动的 Agent 子进程设置 `SysProcAttr{Setpgid: true}`；收到 `Control{Interrupt: true}` 时，向整个进程组 `-pgid` 发送 `SIGINT`，等待 5 秒未退出则发 `SIGTERM`，再等 3 秒未退出发 `SIGKILL`，彻底清理 Agent 拉起的 `npm` / `pytest` / `go test` / `cargo` 孤儿进程。
- **Windows**：为每个回合创建独立 Windows **Job Object**（配置 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`），将 Agent 子进程加入该 Job；中断时先尝试发送 `CTRL_BREAK_EVENT` / 优雅关闭，超时后关闭 Job Handle 一次性终止整个进程树。

#### 4) 后台自启动服务下的 `PATH` 探测修复（P1）

在 `docs/adapters.md §2` 与 `daemon/config.go` 增补：
- `LaunchAgents` / `systemd --user` / Windows Scheduled Task 往往只有极简默认 `PATH`（不含 `~/.local/bin`、`/opt/homebrew/bin`、`~/.nvm/...`、`~/.npm-global/bin`、`%APPDATA%\npm`）。
- Daemon 启动与 `doctor` / `node.probe` 时按以下顺序解析可执行路径：
  1. `policy.json` 显式配置的 `agent_paths`（如 `{"claude_code": "/opt/homebrew/bin/claude"}`）与 `extra_paths[]`；
  2. 一次受控超时（3s）的 Login Shell PATH 探测（Unix：`$SHELL -lc 'printf %s "$PATH"'`，仅采集 `PATH` 环境变量，不执行额外副作用）；
  3. 常见安装目录回退清单（`/opt/homebrew/bin`、`/usr/local/bin`、`~/.local/bin`、`~/.npm-global/bin`、`%APPDATA%\npm`、`%LOCALAPPDATA%\Programs`）。

#### 5) 修正 Claude Code 权限参数映射并细化异构适配器矩阵

- **Claude Code `full_auto` 修正**：`--permission-mode acceptEdits` 仅自动批准文件编辑，**不自动批准 Bash 命令**（跑 `go test`/`git` 仍会被拦）。建议：
  - `gated`：走 `--permission-prompt-tool` 本地 MCP 工具（支持热等待 + 超窗离线挂起续跑）；
  - `full_auto`：根据节点 `policy.json` 细粒度策略，映射为 `--permission-mode bypassPermissions`（当本机 `policy.allow_full_auto_shell == true` 时）或 `--permission-mode acceptEdits --allowedTools <policy 列表>`（默认保守），避免 `full_auto` 跑测试时意外卡死或过度放权。
- **被动观测与 `adopt` 防冲突规则**：
  - `Discover` 只读扫描原生目录（Claude：`~/.claude/projects/*/*.jsonl`；Codex：`~/.codex/sessions/...`），按文件 `mtime` 增量扫描（避免每次全量解析数百 MB JSONL）。
  - 只有判定为 `idle`（对应记录文件最近 N 秒无写入且未检测到活跃原生进程占用该会话）的 `observed` 会话才允许执行 `session.adopt`；若原生终端仍在运行，返回 `409 conflict ("native session is still active locally")`，防止双进程并发写坏原生 JSONL。
- **Worktree 生命周期与防丢代码规则**：
  - 派发指定 `workdir_mode = worktree` 时，runner 在 `<data>/worktrees/<project_id>/<session_id>` 基于 `base_ref`（默认 `default_branch` / `HEAD`）执行 `git worktree add -b fleet/<short_session_id> <path> <base_ref>`。
  - **绝不在 `session.stopped` 时自动删除含未提交改动或未推送 commit 的 worktree**；在 `Session` 详情展示 `worktree_dirty` 状态，提供显式 `worktree.prune` 清理动作（仅当目录干净或操作员显式确认 `force=true` 时才移除）。
  - 非 Git 目录请求 `workdir_mode = worktree` 时明确 `command.rejected{code: unsupported}`；`git.summary` 在非 Git 目录静默跳过而非报错。

---

### 3.7 建议新增文档：`docs/gui.md` 关键内容草案（对应 U-20）

当前 `gui/README.md` 仅 11 行，缺少面向百台规模与“关机离开→开机同步”核心体验的交互规范。建议新增 `docs/gui.md`，明确以下 5 个核心模块：

1. **离屏归来摘要（Catch-up Digest）**：
   - 当检测到本地 IndexedDB 游标落后超过阈值（如 > 5 分钟或变更 > 20 条）时，在注意力收件箱顶部弹出可折叠的 **「你离开期间的汇总」**：
     - 完成回合数（按目标组/项目聚合）
     - 待审批 / 待输入（直达 `Waiting` 队列，支持键盘 `a` 批准 / `d` 拒绝 / `j`/`k` 切换）
     - 异常与掉线会话（直达 `Error` 队列，提供一键重连/恢复）
     - 新增被动观测会话数
2. **左侧五层树与多维聚合**：
   - 支持切换主分组视图（按「目标组」/「机器组」/「项目」/「智能体类型」作为顶层树），每个节点显示 `Waiting(红/琥珀) / Error(红) / Running(蓝) / Unread(点)` 四色微标计数。
   - 支持把任意筛选条件组合保存为本地「视图预设」（Saved Filter）。
3. **批量派发器（Batch Dispatcher）**：
   - 选定五层目标 → **强制先调用 `POST /v1/api/dispatches/preview`** 展示命中机器清单（区分在线立即跑 / 离线排队等开机 / 因 cordon 或 policy 跳过）与每台机器最终生效的自治档位 → 二次确认后携带 `Idempotency-Key` 提交。
4. **IndexedDB 同步状态机**：
   - 冷启动：`读 IndexedDB 渲染首屏` → `GET /v1/api/sync?after=cursor`（循环拉取至 `has_more=false`）→ 若遇 `410 cursor_expired` 自动静默切换 `GET /v1/api/snapshot` 全量重建本地库 → 建连 `WSS /v1/api/stream?ticket=...&after=next` 并把实时 `Change` 合并进本地状态。
   - 断网/合盖恢复：监听 `online` / `visibilitychange` 事件，自动补拉 `sync` 再重连 `stream`。
5. **TS 类型自动化管线**：
   - 在仓库根目录提供 `Makefile` / `scripts/gen-proto-ts.sh`，固定 `tygo` 配置与输出目录 `gui/src/proto/`，并在 CI 中与 `cmd/fsmdoc` 一样做漂移检查。

---

## 4. 推荐落地顺序（M0.5 → M1 执行建议）

为避免在进入 M1 前陷入过度文档化，建议分两步合入本文档的更新：

### 第一步：M0.5 快速收口（建议半天内完成，全为 P0，直接阻塞 M1 正确性）
1. 调整 `go.mod` 与 `README.md` 的 Go 版本声明，确保本地 `go test ./...` 绿灯通过。
2. 修补 `docs/protocol.md` + `proto/node.go`：
   - 落定 `outbox.dropped` 区间推进规则（防 `eseq` 空洞死锁）；
   - 落定浏览器 WS 鉴权（Cookie + Origin / `ws-ticket`）；
   - 补齐 `session.start.turn_id`、`project.default_branch/base_ref`、`approval.note` 全链路、澄清 `last_cseq` 与 `inbox.json` 启动重放。
3. 修补 `proto/states.go` 并重跑 `go run ./cmd/fsmdoc`（补 `Conn` shutdown 出边、`Session` 容错/observed 退出边），写入两段式 `gated` 审批规范。
4. 修补 `daemon/paths.go`、`docs/architecture.md`、`docs/adapters.md`：统一控制通道路径（macOS 迁出 `Application Support` 防 104 字节溢出，Windows 规划 Named Pipe/ACL），明确 Prompt 走 `stdin` 与进程树中断规范。
5. 补齐 `hub/store/schema.sql` 与 `proto/model.go`（`GoalGroup.default_instruction_template`、`Session.git_summary/plan`、`Approval.note/suspended`、`projects.vcs_remote` 部分唯一索引、`sync_meta` 表）。

### 第二步：随 M1 / M2 / M3 迭代落地（P1 / P2）
- **M1（端到端闭环）**：SQLite 读写连接池分离、高频 `resources` 剥离 `changes` 表、Login Shell `PATH` 探测、`writeFileAtomic` 跨平台加固、派发 `preview` 与整批 `stop`、`docs/gui.md` 最小控制台（含 Catch-up Digest）。
- **M2（异构与审批）**：两段式离线异步审批完整实现、`session.resume`/`session.adopt` 增强与防双写校验、`Policy.MaxConcurrent` 本地/Hub 槽位调度、批量审批/已读、Codex/PTY 适配器。
- **M3（百台运维与终端）**：`term.*` 终端接管全链路、Worktree 防丢代码回收机制、灰度自更新与密钥轮换、Tauri v2 桌面端套壳。
