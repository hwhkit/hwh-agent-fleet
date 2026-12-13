---
title: M0.5 详细设计修订案（协议 / 状态机 / 数据模型 / 跨平台 / GUI 规格）
category: design
date: 2026-12-13
status: archived
milestone: M0.5
supersedes: ""
---

# M0.5 详细设计修订案（待合入基线规格）

> **定位**：本文档汇总针对 [`2026-12-13-m0-baseline-architecture`](../2026-12-13-m0-baseline-architecture/architecture.md) 五份设计文档与代码骨架的**全部具体设计修订内容**（对应评审项 `U-01` ~ `U-20`）。审阅确认后，可直接按章节合入正式设计文档与 `proto/`、`hub/`、`daemon/`、`adapters/` 代码。  
> **配套文档**：
> - 评审观点与问题背景：[`ideas/2026-12-13-m0-architecture-review/review.md`](../../ideas/2026-12-13-m0-architecture-review/review.md)
> - 落地排期与验收计划：[`plans/2026-12-13-m0.5-revision-and-roadmap/plan.md`](../../plans/2026-12-13-m0.5-revision-and-roadmap/plan.md)

---

## 1. 工具链基线修正（U-01）

- **`go.mod`**：将 `go 1.27.0` 调整为团队统一安装的稳定版本（如 `go 1.26`），确保 `GOTOOLCHAIN=local go test ./...` 在所有开发机与 CI 绿灯通过。
- **`README.md`**：同步更新 Go 最低版本要求说明。

---

## 2. 总体架构与安全设计更新（对应 `architecture.md`，U-04 / U-07 / U-11 / U-14 / U-18）

### 2.1 替换 §5.2：Daemon 重启 / 升级不杀任务（跨平台精确规范）

1. **进程脱离启动**：
   - **Unix（Linux / macOS）**：使用 `SysProcAttr{Setsid: true}` 脱离 daemon 进程组。
   - **Windows**：优先使用 `DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP | CREATE_BREAKAWAY_FROM_JOB`；若宿主 Job Object 未授予 breakaway 权限导致 `ERROR_ACCESS_DENIED`，自动降级为 `DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP` 并输出告警（同时在计划任务安装模板中显式声明独立非约束任务）。
2. **会话状态目录与控制通道路径统一**（消除原 `architecture.md §5.2` 与 `daemon/paths.go` 矛盾，根除 macOS 104 字节限制与 Windows 权限漏洞）：
   - 持久化状态目录：`<state>/sessions/<session_id>/{meta.json, events.jsonl}`（不再在 `sessions/<id>/` 下直接放 socket）。
   - 控制通道路径：
     - **Linux**：优先 `$XDG_RUNTIME_DIR/agent-fleet/<short>.sock`，回退 `/tmp/agent-fleet-<uid>/<short>.sock`（目录 `0700`）。
     - **macOS**：`/tmp/agent-fleet-<uid>/<short>.sock`（目录 `0700`，路径恒定 < 50 字节；禁止放在 `~/Library/Application Support/...`）。
     - **Windows**：优先使用本地命名管道 `\\.\pipe\agent-fleet-<user_sid>-<short>`（SDDL 限制仅当前用户 SID 可读写）；若采用 AF_UNIX，必须显式设置文件 DACL 仅当前用户可访问，并在 bind 前清理陈旧 socket 文件。
3. **启动对账与防 PID 复用**：
   - Daemon 启动扫描 `<state>/sessions/*` 时，不得仅凭 PID 存活判定 `alive`；**必须**连上控制通道调用 `op: "status"` 校验 `{session_id, started_at}` 与 `meta.json` 一致。
   - 当 `!alive` 时：
     - 原状态为 `stopping` → 直接上报 `session.state = stopped`；
     - 原状态为 `starting` / `running` / `awaiting_approval` / `awaiting_input` 且回合未结束 → 上报 `session.state = lost` 并取消未决审批；
     - 原状态为 `idle` / `failed` / `stopped` → 保持原状态。
4. **跨平台安全原子写规范**：
   - 凡写 `node.key`、`daemon.json`、`inbox.json`、`meta.json`、`upgrade.json`，一律执行：`CreateTemp(同目录) → Write → File.Sync() → Close → 原子替换`（Unix `rename` + 父目录 `fsync`；Windows `MoveFileExW(MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH)`）。

### 2.2 升级 §5.3：两段式 `gated` 审批（在线热审批 + 离线异步续跑）

解决 Agent CLI（如 Claude Code `--permission-prompt-tool` MCP）无法无限挂起等待用户离线 12 小时的根本矛盾：

