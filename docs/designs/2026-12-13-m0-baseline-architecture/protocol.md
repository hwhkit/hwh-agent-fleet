---
title: agent-fleet 协议规范 v1（M0 标准基线）
category: design
date: 2026-12-13
status: active
milestone: M0
---

# 协议规范 v1

Go 定义见 `proto/`。本规范中 **必须 / 应当 / 可以** 对应 RFC 2119 的 MUST / SHOULD / MAY。

两条链路：

| 链路 | 传输 | 端点 |
|---|---|---|
| Node ↔ Hub | WSS（文本帧，每帧一个 JSON 信封） | `GET /v1/node/connect` |
| GUI ↔ Hub | HTTPS REST + WSS 推送 | `/v1/api/*`、`GET /v1/api/stream` |
| 纳管 | HTTPS | `POST /v1/enroll` |

---

## 1. 版本与兼容

- **协议主版本** `v`（当前 `1`）写在每个信封里。主版本不同 → Hub 以 `hello.reject{code: proto_unsupported}` 拒绝。Hub 可同时支持 `[proto_min, proto_max]`。
- **次要演进靠能力协商**：握手时双方交换 `capabilities[]`（如 `rpc.git_diff`、`term.attach`、`cmd.session_adopt`）。发送方**只能**发送对方声明过能力的可选消息/枚举值。
- 接收方**必须**忽略未知字段；对未知 `type` **必须**忽略并记录，但不断开连接；对可靠流中未知的 `kind`，节点**必须**以 `command.rejected{code: unsupported}` 回应，以免 Command 永远挂起。
- 新增字段必须可选；删除/改语义必须升主版本。

## 2. 信封（Envelope）

```json
{
  "v": 1,
  "type": "cmd",
  "id": "0193a5c2e1f07c3a9b1d2e3f4a5b6c7d",
  "ts": "2026-12-12T08:00:00.123Z",
  "seq": 42,
  "ack": 17,
  "corr": "",
  "payload": { }
}
```

| 字段 | 必填 | 说明 |
|---|---|---|
| `v` | 是 | 协议主版本 |
| `type` | 是 | 消息类型，见 §4 |
| `id` | 是 | 消息唯一 ID（UUIDv7 hex），用于日志与去重 |
| `ts` | 是 | 发送方时间 |
| `seq` | 可靠消息必填 | 发送方**可靠流**序号，从 1 开始，每个方向独立、按节点独立、永不复用 |
| `ack` | 可选 | 捎带确认：已**持久化**接收的对方可靠流最高**连续**序号 |
| `corr` | RPC 必填 | 请求/响应关联 ID |
| `payload` | 视类型 | 类型相关载荷 |

单帧上限 1 MiB；超出的内容走分块（`chunk`）或 RPC 拉取。

## 3. 连接与握手

```mermaid
sequenceDiagram
  participant D as Daemon
  participant H as Hub
  D->>H: WSS GET /v1/node/connect<br/>X-Fleet-Node: node_… / X-Fleet-Proto: 1
  H->>D: hello.challenge {nonce, hub_time, proto_min, proto_max}
  D->>H: hello.auth {node_id, sig, daemon_version, proto, capabilities, last_cseq, inventory}
  alt 通过
    H->>D: hello.ok {resume_eseq, capabilities, heartbeat_sec, config}
    D->>H: 补发发件箱中 eseq > resume_eseq 的事件
    H->>D: 补发 cseq > last_cseq 的未完结指令
  else 拒绝
    H->>D: hello.reject {code, message, retry_after_sec?}
    H--xD: close
  end
```

- 签名：`sig = Ed25519.Sign(node_key, "agent-fleet/v1/auth\n" + nonce + "\n" + node_id + "\n" + hub_time)`，base64url 无填充。
- `nonce` 32 字节随机，一次性，10 秒内有效。
- 握手须在 10 秒内完成，否则 Hub 关闭连接。
- 同一 `node_id` 的新连接鉴权成功后，Hub **必须**关闭旧连接（close code 4001 `superseded`）。
- `hello.reject.code`：`proto_unsupported`、`unknown_node`、`bad_signature`、`revoked`（daemon 收到后**必须**停止重连）、`rate_limited`、`internal`。

