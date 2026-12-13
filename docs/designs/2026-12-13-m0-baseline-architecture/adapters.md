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
daemon ──(AF_UNIX ctl.sock: JSON 行指令)──▶ runner ──▶ Adapter.RunTurn ──▶ Agent CLI 进程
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
```

`Capabilities`：`Resume`、`Interrupt`、`Approvals(none|native)`、`StructuredOutput`、`PlanUpdates`、`Usage`、`Observe`、`Interactive(PTY)`。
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
| Agent 发问 / 需要人工输入 | `running → awaiting_input` |
| `turn.completed{success\|interrupted}` | `running → idle` |
| `turn.completed{error}` | `running → failed` |

## 3. Runner 控制协议（ctl.sock）

AF_UNIX 流套接字（Windows 10 1803+ 原生支持），每行一个 JSON：

```json
{"id":"…","op":"send","text":"…","turn_id":"turn_…"}
{"id":"…","op":"interrupt"}
{"id":"…","op":"approve","approval_id":"apv_…","decision":"approve"}
{"id":"…","op":"stop"}
{"id":"…","op":"status"}
```

响应：`{"id":"…","ok":true}` 或 `{"id":"…","ok":false,"error":"…"}`。指令执行结果以事件形式出现在 `events.jsonl`。

套接字路径必须 < 100 字节（macOS 限制 104）：使用 `<state>/s/<session_id 后 12 位>.sock`。

`meta.json`：`{session_id, pid, started_at, agent_kind, native_session_id, state, turn_in_flight}`，runner 每次状态变化原子写入（写临时文件 + rename）。

## 4. 各 Agent 映射（v1 计划，以实际 CLI 版本验证为准）

| Agent | 回合调用 | 恢复 | 审批 | 观测 |
|---|---|---|---|---|
| Claude Code | `claude -p --output-format stream-json --verbose` + 指令 | `--resume <native_session_id>` | `full_auto`: `--permission-mode acceptEdits` + policy 允许的工具；`gated`: `--permission-prompt-tool`，由 runner 提供的本地 MCP 工具把请求转为 `approval.requested` | 读 `~/.claude/projects/*/*.jsonl` |
| Codex | `codex exec --json` | `codex exec resume <id>` | 由 sandbox/approval 参数映射 | 读 `~/.codex/sessions` |
| Zcode / DeepSeek Harness | 待调研其 headless/JSON 接口 | 视能力 | 视能力 | 视能力 |
| PTY 兜底 | 在伪终端（Unix pty / Windows ConPTY）中运行任意 CLI | 无 | 无（只能人工接管终端） | 无 |

> Adapter 只使用公开 CLI 参数，不修改 Agent，不读取或转存其凭据文件；观测只读取会话记录用于展示。

## 5. 新增 Adapter 的检查清单

1. 实现接口并在 `adapters/registry.go` 注册。
2. 如实声明 `Capabilities`。
3. 用录制的原生输出做解析单元测试（`testdata/*.jsonl`）。
4. 确认不在项目目录写文件、不泄露环境变量（仅透传 `env_allow`）。