1. **阶段 A：在线热等待窗口（默认 `hot_wait_sec = 300`，可配置）**
   - Agent 请求权限 → Adapter 产出 `approval.requested` → Session 进入 `awaiting_approval`，Hub 落 `Approval(pending)` 并推送至 GUI `Waiting`。
   - 热窗口内用户审批 → runner 直接把 `decision` 与 `note` 回传给挂起中的 Agent 回调，回合零中断回到 `running`。
2. **阶段 B：超窗自动离线挂起（Suspended Approval）**
   - 超过 `hot_wait_sec` 仍无响应（例如用户已关机）：
     - runner 向当前 CLI 返回受控暂停响应并优雅结束本轮 CLI 进程，安全持久化 `native_session_id` 与待批工具上下文；
     - **保持 `Session = awaiting_approval`、`Approval = pending`**，仅标记 `approval.suspended = true`（不标为 `expired`）。
   - 数小时或数日后用户重新打开 GUI 决策：
     - `approve`：节点收到 `approval.decide` 检测到处于离线挂起态，自动通过 `--resume <native_session_id>` 拉起续跑回合，注入系统续跑上下文（含已批准的工具/摘要及用户 `note`）并在本回合放行该工具。
     - `deny`：可通过 `--resume` 将拒绝理由及 `note` 告知 Agent 换方案，或结束回合回到 `idle`。
   - 仅当超过审批硬 TTL（默认 7 天）或用户 `stop` / `interrupt` 时，Approval 才转 `expired` / `canceled`。
3. **无 Resume 能力的 Agent（如 PTY 兜底）**：不启用离线挂起，超窗后按配置转 `expired` 或等待终端人工接管（通过 Adapter `Capabilities` 告知 GUI）。

### 2.3 增补 §9 安全模型与 §10 规模存储规范

- **环境变量边界**：`SessionStartBody.EnvAllow` 受节点 `policy.json` 的 `env_allow_cap` 封顶；内置默认 `env_deny` 黑名单屏蔽非必需敏感凭据变量。
- **单条消息截断与脱敏**：runner 强制单条 `session.message.text` ≤ `64 KiB`（超出标 `truncated: true`，完整内容留本地供 `rpc: session.transcript` 按需拉取），支持可选正则脱敏过滤器。
- **防爆破与密钥生命周期**：`POST /v1/enroll` 与 `GET /v1/node/connect` 令牌桶限流；支持 `node.rotate_key` 双公钥过渡轮换；纳管可选带哈希 `machine_fingerprint` 防止重装产生僵尸重复节点；提供 `fleet-hub init-token` 引导命令与 `api_tokens.scopes`。
- **SQLite WAL 读写分离与数据保留**：
  - `OpenSQLite` 拆分为写池 `MaxOpenConns(1)` + 读池 `mode=ro&MaxOpenConns(8)`，显式启用 `PRAGMA synchronous=NORMAL; PRAGMA temp_store=MEMORY; PRAGMA busy_timeout=5000;`。
  - **高频 `resources` 与 `last_seen_at` 心跳绝不写入 `changes` 表**，仅走内存态与在线实时 `metrics` 推送。
  - 保留策略：`changes` 保留 30 天（压缩旧 `upsert`，但 `delete` 墓碑保留满 30 天）；`events` 保留 90 天；`idempotency_keys` 保留 24 小时；提供 `fleet-hub backup`（`VACUUM INTO` 在线热备）。

---

## 3. 数据模型与 SQLite Schema 更新（对应 `data-model.md`、`proto/model.go`、`hub/store/schema.sql`，U-08 / U-09 / U-10）

### 3.1 实体与 DDL 增补清单

```sql
-- 1. goal_groups 补齐默认指令模板
ALTER TABLE goal_groups ADD COLUMN default_instruction_template TEXT NOT NULL DEFAULT '';

-- 2. sessions 补齐详情抽屉快照列（避免冷启动丢失 Git 摘要与结构化计划）
ALTER TABLE sessions ADD COLUMN git_summary TEXT;   -- GitSummaryBody JSON
ALTER TABLE sessions ADD COLUMN plan TEXT;          -- []PlanItem JSON

-- 3. approvals 补齐审批备注、离线挂起标记与硬过期时间
ALTER TABLE approvals ADD COLUMN note TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN suspended INTEGER NOT NULL DEFAULT 0;
ALTER TABLE approvals ADD COLUMN expires_at TEXT;

-- 4. projects.vcs_remote 改为可 NULL + 部分唯一索引（允许多个无远端的本地项目）
--    建表时移除 vcs_remote 列级 UNIQUE，改为：
CREATE UNIQUE INDEX IF NOT EXISTS projects_vcs_remote_uniq
  ON projects(vcs_remote) WHERE vcs_remote IS NOT NULL AND vcs_remote != '';

-- 5. api_tokens 补齐权限域
ALTER TABLE api_tokens ADD COLUMN scopes TEXT NOT NULL DEFAULT '["operator"]';

-- 6. sync_meta 水位表（支撑 410 cursor_expired 精确判断）
CREATE TABLE IF NOT EXISTS sync_meta (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  min_retained_seq INTEGER NOT NULL DEFAULT 0
);
INSERT OR IGNORE INTO sync_meta(id, min_retained_seq) VALUES (1, 0);
```