**心跳**：任一方每 `heartbeat_sec`（默认 20）发 `ping`，对方回 `pong`；连续 3 个周期无任何入站帧 → 视为断开。Hub 据此将节点 `presence` 置为 `offline`。

**重连退避**：指数退避 1s → 60s 封顶，±20% 抖动；`rate_limited` 时遵守 `retry_after_sec`。

## 4. 消息类型

### 4.1 分类

| 类别 | `type` | 方向 | 投递语义 |
|---|---|---|---|
| 握手 | `hello.challenge` `hello.auth` `hello.ok` `hello.reject` | 双向 | 一次性 |
| 心跳 | `ping` `pong` | 双向 | 尽力而为 |
| **可靠指令流** | `cmd` | Hub→Node | at-least-once，按 `seq` 有序，节点按 `command_id` 幂等 |
| **可靠事件流** | `evt` | Node→Hub | at-least-once，按 `seq` 有序，Hub 按 `event_id` 幂等 |
| 纯确认 | `ack` | 双向 | 无载荷，只携带 `ack` 字段（无数据可捎带时使用） |
| RPC | `rpc.req` `rpc.res` | Hub→Node 请求；V0.8 起也有 Node→Hub（`secret.fetch`） | 仅在线可用，有超时，不排队 |
| 实时流 | `term.open` `term.data` `term.input` `term.resize` `term.close` `term.ack` `metrics` | 双向 | 尽力而为，不落库。V0.8 终端（能力 `term.attach` = 远程 shell，`term.login` = 登录向导）：Hub 发 `term.open{term_id, kind: shell\|login, agent_kind?, cols, rows, operator}`；节点先回一条空的 `term.data` 表示已启动，之后 `term.data{term_id, data(base64)}` 每块不超过 32 KiB，未被 `term.ack{term_id, bytes}` 确认的输出不超过 256 KiB（Hub 在浏览器收下后才确认，端到端流控）；`term.input` / `term.resize` 由 Hub 发出；任一方 `term.close{term_id, reason, exit_code?, opened}` 结束。状态机见 `TerminalMachine` |

### 4.2 可靠流规则（核心）

**Hub → Node（指令流，`cseq`）**

1. Hub 创建 Command 时在同一事务里分配该节点的下一个 `cseq` 并落库（状态 `queued`）。
2. 节点在线时立即发送；离线时保持 `queued`。
3. 节点收到后**先持久化**（`inbox.json` 记录 `last_cseq` 与指令内容），再回 `ack`。Hub 收到 `ack ≥ cseq` → Command `queued → delivered`。
4. 节点收到 `seq ≤ last_cseq` 的重复指令：直接再次 `ack`，不重复执行。
5. 节点收到 `seq > last_cseq + 1`（出现缺口）：丢弃并回当前 `ack`；Hub 收到落后的 ack 时从 `ack+1` 重发。
6. 已过 `deadline` 的 `queued` 指令由 Hub 置为 `expired`，不再发送其原始内容（空洞处理见下）。

> **空洞处理**：被取消/过期的指令仍占用 `cseq`。Hub 以 `kind = noop` 的 Command 填补（载荷说明原因），节点照常 ack，保证序列连续。实现简单且无需额外消息类型。

**Node → Hub（事件流，`eseq`）**

1. daemon 产生事件时先追加到本地发件箱（分段 JSONL，`fsync` 后）再发送。
2. Hub 在**同一事务**里写入 `events` 表并推进 `nodes.last_eseq`，然后 `ack`。
3. 重复（`event_id` 已存在或 `seq ≤ last_eseq`）→ 直接 ack。
4. 缺口 → 丢弃并回当前 ack，daemon 从 `ack+1` 重发。
5. daemon 收到 ack 后可截断发件箱；发件箱上限默认 512 MiB，超限时丢弃最旧的 `session.message` 类低优先级事件并插入一条 `outbox.dropped{from,to}`，**状态类事件永不丢弃**。

**确认时机**：收到可靠消息后 ≤ 200ms 或累计 64 条时必须发送确认（可捎带在任意出站帧的 `ack` 字段）。

