---
title: Adapter 契约与 Runner 本地协议（M0 标准基线）
category: design
date: 2026-12-13
status: active
milestone: M0
---

# Adapter 契约与 Runner 本地协议

Go 接口见 `adapters/adapter.go` 与 `daemon/runner/`。

## 1. 分层

```text
daemon ──(本地控制通道: JSON 行指令)──▶ runner ──▶ Adapter.RunTurn ──▶ Agent CLI 进程
   ▲                                          │
   └──────(tail events.jsonl: 规范化事件)──────┘
```

- **runner** 是每会话一个的独立宿主进程（`fleet-daemon runner --session <id>`），在会话存续期间常驻，回合之间可以不持有 Agent 进程。
- **Adapter** 运行在 runner 内，负责“原生接口 ⇄ 规范化事件”的翻译。
- **daemon** 只读 `events.jsonl` 并维护每个会话的读取偏移（持久化），由此生成 `evt` 并写入发件箱。daemon 崩溃/升级期间事件只是在文件里堆积，不会丢失。

## 2. Adapter 接口

```go
type Adapter interface {
    Kind() proto.AgentKind
    Capabilities() Capabilities
    // Detect 在 PATH 中探测安装与登录状态（daemon 调用，结果进入 node.inventory）。
    Detect(ctx context.Context) (*proto.AgentInstall, error)
    // RunTurn 执行一个回合，阻塞到回合结束。事件通过 sink 输出；控制信号（中断、审批决定）经 ctl 传入。
    RunTurn(ctx context.Context, spec TurnSpec, sink EventSink, ctl <-chan Control) (TurnResult, error)
    // Discover 列出本机已有的原生会话（被动观测）。不支持则返回 ErrUnsupported。
    Discover(ctx context.Context) ([]proto.ObservedSession, error)
}

// 可选（V0.5）：读取观测会话的对话内容。from 是字节偏移，只返回完整的行，
// 最多 max 条，并返回下次继续的偏移。只读，与 Discover 相同。
type Transcriber interface {
    Transcript(ctx context.Context, nativeID string, from int64, max int) ([]proto.ObservedMessage, int64, error)
}
```

Claude 的 `Transcript` 读取 `<config>/projects/*/<session>.jsonl`：保留用户输入、助手文本和工具调用（工具名 + 最有代表性的一个参数），跳过工具结果、thinking 和 Claude Code 自己的 `<command-…>`/`<system-reminder>` 包装；单条文本截到 8000 字，单次最多约 384 KiB。

`Capabilities`：`Resume`、`Interrupt`、`Approvals(none|native)`、`StructuredOutput`、`PlanUpdates`、`Usage`、`Observe`、`Interactive(PTY)`、`FullAutoOnly`（V0.8：既不能审批也没有受限沙箱，Hub 拒绝以 `gated` 派发）。

V0.8 起 daemon 用 `adapters.Describe` 把它们写进 `node.inventory`：`caps` 列表、`driver`、`name`（适配器可实现 `Info()`）和 `max_autonomy`。Codex 没有审批往返但 `gated` 有只读沙箱，所以不是 `FullAutoOnly`。

**驱动与智能体定义（V0.8）**：`adapters.RegisterDriver(name, func(AgentSpec) (Adapter, error))` 注册驱动；节点 `policy.json` 的 `agents[]` 用 `AgentSpec`（`kind`、`name`、`driver`、`command`、`args`、`version`、`status`、`login`、`cli`、`max_autonomy`）定义更多智能体，daemon 启动时注册，`allowed_agents` 同样适用。命令行只能写在本地策略里，Hub 只按 `kind` 引用。runner 由 `spec.json` 里的 `agent` 字段重建适配器。驱动包可用 `adapters.AddCatalog` 提供内置定义，daemon 在策略定义之后注册它们（同名时策略优先）；ACP 内置定义只在命令存在且 ACP 握手成功时上报，握手结果按可执行文件缓存，不会每次刷新都重启智能体。持有进程的适配器实现 `adapters.Closer`，runner 退出时关闭。设计见 `docs/designs/2026-12-22-v0.8-agent-integration-and-remote-env/design.md` §4。
Hub 依据节点上报的能力决定 GUI 上哪些按钮可用；节点收到不支持的指令必须 `rejected(unsupported)`。

