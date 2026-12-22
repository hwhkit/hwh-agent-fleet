---
title: agent-fleet 数据模型（M0 标准基线）
category: design
date: 2026-12-13
status: active
milestone: M0
---

# 数据模型

Go 定义见 `proto/model.go`；Hub 物理表见 `hub/store/schema.sql`。

## 1. 标识符规范

- 格式：`<前缀>_<UUIDv7 去连字符小写>`，例如 `sess_0193a5c2e1f07c3a9b1d2e3f4a5b6c7d`。UUIDv7 保证按创建时间有序。
- 生成方：**谁创建谁生成**。GUI 可预生成 `dsp_` 用作幂等键；Session / Command 由 Hub 生成；Event 由 Node 生成。

| 前缀 | 实体 | 前缀 | 实体 |
|---|---|---|---|
| `node` | 节点 | `cmd` | 指令 |
| `mgrp` | 机器组 | `evt` | 事件 |
| `goal` | 目标组 | `apv` | 审批 |
| `proj` | 项目 | `turn` | 回合 |
| `sess` | 会话 | `enr` | 纳管令牌 |
| `dsp` | 派发 | `tok` | 操作员令牌 |

时间一律 UTC RFC 3339（纳秒可选）；JSON 字段一律 `snake_case`；枚举值一律小写 `snake_case` 字符串。

## 2. 五层组织

```mermaid
erDiagram
  GOAL_GROUP ||--o{ SESSION : "归属(可选)"
  GOAL_GROUP ||--o{ DISPATCH : "归属(可选)"
  MACHINE_GROUP }o--o{ NODE : "成员(多对多)"
  NODE ||--o{ AGENT_INSTALL : "探测到"
  NODE ||--o{ PROJECT_LOCATION : "检出于"
  PROJECT ||--o{ PROJECT_LOCATION : ""
  PROJECT ||--o{ SESSION : ""
  NODE ||--o{ SESSION : "执行于"
  DISPATCH ||--o{ SESSION : "扇出"
  SESSION ||--o{ TURN : ""
  SESSION ||--o{ APPROVAL : ""
  SESSION ||--o{ COMMAND : ""
```

| 层 | 实体 | 说明 |
|---|---|---|
| 1 目标组 | `GoalGroup` | 业务目标（如“Q1 重构支付”）。承载默认自治档位与默认指令模板。会话可不属于任何目标组。 |
| 2 机器组 | `MachineGroup` | 节点集合，**多对多**（一台机器可同时属于“GPU 机”和“北京机房”）。另有自由标签 `labels`。 |
| 3 智能体类型 | `AgentKind` 枚举 + `AgentInstall` | 枚举为静态值：`claude_code`、`codex`、`zcode`、`deepseek_harness`、`pty`；`AgentInstall` 是节点上实际探测到的安装（版本、路径、是否已登录）。 |
| 4 项目 | `Project` + `ProjectLocation` | 项目身份 = 规范化的 Git 远端 URL（无远端则用名字）；`ProjectLocation` 记录它在某节点上的路径。**项目目录内不写任何文件。** |
| 5 会话 | `Session` | 节点 × Agent × 项目 上的一次长期执行。 |

筛选维度：任意组合 `goal_group_id`、`machine_group_id`、`node_id`、`agent_kind`、`project_id`、`state`、`attention`、`origin`、`unread`。

## 3. 实体字段（摘要）

### Node
`id, name, hostname, os(linux|darwin|windows), arch, public_key, daemon_version, proto_version, labels{}, admin_state(active|cordoned|revoked), presence(online|offline), last_seen_at, resources{cpu,mem,disk}, enrolled_at`

> `admin_state` 与 `presence` 是**两个正交字段**：`cordoned` 表示不接受新会话但已有会话继续；`revoked` 为终态，拒绝连接。

### Project / ProjectLocation
`Project{id, name, vcs_remote, default_branch}`；`ProjectLocation{project_id, node_id, path, discovered(bool)}`

### Session
| 字段 | 说明 |
|---|---|
| `id, node_id, project_id, agent_kind, goal_group_id?, dispatch_id?` | 五层归属 |
| `origin` | `managed`（本系统派发）/ `observed`（被动观测的本地已有会话，只读，可 `adopt`） |
| `state` | Session 状态机，见 state-machines.md |
| `autonomy` | 生效的自治档位 `full_auto` / `gated`（已按覆盖链解析） |
| `native_session_id` | Agent 原生会话 ID（如 Claude 的 session uuid），用于 `--resume` |
| `workdir` / `worktree` | 实际工作目录；若使用外部 worktree 则记录其路径与分支 |
| `last_turn_outcome` | `success` / `error` / `interrupted` |
| `summary` | 最近回合的结果摘要（Agent 产出或首尾截断） |
| `unread` | 有用户未查看的新结果 |
| `usage` | 累计 token / 费用（Agent 能提供时） |
| `state_version` | 每次状态变化 +1，用于乐观并发与乱序丢弃 |

### Turn
`id, session_id, index, command_id, input(text), started_at, ended_at, outcome, summary`

### Dispatch
`id, instruction, target(TargetSelector), autonomy?, goal_group_id?, created_by, created_at`；聚合状态由其 Session 状态计数派生，不单独建状态机。