### 4.3 指令（`cmd.payload`）

```json
{ "command_id": "cmd_…", "kind": "session.start", "session_id": "sess_…", "deadline": "…", "body": { } }
```

| `kind` | `body` | 节点处理 |
|---|---|---|
| `session.start` | `{agent_kind, project{id,vcs_remote,path?}, workdir_mode(in_place\|worktree), turn_id, instruction, autonomy, native_resume_id?, env_allow[], profile?}` | 校验 policy → 启动 runner → 首回合。`profile`（V0.8，能力 `cmd.profile`）是 Hub 合并后的生效配置档 `{sources[], sha256, body{model, instructions, mcp_servers, env, plugins, isolate_user_config}}`；daemon 先按 `env_deny` 过滤 `env` |
| `session.send` | `{turn_id, text, profile?}` | 追加指令：会话须为 `idle`/`awaiting_input`/`failed`；同一会话同时最多一个未完成回合（Hub 侧先行拦截，见 §5.1） |
| `session.interrupt` | `{}` | 中断当前回合 → `idle(outcome=interrupted)` |
| `session.stop` | `{}` | 结束会话并释放 runner → `stopped` |
| `session.resume` | `{}` | 对 `lost` 会话用原生 resume 重新拉起 |
| `session.adopt` | `{native_session_id, agent_kind, workdir}` | 把被动观测的会话转为托管 |
| `approval.decide` | `{approval_id, decision(approve\|deny), note?}` | 经 runner 控制通道回传给 Adapter（`note` 全链路透传） |
| `node.configure` | `{labels?, heartbeat_sec?, observe?}` | 热更新（受 policy 封顶）；`observe` 写回 `daemon.json` 立即生效 |
| `node.upgrade` | `{version, url, sha256, signature}` | 进入 Upgrade 状态机 |
| `noop` | `{reason}` | 仅确认 |

### 4.4 事件（`evt.payload`）

```json
{ "event_id": "evt_…", "kind": "session.state", "session_id": "sess_…", "command_id": "", "at": "…", "body": { } }
```

| `kind` | `body` | Hub 处理 |
|---|---|---|
| `command.accepted` | `{}` | Command → `accepted` |
| `command.rejected` | `{code, message}` | Command → `rejected`；相关 Session → `failed` |
| `command.completed` | `{result?}` | Command → `completed` |
| `command.failed` | `{code, message}` | Command → `failed` |
| `session.state` | `{state, prev, version, outcome?, reason?}` | 校验迁移后更新 Session（见 §6） |
| `session.discovered` | `{native_session_id, agent_kind, workdir, title, updated_at, messages?}` | 按 `(node, agent_kind, native_session_id)` 建立/更新 `origin=observed` 会话（只读，`idle`）；挂到该节点上路径包含 `workdir` 的项目（最深匹配），没有时自动建一个以目录名命名、检出位置标记 `discovered` 的项目。节点开启观测（`daemon.json observe` / `run --observe` / `node.configure`）后每 15 秒扫描一次，上报 mtime 变化或有新对话行的会话，跳过自己托管的会话。V0.5 起（能力 `evt.session_transcript`）可选字段 `messages[]` 携带自上次上报以来新增的对话行 `{offset, role, tool?, text, at?}`，每条事件最多 200 行；`offset` 是该行在原生 transcript 中的字节偏移，Hub 按 `(session, offset)` 去重，因此重发安全。`updated_at` 保持原生会话的最后活动时间 |
| `turn.started` | `{turn_id, index}` | 新建 Turn |
| `turn.completed` | `{turn_id, outcome, summary, native_session_id?, usage?}` | 结束 Turn，更新摘要、`unread=true` |
| `session.message` | `{turn_id, role(user\|assistant\|tool\|system), text, tool?, truncated}` | 存档，用于详情抽屉 |
| `plan.update` | `{items[{text,status(pending\|in_progress\|done)}]}` | 结构化进度 |
| `approval.requested` | `{approval_id, turn_id, tool, summary, detail}` | 新建 Approval(pending) |
| `approval.resolved` | `{approval_id, state, decided_by}` | 节点侧自动批准/超时 |
| `git.summary` | `{branch, head, ahead, behind, dirty_files, insertions, deletions}` | runner 在每个回合结束后用只读 git 命令（`--no-optional-locks`）采集，先于 `turn.completed` 上报；Hub 存到 `Session.git_summary`，卡片与详情抽屉展示 |
| `node.inventory` | `{agents[AgentInstall], projects[ProjectLocation], resources}` | 刷新节点能力。`AgentInstall.logged_in` 取自智能体 CLI 自己的状态命令（Claude Code：`claude auth status`），不读凭据文件；缺省表示未知。daemon 每 10 分钟、以及每个回合结束后重新探测，有变化才上报（V0.7.1）。V0.8 起 `AgentInstall` 另有可选字段 `name`（显示名）、`driver`（`native` / `acp` / `cli` 或节点注册的驱动名）、`caps`（`resume` / `interrupt` / `approvals` / `plan` / `usage` / `observe`；新 daemon 总是发送，无能力时为 `[]`，老 daemon 不发即为未知，Hub 不据此拦截）、`max_autonomy`（`full_auto` 表示智能体不能中途暂停审批）。`agent_kind` 不再是封闭枚举，Hub 只校验格式（小写字母开头，小写字母、数字、下划线，最多 32 字符） |
| `node.upgrade` | `{state, version, error?}` | Upgrade 状态机 |
| `outbox.dropped` | `{from_seq, to_seq, count}` | 记录数据缺失 |