### 规范化事件（runner → daemon，`events.jsonl` 每行一条）

```json
{"rseq": 12, "at": "…", "kind": "session.message", "turn_id": "turn_…", "body": {"role": "assistant", "text": "…"}}
```

`kind` 取值与协议 §4.4 中会话相关事件一致：`turn.started`、`session.message`、`plan.update`、`approval.requested`、`approval.resolved`、`turn.completed`、`session.state`、`git.summary`。`rseq` 为会话内单调序号，daemon 以其去重。

### 状态推导

Adapter **不直接设置会话状态**；runner 根据规范化事件，用 `proto.SessionMachine` 推进状态并写出 `session.state` 事件：

| 事件 | 迁移 |
|---|---|
| runner 启动完成 | `starting → running`（首回合）|
| `turn.started` | `idle/failed/awaiting_input → running` |
| `approval.requested`（gated） | `running → awaiting_approval` |
| 审批决定送达 | `awaiting_approval → running` |

### 两段式审批（V0.4，评审 U-04）

`adapters.Gate` 统一实现，Claude 适配器和 fake 适配器共用：

1. **热等待**：Agent 请求授权时发出 `approval.requested`，会话进入 `awaiting_approval`，Agent 进程原地等待，最长 `approval_window`（Claude 默认 5 分钟，`agent_options.claude_code.approval_window` 可改）。窗口内的决定直接回给 Agent。
2. **挂起**：窗口过后，适配器发一条 `session.message`（`role=system, tool=approval`）说明已挂起，然后结束 Agent 进程树释放资源。runner 继续存活并持有这个回合，会话保持 `awaiting_approval`，daemon 重启不影响。
3. **续跑**：操作员之后（哪怕几小时后）批准或拒绝，runner 用原生会话 `--resume` 重新拉起 Agent，提示词告知决定与备注；若是批准，同一个工具调用（工具名 + 输入哈希）会被预先放行一次，不再重复询问。整个过程在 Hub 看来是同一个回合，用量累加。

Claude 的授权问题经 `--permission-prompts host --permission-prompt-tool mcp__fleet__approve` 交给一个内联 `--mcp-config` 声明的 stdio MCP 服务器，也就是 `fleet-daemon approval-mcp --addr <runner 控制地址>-apv`。它再通过 `daemon/ipc` 把问题转给适配器。已在 Claude Code 2.1.302 上确认参数被接受、MCP 服务器握手成功（`mcp_servers[].status = connected`）；因参考机器登录已过期，完整的批准往返尚未在真机上跑通。节点可用 `agent_options.claude_code.approvals = "none"` 退回旧行为（无人应答即拒绝）。
| Agent 发问 / 需要人工输入 | `running → awaiting_input` |
| `turn.completed{success\|interrupted}` | `running → idle` |
| `turn.completed{error}` | `running → failed` |

## 3. Runner 控制协议（本地控制通道）

地址由 `daemon/ipc` 决定：Linux/macOS 为 `<state>/s/<session_id 后 12 位>.sock`（AF_UNIX，0600，路径 < 100 字节）；Windows 为命名管道 `\\.\pipe\agent-fleet-<state 目录哈希>-<session_id>`，DACL 只放行当前用户与 SYSTEM。（实测 Windows Server 2025 上 AF_UNIX 连接失败且套接字文件无法删除，因此 Windows 不使用 AF_UNIX。）每行一个 JSON：

```json
{"id":"…","op":"send","text":"…","turn_id":"turn_…"}
{"id":"…","op":"interrupt"}
{"id":"…","op":"approve","approval_id":"apv_…","decision":"approve"}
{"id":"…","op":"stop"}
{"id":"…","op":"status"}
```