- **Node 只读策略摘要**：在 `InventoryBody` 与 `Node` 结构体中新增 `PolicySummary *PolicySummary`（含 `max_autonomy`、`max_concurrent`、`allow_terminal`、`allowed_agents`），供 Hub 派发预览与槽位调度参考（节点本地 `policy.json` 仍为最终裁决权威）。
- **`proto.Snapshot` 补全**：增加 `MinRetainedSeq uint64`、`ProjectLocations []ProjectLocation`、`Dispatches []Dispatch`；并在 `proto.EntityType` 中新增 `EntityProjectLocation = "project_location"`。

### 3.2 `Project.vcs_remote` 规范化规则

1. 去除首尾空白、协议头（`https://`、`http://`、`ssh://`、`git://`）与用户信息（`git@`、`user@`）。
2. 将 SCP 风格 `host:org/repo` 转为 `host/org/repo`，去除默认端口 `:22`。
3. 主机名转小写，去除末尾 `.git` 与多余 `/`，保留路径大小写。
4. 示例：`git@GitHub.com:Org/Repo.git`、`https://github.com/Org/Repo.git` → 统一归一为 `github.com/Org/Repo`。
5. 无 Git 远端目录：`vcs_remote` 存 `NULL`（不可存 `""`）。

---

## 4. 协议规范 v1 更新（对应 `protocol.md`、`proto/node.go`、`hub/server.go`，U-02 / U-03 / U-08 / U-12 / U-15 / U-16 / U-17）

### 4.1 发件箱淘汰与 `eseq` 区间推进规则（修复空洞死锁，替换 §4.2）

- 发件箱超限（默认 512 MiB）需淘汰低优先级事件（如 `session.message`）时，**禁止物理删除导致 `eseq` 空洞**。
- 采用**区间合并推进（Range-Advance）**：
  1. Daemon 将连续可淘汰区间 `[from_seq, to_seq]` 折叠为**单条** `evt(seq = to_seq, kind = outbox.dropped, body = {from_seq, to_seq, count})`（状态类高优事件永不折叠，若夹在中间则分拆前后子区间）。
  2. Hub 入库时：正常要求 `seq == last_eseq + 1`；**唯一合法跳号例外**为 `kind == outbox.dropped && body.from_seq == last_eseq + 1 && envelope.seq == body.to_seq && to_seq >= from_seq`，此时 Hub 同事务落库并将 `nodes.last_eseq` 原子推进至 `to_seq`，回 `ack = to_seq`。
  3. 其他任何 `seq > last_eseq + 1` 一律视为真缺口丢弃并回当前 `ack`。

### 4.2 澄清 `last_cseq` 与 `inbox.json` 崩溃重放（更新 §3 / §4.2）

- 统一 `last_cseq` 定义：**节点已持久化到 `inbox.json` 的最高连续 `cseq`（传输确认，不代表已应用完成）**。
- `inbox.json` 持久化 `{last_cseq, pending: [{seq, payload, applied}]}`。
- Daemon 启动时先按 `seq` 升序扫描 `applied == false` 条目：已过 `deadline` → 发 `command.rejected{code: expired}` 并置 `applied = true`；否则幂等应用后再接收新 WS 指令。

### 4.3 GUI 认证与 WebSocket 鉴权规范（新增 §5.0）

- **REST API**：同时支持 `Authorization: Bearer <token>`（CLI / Tauri）与 Web 登录态 `POST /v1/api/auth/session`（签发 `HttpOnly; Secure; SameSite=Strict` Cookie）+ `POST /v1/api/auth/logout`。
- **WebSocket（`/v1/api/stream`、`/v1/api/sessions/{id}/terminal`）**：
  - 支持 `HttpOnly` Cookie + 强制 `Origin` 白名单校验（防 CSWSH）；
  - 或先通过已认证的 `POST /v1/api/ws-ticket` 换取 **30 秒有效、单次消费、绑定端点** 的短时票据，再连 `WSS /v1/api/stream?ticket=<ticket>&after=<hub_seq>`。**严禁把长期 Bearer Token 写入 URL Query。**