### 4.5 RPC

`rpc.req{method, params}` / `rpc.res{result? , error?{code,message}}`，`corr` 关联，默认超时 15s。v1 方法：`git.diff{session_id, path?}`、`fs.list{session_id, path}`、`session.transcript{session_id, before_turn?, limit}`、`node.probe{}`。节点离线时 Hub API 直接返回 `503 node_offline`。

## 5. GUI ↔ Hub API

鉴权：`Authorization: Bearer <operator token>`。令牌有两种：部署时注册的长期操作员令牌（脚本用），以及用账号密码登录换取的登录令牌（7 天过期，`POST /v1/api/logout` 立即吊销，改密码会吊销该账号的全部登录令牌）。V0.6 起登录走 **SCRAM-SHA-256**（RFC 5802 / 7677，承载在 JSON 上，实现见 `proto/scram.go`）：浏览器用 PBKDF2-HMAC-SHA256 在本地把密码算成一次性证明，**密码本身不经过网络、Hub 也不保存**；Hub 只存 `(salt, iterations, StoredKey, ServerKey)`，库被盗也不能直接登录；质询单次有效、60 秒过期，截获的请求无法重放；Hub 回传 `server_signature`，浏览器校验后才接受令牌（双向认证）。SCRAM 保护的是密码，令牌仍靠 TLS 保护，所以对外必须走 HTTPS。V0.5 存的 PBKDF2 哈希在 Hub 启动时原地转换为 SCRAM 校验值，原密码继续有效。**令牌只能放在请求头，绝不出现在 URL 中**（V0.1，评审 U-03）。浏览器无法给 WebSocket 设置请求头，所以先 `POST /v1/api/ws-ticket` 换取 60 秒内有效、只能用一次的票据，再连 `/v1/api/stream?ticket=`；非浏览器客户端也可以直接在请求头带 Bearer。WebSocket 握手校验 `Origin` 必须与 `Host` 一致（不带 `Origin` 的非浏览器客户端放行）。创建类写操作（派发、追加指令、新建机器组/目标组/项目）支持 `Idempotency-Key`，24 小时内的重复请求直接返回首次的响应，并带上 `Idempotent-Replayed: true`。派发还可以用客户端预生成的 `dsp_` id 实现幂等。