`TargetSelector{node_ids[], machine_group_ids[], labels{}, agent_kind, project_id, max_nodes?}` —— 组内取并集，组间取交集。

### Command
`id, node_id, session_id?, seq(cseq), kind, payload, state, deadline, created_at, delivered_at, finished_at, error?`

### Approval
`id, session_id, turn_id, tool, summary, detail, state, decided_by(user|policy|timeout), decided_at`

### Operator（V0.5）
`operators(username, password_hash, created_at, updated_at)`：控制台登录账号，密码用 PBKDF2-SHA256（60 万次迭代、16 字节随机盐）存储。登录令牌存在 `api_tokens`，名为 `user:<username>`，带 `expires_at`；长期操作员令牌的 `expires_at` 为空。

### ObservedMessage（V0.5）
`observed_messages(session_id, pos, role, tool, text, at)`，主键 `(session_id, pos)`：观测会话的对话行，`pos` 是该行在原生 transcript 中的字节偏移，重复上报被忽略；会话删除时级联删除。

### AgentProfile（V0.8）
`id(prof_), name, agent_kind（空 = 全部智能体）, version, body{model, instructions, mcp_servers{名称:{command,args,env}}, env, plugins[], isolate_user_config}, assignments[{scope: default|machine_group|project|goal_group, scope_id}], archived`。表 `agent_profiles`、`profile_assignments`；改 `body` 时 `version` 加一。API：`GET/POST /v1/api/profiles`、`PATCH /v1/api/profiles/{id}`；快照带 `profiles`，同步流实体 `profile`。`Project` 与 `GoalGroup` 新增 `instructions`（`PATCH` 可改），`Session` 新增 `profile`（最近一回合用的配置档，如"构建机 v3 + 项目说明"），`Dispatch` 新增 `profile_id`（派发层配置档）。合并规则见 V0.8 设计 §5.2。

### Secret / 交接 / 终端记录（V0.8）
`secrets(name, nonce, ciphertext, updated_at, updated_by)`：密文，密钥在 `secrets.key`。同步流实体 `secret` 只带名称和时间。`Session.handoff_from`：交接来源。`terminal_sessions(id, node_id, operator, kind, agent_kind, started_at, ended_at, reason, exit_code, recording)`：终端与登录向导记录，shell 的 asciicast 录制在 `recording`，30 天后清理。

### Change（同步流）
`hub_seq(全局单调), entity(node|session|...), entity_id, op(upsert|delete), data(快照), ts`

## 4. 自治档位覆盖链

`session.autonomy` > `goal_group.default_autonomy` > `project.default_autonomy` > 全局默认（`gated`），并且最终受节点 `policy.max_autonomy` 封顶。

## 5. 节点本地 policy（`policy.json`）

| 字段 | 默认 | 说明 |
|---|---|---|
| `allowed_project_roots` | 空 = 任意已存在目录 | 会话 workdir 必须位于其中某个根目录下 |
| `allowed_agents` | 空 = 全部已探测到的 | 不在列表中的 Agent 不上报、不执行 |
| `max_autonomy` | `full_auto` | 设为 `gated` 时强制所有会话走审批 |
| `max_concurrent_sessions` | 0 = 不限 | 超出时 `session.start` 返回 `rejected(policy_denied)` |
| `extra_paths` | — | 追加到 `PATH` 最前面的目录（支持 `~` 与 `$VAR`）。后台服务拿不到登录 shell 的 `PATH`，用它让 daemon 找到 `~/.local/bin`、nvm、Homebrew 下的 Agent CLI |
| `env_deny` | `["FLEET_ADMIN_TOKEN", "AGENT_FLEET_ENROLL_TOKEN"]` | runner 与 Agent 不继承的环境变量名，支持 `AWS_*`、`*_SECRET` 这类通配（Windows 不区分大小写）；显式写 `[]` 关闭过滤 |
| `allow_terminal` | `false` | V0.8：控制台可打开这台机器的远程终端（daemon 运行用户的完整权限，不限目录） |
| `allow_agent_login` | `true` | V0.8：控制台可在 PTY 里运行智能体自己的登录命令（登录向导） |
| `accept_secrets` | `false` | V0.8：接收 Hub 下发的凭据（在线拉取、只进智能体进程环境变量）。环境变量过滤 `env_deny` 不作用于这些显式下发的凭据 |
| `allow_file_edit` | `false` | V0.8：控制台文件面板可读写 `allowed_project_roots` 与智能体配置目录内的文本文件（凭据类文件除外）；未设 `allowed_project_roots` 时只有智能体配置目录 |
| `agents` | 空 | V0.8：用已注册驱动定义更多智能体（`AgentSpec`，见 adapters.md）；只有本地策略能写命令行。`gated_env` / `full_auto_env` 按自治档位给智能体加环境变量；`cli` 驱动用 `cli`（`first` / `resume` / `prompt_via` / `non_repo` / `login_required`） |
| `agent_options` | — | 按 Agent 传递参数，例如 `{"claude_code": {"full_auto_mode": "acceptEdits", "allowed_tools": "Read,Grep"}}` |解析在 Hub 派发时完成，节点在接受时再次封顶校验。