### 4.4 指令载荷与错误码补齐（更新 §4.3 / §5.2）

```go
// ProjectRef 补齐 worktree 基准分支
type ProjectRef struct {
	ID            string `json:"id"`
	VCSRemote     string `json:"vcs_remote,omitempty"`
	Path          string `json:"path,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
	BaseRef       string `json:"base_ref,omitempty"`
}

// session.resume 升级为结构化载荷（原为 EmptyBody）
type SessionResumeBody struct {
	TurnID          string `json:"turn_id"`
	Prompt          string `json:"prompt,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	Workdir         string `json:"workdir,omitempty"`
}

// session.adopt 补齐自治档位与可选首条托管指令
type SessionAdoptBody struct {
	NativeSessionID string    `json:"native_session_id"`
	AgentKind       AgentKind `json:"agent_kind"`
	Workdir         string    `json:"workdir"`
	Autonomy        Autonomy  `json:"autonomy"`
	TurnID          string    `json:"turn_id,omitempty"`
	Instruction     string    `json:"instruction,omitempty"`
}
```
- `docs/protocol.md §4.3` 的 `session.start` 表格补出 `turn_id`。
- `proto.ErrorCode` 新增 `ErrExpired = "expired"` 与 `ErrCapacityExceeded = "capacity_exceeded"`。

### 4.5 终端接管（`term.*`）完整载荷与规则（新增 §4.6）

```go
type TermOpenBody struct {
	TermID    string `json:"term_id"`
	SessionID string `json:"session_id"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
	ReadOnly  bool   `json:"read_only,omitempty"`
}
type TermDataBody   struct { TermID string `json:"term_id"`; Data string `json:"data"` } // base64
type TermInputBody  struct { TermID string `json:"term_id"`; Data string `json:"data"` } // base64
type TermResizeBody struct { TermID string `json:"term_id"`; Cols int `json:"cols"`; Rows int `json:"rows"` }
type TermCloseBody  struct { TermID string `json:"term_id"`; Reason string `json:"reason,omitempty"` }
```
- GUI 端点：`GET(WS) /v1/api/sessions/{id}/terminal?read_only=false`。
- 节点强制校验 `policy.allow_terminal == true`；同 Session 最多 1 个可写终端 + 多个只读观察者；开/关事件写 `audit_log`，字节流不落库。

### 4.6 GUI ↔ Hub REST API 路由表补全（更新 §5.1 与 `hub/server.go`）

| 变更 | 方法与路径 | 说明 |
|---|---|---|
| 修正 | `POST /v1/api/nodes/{id}/rpc/{method}` | 改 `GET` 为 `POST` 传 JSON 参数 |
| 新增 | `POST /v1/api/auth/session`、`/logout`、`POST /v1/api/ws-ticket` | Web 登录态与 WS 一次性票据 |
| 新增 | `POST /v1/api/dispatches/preview` | 百台派发前干跑预览（命中在线/离线节点、跳过原因、生效自治档位） |
| 新增 | `POST /v1/api/dispatches/{id}/stop` | 一键急停整批派发下所有未终态 Session |
| 新增 | `POST /v1/api/approvals/batch-decision`、`POST /v1/api/sessions/batch-read` | 批量审批与批量标已读 |
| 补全 | `GET /v1/api/dispatches`、`/dispatches/{id}`、`GET /v1/api/approvals` | 列表与聚合查询 |
| 补全 | `PATCH/DELETE /v1/api/machine-groups/{id}`、`/goal-groups/{id}`、`/projects/{id}` | 与原文档对齐 |
| 补全 | `GET /v1/api/enroll-tokens`、`DELETE /v1/api/enroll-tokens/{id}` | 纳管令牌查询与撤销 |
| 补全 | `POST /v1/api/nodes/{id}/upgrade`、`POST /v1/api/nodes/{id}/rotate-key` | 灰度自更新与密钥轮换 |
| 补全 | `GET(WS) /v1/api/sessions/{id}/terminal` | 实时终端接管 |

---

## 5. 状态机修订（对应 `state-machines.md` 与 `proto/states.go`，U-05 / U-12）

修改 `proto/states.go` 后运行 `go run ./cmd/fsmdoc` 自动同步最新状态机文档：

1. **`DaemonConnection` 补全关闭出边**：
   ```go
   {ConnDialing, ConnDisconnected, "shutdown"},
   {ConnHandshaking, ConnDisconnected, "shutdown"},
   {ConnSyncing, ConnDisconnected, "shutdown"},
   ```
2. **`Session` 补全与容错**：
   - 新增 `{SessionIdle, SessionStopped, "observed session vanished / archived"}`（被动观测无 runner，不经 `stopping`）。
   - `ReconcileOnDaemonStart` 明确：`m.State == SessionStopping && !alive` 直接上报 `SessionStopped`。
3. **并发控制与排队语义**：
   - **同 Session 追加指令互斥**：若该 Session 已有未终结的 `session.send` Command，默认返回 `409 conflict`（防止离线连点导致回合乱序）。
   - **节点并发上限 `Policy.MaxConcurrent`**：超出时节点暂入本地有界待启动队列（Session 保持 `starting`，原因 `queued_for_slot`），仅在超过 `deadline` 或本地队列满时才 `command.rejected{code: capacity_exceeded}`。

---

## 6. Adapter 与 Runner 跨平台更新（对应 `adapters.md`、`daemon/`、`adapters/`，U-06 / U-08 / U-13 / U-16 / U-19）

1. **全链路贯通 `Note` 与策略上限**：`runner.ControlRequest` 与 `adapters.Control` 补充 `Note string`；`adapters.TurnSpec` 补充 `PolicyCaps`（将本机 `policy.json` 工具边界传入 Adapter）。
2. **Prompt 一律经 `stdin` 传入**：修正 `adapters/claude/claude.go`，禁止把 `spec.Prompt` 放进命令行参数（防 Windows 32K 截断与 `ps` 泄露）；Codex (`codex exec --json -`) 同理。
3. **子进程树干净中断**：
   - Unix：Agent 子进程设 `SysProcAttr{Setpgid: true}`，中断时向 `-pgid` 发 `SIGINT` → 5s → `SIGTERM` → 3s → `SIGKILL`。
   - Windows：每回合子进程挂独立 Job Object（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`），中断超时后关 Job Handle 一次性清理整棵进程树。