### 5.1 资源

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/v1/api/login/challenge` | V0.6：`{username, client_nonce}` → `{mechanism, challenge_id, nonce, salt, iterations, expires_at}`；未知账号也返回同样形态的质询（不暴露账号是否存在） |
| POST | `/v1/api/login` | V0.6：`{username, challenge_id, client_proof}` → `{token, username, expires_at, server_signature}`；两个登录接口都无需鉴权，共用按来源 IP 每分钟 20 次限流（`429`），错误一律 `401`。V0.5 的 `{username, password}` 明文形式已移除 |
| POST | `/v1/api/logout` | V0.5：吊销当前请求使用的令牌 |
| GET | `/v1/api/snapshot` | 全量快照 + `hub_seq` + `hub_id`（首次打开、游标过期或 `hub_id` 变化时）。V0.6 起 `hub_id` 是数据库创建时生成的随机标识，客户端只在 `hub_id` 相同时才能用缓存的游标续传 |
| GET | `/v1/api/sync?after=<hub_seq>&limit=500` | 增量变更流 `{changes[], next, has_more, hub_id}`；游标早于保留窗口 → `410 cursor_expired` |
| POST | `/v1/api/ws-ticket` | 签发一次性 WebSocket 票据 `{ticket, expires_at}`（60 秒） |
| GET(WS) | `/v1/api/stream?after=<hub_seq>&ticket=<ticket>` | 先补发再实时推送；每帧是一个 `SyncResponse`；空闲 25 秒发一次 ping |
| GET | `/v1/api/nodes` `/nodes/{id}` `/machine-groups` `/goal-groups` `/projects` `/approvals`（待决） | 列表 / 详情 |
| GET | `/v1/api/sessions?goal=&mgrp=&node=&agent=&project=&state=&attention=&unread=` | 多维筛选 |
| GET | `/v1/api/sessions/{id}` `/sessions/{id}/turns` `/sessions/{id}/messages?turn=&limit=&after_event=` | 详情。`messages` 默认返回最新 `limit` 条（旧→新）；V0.6 带 `after_event=<event_id>` 时返回该事件之后的 `limit` 条，客户端据此向后翻页，未知的 `after_event` → `410 cursor_expired` |
| GET | `/v1/api/sessions/{id}/transcript?after=<offset>&limit=` | V0.5：观测会话的对话行 `[{offset, role, tool, text, at}]`，按 offset 升序，默认从头开始，最多 2000 行 |
| GET | `/v1/api/inbox` | 按注意力分桶的计数与列表 |
| POST | `/v1/api/dispatches` | 派发：`{id?, instruction, target, autonomy?, goal_group_id?, workdir_mode?, ttl_sec?}`。`ttl_sec` 省略表示一直等节点上线；过期后指令变为 `expired`，会话变为 `failed`。离线不算跳过原因；被跳过的节点（已隔离、未安装该 Agent、项目在该节点没有检出位置）在 `skipped[]` 中返回 |
| POST | `/v1/api/dispatches/preview` | 派发预演（V0.2）：请求体同派发，不写库；返回 `{targets[{node_id,node_name,presence,workdir}], skipped[], autonomy, truncated}`，GUI 先预览再确认 |
| POST | `/v1/api/dispatches/{id}/stop` | 停止一次派发产生的全部会话（`pending` 的由 Hub 直接取消），返回 `{dispatch_id, stopping[]}` |
| POST | `/v1/api/dispatches/{id}/retry` | V0.7：`{node_ids?}` 用原指令在指定节点重跑；不填时重跑每台节点上最新一次为 `failed` / `lost` 的；新会话加入同一个派发（保留历史）；没有可重跑的返回 `409` |
| GET/POST | `/v1/api/emergency-stop` | 急停开关 `{engaged, reason?}`：启用时立即停止所有活跃托管会话，并让派发与追加指令返回 `403 forbidden`（`details.reason = emergency_stop`），直到解除。状态以 `entity = setting`、`entity_id = emergency_stop` 进入变更流，并包含在快照的 `emergency` 字段中 |
| POST | `/v1/api/sessions/{id}/messages` | 追加指令；已有排队或执行中的回合时返回 `409 conflict`（`details.reason = turn_in_flight`） |
| POST | `/v1/api/sessions/archive` | V0.7：`{session_ids, archived}` 批量归档 / 取消归档（单次最多 2000 个）；仍在运行的托管会话不会被归档，在 `skipped` 中返回；会话有新动态时自动取消归档；会话实体新增可选字段 `archived` |
| GET | `/v1/api/search?q=&limit=` | V0.7：在标题与摘要、用户指令、助手回复、观测对话中查找（至少 2 个字符，`%` `_` 按字面匹配），每个会话一条 `{session_id, where, snippet}`，按最近活动排序 |
| PATCH | `/v1/api/sessions/{id}` | V0.7：`{title?, goal_group_id?}` 改标题（仅托管会话，观测会话的标题来自原会话）、归入或移出目标（`""` 移出）；不算活动，`updated_at` 不变 |
| PATCH | `/v1/api/goal-groups/{id}` | V0.7：`{name?, description?, default_autonomy?, archived?}` 编辑或归档目标 |
| POST | `/v1/api/sessions/{id}/interrupt` `/stop` `/resume` `/read` | 控制（`/adopt` 在 M2）。对 `pending` 会话执行 stop 由 Hub 直接取消，不会下发到节点 |
| POST | `/v1/api/approvals/{id}/decision` | `{decision, note?}` |
| POST | `/v1/api/machine-groups` `/goal-groups` `/projects` | 新建 |
| PUT | `/v1/api/machine-groups/{id}/members` | `{node_ids}` 替换成员 |
| POST | `/v1/api/projects/{id}/locations` | `{node_id, path}` 添加检出位置；V0.7 起可用 `{locations: [{node_id, path}, …]}` 在一个事务里批量添加（同一路径登记到多台机器） |
| PATCH | `/v1/api/projects/{id}` | V0.7：`{name?, vcs_remote?}` 重命名或设置远端 |
| POST | `/v1/api/projects/{id}/merge` | V0.7：`{project_ids: […]}` 把同一仓库被分别发现的多个项目合并进来：检出位置（去重）与会话移过来，原项目删除；派发记录保留原目标作为历史 |
| PATCH | `/v1/api/nodes/{id}` | `{name?, labels?, admin_state?}`：cordon / uncordon / revoke（revoke 会立即断开连接） |
| POST | `/v1/api/enroll-tokens` | 生成纳管令牌与一键安装命令；V0.7 起可带 `max_uses`（≤ 1000）让一个令牌接入多台机器，令牌在最后一次使用后才变为 `used`；安装命令改为 `enroll && install`（安装为登录自启服务） |
| POST | `/v1/api/nodes/{id}/rpc/{method}` | RPC 代理（git diff 等；节点离线时返回 503） |
| GET | `/`、`/healthz` | 内嵌 Web 控制台；健康检查 |

### 5.2 错误格式

```json
{ "error": { "code": "invalid_transition", "message": "session is stopped", "details": {} } }
```

错误码（`proto.ErrorCode`）：`bad_request`、`unauthorized`、`forbidden`、`not_found`、`conflict`、`invalid_transition`、`node_offline`、`cursor_expired`、`policy_denied`、`unsupported`、`rate_limited`、`internal`。

### 5.3 同步语义

- 每个实体变更在同一事务内写入 `changes(hub_seq, entity, entity_id, op, data)`；`data` 是变更后的完整快照（不是 diff），GUI 用 upsert 覆盖本地缓存即可。
- GUI 本地持久化游标与缓存（IndexedDB）；冷启动 = 读本地缓存 → `sync?after=cursor` → 打开 `stream`。
- 保留窗口默认 30 天；同一实体的旧 Change 可压缩，只保留最新一条。

## 6. 状态权威与冲突规则

| 状态 | 权威方 | 规则 |
|---|---|---|
| Command | Hub（基于节点的 ack / 事件推进） | 只能按状态机迁移；非法迁移的事件被记录为异常并忽略 |
| Session `pending` 及取消 | Hub | 节点接受前用户 stop → Hub 直接 `pending → stopped` 并以 `noop` 替换未送达指令 |
| Session 其余状态 | Node | 节点上报带 `version`（单调）；Hub 丢弃 `version` 不大于当前的上报；迁移非法时**仍采纳节点状态**并记录 `anomaly`（节点是执行事实） |
| Approval | 先到先得 | 用户决定与节点超时/自动批准竞争时，以 Hub 先落库者为准；后到者返回 `409 conflict` |

## 7. 纳管（Enrollment）

1. 操作员 `POST /v1/api/enroll-tokens {machine_group_ids, labels, ttl, max_uses}` → `{token, install_command, max_uses}`。
2. 目标机执行一键脚本：下载 daemon → `fleet-daemon enroll --hub https://… --token …`。
3. daemon 本地生成 Ed25519 密钥 → `POST /v1/enroll {token, public_key, hostname, os, arch, daemon_version}` → `{node_id, hub_url, heartbeat_sec}`。该接口按来源 IP 限流（默认每分钟 10 次，`fleet-hub -enroll-rate`），超出返回 `429 rate_limited` 与 `Retry-After`。
4. 写入 `daemon.json` 与 `node.key` → 安装用户态自启动 → 首次连接。
5. 令牌一次性；Hub 只保存其 SHA-256。