响应：`{"id":"…","ok":true}` 或 `{"id":"…","ok":false,"error":"…"}`。指令执行结果以事件形式出现在 `events.jsonl`。

会话目录文件（runner 存活时由 runner 写，否则由 daemon 写；均为临时文件 + rename 的原子写）：

| 文件 | 内容 |
|---|---|
| `spec.json` | 静态规格：agent、workdir、生效自治档位（已按节点 policy 封顶）、`agent_options`；来自策略定义的智能体另带 `agent`（V0.8） |
| `meta.json` | `{session_id, pid, started_at, agent_kind, native_session_id, state, state_version, turn_in_flight}` |
| `turn.json` | 待执行回合 `{turn_id, text}`；runner 启动时读取并删除（启动、恢复、runner 不在时的追加指令都走它） |
| `events.jsonl` | 规范化事件；daemon 按 `tail.offset` 增量读取，事件 ID 由 `session_id + rseq` 确定性生成，崩溃后重放会被 Hub 去重 |
| `runner.log` | runner 的 stdout/stderr |

runner 空闲 30 分钟（`AGENT_FLEET_RUNNER_IDLE` 可调）后退出；下次 `session.send` 时 daemon 重新拉起，并通过原生会话 ID 恢复上下文。

## 4. 各 Agent 映射