4. **后台服务 `PATH` 探测**：按 `policy.agent_paths / extra_paths` → 3 秒超时 Login Shell `PATH` 探测 → 常见目录回退表顺序解析 CLI 路径。
5. **Claude `full_auto` 权限修正**：区分 `--permission-mode bypassPermissions`（当 `policy.allow_full_auto_shell == true`）与 `--permission-mode acceptEdits --allowedTools <policy 列表>`（默认保守），避免 `full_auto` 跑测试时被 Bash 拦截卡死。
6. **被动观测与 `adopt` 防双写**：按 JSONL `mtime` 增量扫描；仅允许对 `idle`（静默超阈值且无活跃原生进程占用）的 `observed` 会话执行 `session.adopt`，否则回 `409 conflict`。
7. **Worktree 防丢代码**：`git worktree add -b fleet/<short_session_id> <path> <base_ref>`；会话 `stopped` 时若工作树存在未提交改动或未推送 commit，**严禁自动删除**，标记 `worktree_dirty` 并仅在干净或显式 `force=true` 时经 `worktree.prune` 清理。

---

## 7. 新增 `gui.md` 交互规格草案（U-20）

建议在 M1 启动时正式落地为 `docs/designs/YYYY-MM-DD-m1-gui-spec/gui.md`，核心包含 5 个模块：

1. **离屏归来摘要（Catch-up Digest）**：检测到本地 IndexedDB 游标落后超过阈值（如 > 5 分钟或变更 > 20 条）时，在收件箱顶部展示可折叠汇总条（完成回合数、新增待审批数、报错/掉线节点数、新增被动观测数），支持键盘 `j`/`k` 切换与 `a`/`d` 快速审批。
2. **左侧五层树与多维聚合**：支持切换顶层聚合视角（目标组 / 机器组 / 项目 / 智能体类型），每节点展示 `Waiting / Error / Running / Unread` 四色计数，支持保存常用筛选条件为本地视图预设。
3. **批量派发器（强制预览）**：选定目标 → 先调 `POST /v1/api/dispatches/preview` 展示命中清单（区分在线直跑 / 离线排队 / 跳过原因）与每机最终生效自治档位 → 二次确认带 `Idempotency-Key` 提交。
4. **IndexedDB 增量同步引擎**：冷启动读本地渲染首屏 → 循环拉 `GET /v1/api/sync?after=cursor` → 遇 `410 cursor_expired` 自动静默切 `GET /v1/api/snapshot` 重建 → 通过 `ws-ticket` 打开 `WSS /v1/api/stream`；监听 `online` / `visibilitychange` 自动补拉重连。
5. **TS 类型生成门禁**：固定 `tygo` 生成脚本至 `gui/src/proto/`，并在 CI 中校验生成产物无漂移。