## V0.8 终端与登录向导 API（设计 §5.3–5.4）

| 接口 | 说明 |
|---|---|
| `GET /v1/api/whoami` | `{actor, kind: user\|token, username?}`，控制台据此决定二次验证要密码还是令牌 |
| `POST /v1/api/step-up` | 二次验证：控制台账号用 `POST /v1/api/login/challenge` 的质询交 SCRAM 证明 `{challenge_id, client_proof}`；操作员令牌会话交 `{token}`。成功后 5 分钟内可打开终端；失败返回 403（不是 401，不会登出） |
| `POST /v1/api/nodes/{id}/terminals` | `{kind: shell\|login, agent_kind?, cols, rows}` → `{term_id, ticket}`。需要二次验证（否则 403 `details.reason = step_up_required`）、节点在线、节点声明了对应能力（shell 需 `term.attach`，否则 403 并说明 `allow_terminal`）；同一台机器同时只允许一位操作者的终端 |
| `GET /v1/api/terminals/{id}/ws?ticket=` | WebSocket，票据一次性、60 秒内有效。控制台发 `{type: input\|resize\|close}`，收 `{type: opened\|output(data base64)\|closed(reason, exit_code)}` |
| `GET /v1/api/terminals?node=` | 终端与登录向导记录（审计用） |
| `GET /v1/api/terminals/{id}/cast` | shell 的 asciicast v2 录制（保留 30 天；登录向导不录制） |