| Agent | 回合调用 | 恢复 | 审批 | 观测 |
|---|---|---|---|---|
| Claude Code（**已实现，按 2.1.302 验证**） | `claude -p --output-format stream-json --verbose`，指令走 stdin；首回合用 `--session-id <预分配 uuid>` | `--resume <native_session_id>` | `full_auto` → `--permission-mode auto`（Claude 分类器仍会拦截明显危险的操作；沙箱节点可设 `full_auto_mode: bypassPermissions`）；`gated` → `--permission-mode manual`。两种档位都加 `--permission-prompts none`，被拒绝的工具调用计入回合摘要，绝不挂起等待。中断时杀整棵进程树（Unix 进程组、Windows `taskkill /T`）。节点 `policy.json` 的 `agent_options.claude_code` 可覆盖 `full_auto_mode` / `gated_mode` / `allowed_tools`。通过 host 权限协议实现的审批往返在 M2 | V0.3 已实现：只读扫描 `<CLAUDE_CONFIG_DIR 或 ~/.claude>/projects/*/*.jsonl`（7 天内活动、每个文件最多读前 256 KiB），取 `cwd` 与标题 |
| Codex（**V0.3 已实现，尚未在真实安装上验证**） | `codex exec --json --skip-git-repo-check … -`，指令走 stdin，原生会话 id 取 `thread.started.thread_id` | `codex exec … resume <thread_id> -` | `full_auto` → `--full-auto`；`gated` → `--sandbox read-only`（Codex exec 没有审批往返，gated 会话只能读与规划，写操作被拒并计入摘要）。`agent_options.codex` 可设 `gated_sandbox` / `model` / `profile` | 规划中：读 `~/.codex/sessions` |
| ACP 驱动（**V0.8 已实现**；内置 Gemini CLI `gemini --acp`、Qwen Code `qwen --acp`、OpenCode `opencode acp`、Goose `goose acp`。2026-12-22 实测：OpenCode 1.19.6 跑通任务、续接、受控审批（批准 / 拒绝）与用量；Gemini CLI 0.74.1 握手成功，未登录时如实报错；Qwen Code、Goose 未实测） | 每个会话一个智能体进程，由 runner 持有并跨回合复用；`initialize` 声明不提供文件系统和终端，`session/new`（`cwd` = 工作目录）后 `session/prompt`，消息片段合并后上报，工具调用与计划照常显示 | 进程仍在时直接续用；runner 重启后用 `session/load`（智能体声明 `loadSession` 才上报 `resume` 能力），回放的历史不再写进控制台 | `session/request_permission`：`gated` 经两段式审批（不挂起，智能体进程内等待），`full_auto` 按策略选 `allow_once`；中断发 `session/cancel`，10 秒不停则杀进程树。`agent_options.<kind>` 可设 `full_auto_mode` / `gated_mode`，会话支持该模式时调用 `session/set_mode`。**受控是否真的会先问，取决于智能体自己的权限设置**：定义里的 `gated_env` / `full_auto_env` 在启动智能体时按档位加入环境变量（OpenCode 默认不问，内置定义用 `OPENCODE_CONFIG_CONTENT` 把 edit / bash / webfetch 改为 ask；Goose 用 `GOOSE_MODE`）。受控会话里，改文件或执行命令却没有先请求许可时，对话里会出现一条警告 | 不支持 |
| pi（**V0.8 已实现**，原生驱动 `pi`，按 1.11.0 验证） | `pi --mode rpc`，一个会话一个进程、跨回合复用；`prompt` 后等 `agent_settled`；助手 `message_end` 给出最终文本、用量和错误（`stopReason: "error"` + `errorMessage`），`tool_execution_start/end` 显示为工具行 | 进程在时直接续用；runner 重启后 `--session <sessionId>`（取自 `get_state`） | 没有审批机制：只能全自动（受控派发被拒）；中断发 `clear_queue` + `abort`，15 秒不停则杀进程树。`agent_options.pi` 可设 `model` / `thinking`。登录状态取自 `pi --list-models`（无凭据时为 "No models available"） | 规划中：读 `~/.pi/agent/sessions` |
| 命令行模板（**V0.8 已实现**，驱动 `cli`；内置 Aider，按 0.86.2 验证） | 每回合跑一次，整段 stdout（去掉 ANSI 颜色）作为回复；提示词经参数、stdin 或文件（`{prompt_file}`，在会话状态目录里，避免 Windows 命令行长度上限）；占位符 `{prompt}` `{prompt_file}` `{workdir}` `{state_dir}` | 有 `resume` 参数时用它（Aider：`--restore-chat-history`，历史文件放在 `{state_dir}`）；否则把之前的对话记录放到下一次提示前面 | 只能全自动；中断杀进程树。`non_repo` 参数只在工作目录不在 git 仓库时追加（Aider：`--no-git`，避免它 `git init`）；`login_required` 正则匹配到输出时立即停止并报未登录（Aider 无 key 时会打开 OpenRouter 浏览器登录并等 5 分钟） | 不支持 |
| Zcode / DeepSeek Harness | 待调研其 headless/JSON 接口 | 视能力 | 视能力 | 视能力 |
| PTY 兜底 | 在伪终端（Unix pty / Windows ConPTY）中运行任意 CLI | 无 | 无（只能人工接管终端） | 无 |
| fake（测试用） | 进程内模拟：`sleep` / `fail` / `approve` 关键字驱动行为 | 是 | gated 下模拟审批 | 无；仅在 `AGENT_FLEET_FAKE=1` 时出现在节点清单中 |

Claude 的 stream-json 要点（解析测试见 `adapters/claude/claude_test.go`）：`system/init` 带 `session_id`；`assistant.message.content[]` 中的 `text` 和 `tool_use` 分别转成助手消息和工具消息，其中 `TodoWrite` 转成 `plan.update`；`user` 中的 `tool_result` 转成工具结果；最后一行 `result` 带 `is_error`、`result`、`usage`、`total_cost_usd`、`permission_denials`。**注意：`subtype` 为 `success` 时 `is_error` 仍可能为 true**（实测 OAuth 过期时就是如此），因此结果以 `is_error` 为准。

> Adapter 只使用公开 CLI 参数，不修改 Agent，不读取或转存其凭据文件；观测只读取会话记录用于展示。

## 5. 新增 Adapter 的检查清单

1. 实现接口，在包的 `init()` 中调用 `adapters.Register`，并在 `cmd/fleet-daemon` 中导入该包。
2. 如实声明 `Capabilities`。
3. 用录制的原生输出做解析单元测试（`testdata/*.jsonl`）。
4. 确认不在项目目录写文件、不泄露环境变量（仅透传 `env_allow`）。