## V0.8 凭据、交接与文件面板（设计 §5.3、§5.4、§7.3）

| 接口 / 消息 | 说明 |
|---|---|
| `GET /v1/api/secrets` · `PUT /v1/api/secrets/{name}{value}` · `DELETE …` | 凭据只写不读：列表只有名称、更新时间、更新者；Hub 用 `secrets.key`（与数据库同目录，不在库内）做 AES-256-GCM 加密，名称作为附加数据 |
| 配置档 `body.secrets[]` | 只列名称。命令里只带名称 |
| `rpc.req secret.fetch{session_id, names}`（节点 → Hub，能力 `rpc.secret` = 节点策略 `accept_secrets`） | 回合开始时在线拉取。Hub 只为"该节点上的这个会话、其当前生效配置档引用的名称"返回值，每次写审计（不含值）。daemon 不落盘：新 runner 经进程环境变量 `AGENT_FLEET_SECRETS` 拿到（runner 启动即清除），在跑的 runner 经内存中的控制请求拿到；只把配置档列出的名称放进智能体的环境变量 |
| `POST /v1/api/sessions/{id}/handoff{node_id?, agent_kind?, instruction, autonomy?}` | 在另一台机器和 / 或另一个智能体上新建会话，首条提示 = 交接包（原始任务、各回合摘要、最近对话、Git 状态，带 `=== HANDOFF PACKAGE ===` 分隔）+ 新指令；新会话 `handoff_from` 指向原会话，同一目标 |
| `GET /v1/api/nodes/{id}/files?path=` · `PUT …/files{path, content, expect_mod_time?}`（`rpc.req fs.read / fs.write`，能力 `rpc.fs_edit` = 节点策略 `allow_file_edit`） | 需要二次验证。节点只允许 `allowed_project_roots` 和智能体配置目录内的文本文件（≤ 1 MiB），解析符号链接后再判断；凭据类文件名一律拒绝；写入原子替换，`expect_mod_time` 不符返回 409。Hub 审计写入（路径、大小） |
