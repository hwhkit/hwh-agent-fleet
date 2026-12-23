---
title: V0.8 设计：多智能体接入与远程环境管理
category: design
date: 2026-12-22
status: active
milestone: V0.8
---

# V0.8 设计：多智能体接入与远程环境管理

> **状态：已实现，已发版 `v0.8.0`**（`release/v0.8`，基于 `feat/v0.8-secrets-handoff`）。协议部分已同步进 [protocol.md](../2026-12-13-m0-baseline-architecture/protocol.md)；推迟项见 §10 各轮说明。
> **关联**：[Adapter 契约](../2026-12-13-m0-baseline-architecture/adapters.md)、[总体架构 §安全模型](../2026-12-13-m0-baseline-architecture/architecture.md)、[多机多仓库操作者体验评审](../../ideas/2026-12-13-fleet-operator-ux-review/review.md)。

## 一、背景与目标

V0.7 之后，操作者提出两个诉求：

1. **把更多智能体工具接进来**：pi，以及 Gemini CLI、OpenCode、Goose、Aider 等开源 harness，和现有的 Claude Code、Codex 一样，在同一个控制台里派发、跟进、审批。
2. **在桌面端直接配置远端的智能体环境**：不想为每台机器远程登录上去装软件、登录、改配置。理想状态是机器只执行一次接入命令，之后的事都在控制台里做。

现状的两个短板：

- **接入成本高**：每个智能体一个手写 Adapter（Claude、Codex 两个加起来约 2000 行）。照这个写法接十几个工具，开发和维护都不可持续。
- **环境不可见、不可管**：v0.7.1 之前，Claude Code 未登录时控制台照样显示可用，任务派出去才失败。登录、模型、MCP、全局指令等都只能到那台机器上手工配置。

**目标**

- 一个通用驱动覆盖大部分工具，新增一个工具以"写配置 + 跑兼容性测试"为主，不再以写代码为主。
- 智能体环境分层管理：配置在 Hub 上编辑一次，套用到一组机器；凭据有安全的下发途径；需要手工处理时，控制台里有远程终端兜底。
- 不放松默认安全边界：凡是越过现有约束的能力，都由节点本地策略逐台显式开启。

**非目标**

- 不修改任何智能体本身，也不替换它们的会话格式。
- 不做跨机器复制原生会话文件。跨机器、跨智能体延续靠"交接"（§7.3）。
- 不做通用的配置管理系统（Ansible 一类）。只管"让智能体跑起来"所需的那部分环境。

## 二、设计原则（沿用并细化现有约束）

| 原则 | 来源 | 本设计中的含义 |
|---|---|---|
| daemon 不监听端口 | CLAUDE.md | 远程终端、登录向导都走 daemon 已有的出站 WebSocket |
| daemon 只写 `daemon.Paths` | CLAUDE.md | 配置档写在 daemon 自己的目录，启动时以参数注入；不改用户自己的智能体配置 |
| daemon 不读智能体凭据 | CLAUDE.md | 登录状态取自智能体 CLI 自己的状态命令（v0.7.1 起）；凭据由智能体自己写，daemon 不读 |
| Hub 不能让节点执行任意命令 | 新增 | Hub 只能按名称引用"内置目录"里的智能体；自定义命令行只能写在节点本地策略里 |
| 高风险能力默认关闭 | 新增 | 凭据下发、远程终端、文件编辑三项，都要节点 `policy.json` 逐台开启 |
| 不使用 CGO | CLAUDE.md | PTY：Unix 用纯 Go 实现，Windows 用 ConPTY（`golang.org/x/sys/windows`） |

## 三、总体结构

```mermaid
flowchart LR
  subgraph Desktop["桌面端 / 浏览器控制台"]
    UI["对话 · 总览 · 机器环境页 · 配置档 · 远程终端"]
  end
  subgraph Hub
    CAT["智能体目录（随版本发布）"]
    PROF["配置档 + 分配"]
    SEC["凭据库（加密）"]
    API["GUI API / 同步"]
  end
  subgraph Node["受控机器"]
    D["daemon<br/>本机策略白名单"]
    R["runner"]
    subgraph Drivers["驱动"]
      N["原生：Claude / Codex / pi"]
      A["ACP 通用驱动"]
      C["命令行模板驱动"]
    end
    AG["智能体进程"]
  end
  UI <--> API
  API <--> D
  D --> R --> Drivers --> AG
  CAT -. 按名称引用 .-> D
  PROF -. 随任务下发 .-> D
  SEC -. 仅在线拉取，不落盘 .-> R
```

## 四、智能体接入：三档驱动

### 4.1 驱动模型

现有 `Adapter` 接口（`adapters/adapter.go`）不变。新增"驱动"这一层：同一个驱动可以按不同的**智能体定义**实例化成多个 Adapter。

```go
// 智能体定义（内置目录或节点本地策略）
type AgentSpec struct {
    Kind     proto.AgentKind   // 开放字符串，如 "pi"、"gemini_cli"、"opencode"
    Name     string            // 显示名
    Driver   string            // "native" | "acp" | "cli"
    Command  string            // 可执行文件名（在 PATH/ExtraPaths 中查找）
    Args     []string          // 固定参数，如 ACP 模式开关
    Version  []string          // 读版本的参数，如 ["--version"]
    Status   []string          // 可选：登录状态命令
    Login    []string          // 可选：登录命令（§5.3 登录向导）
    CLI      *CLITemplate      // 仅 cli 驱动
    MaxAutonomy proto.Autonomy // 工具本身不支持审批时为 full_auto
}
```

- `AgentKind` 本来就是字符串。Hub 不再按固定枚举校验，只校验格式（小写字母、数字、下划线）。
- 节点启动时按"内置目录 ∩ 本机已安装 ∩ `allowed_agents`"生成 Adapter，加上本地策略里的自定义定义，逐个 `Register`。

### 4.2 第一档：ACP 通用驱动

ACP（Agent Client Protocol）是编辑器和智能体之间的开放协议：在标准输入输出上跑 JSON-RPC。它与本系统的回合模型基本一一对应：

| ACP | 本系统 | 说明 |
|---|---|---|
| `initialize` | `Detect` / 能力上报 | 从返回的 agentCapabilities 推出能力，如能否 `loadSession` |
| `session/new` | 首回合 | 返回的 sessionId 记为 `native_session_id` |
| `session/load` | 续接（`--resume`） | 工具声明支持时才开放"继续对话" |
| `session/prompt` | 执行一回合 | 回合结束原因映射到 `TurnOutcome` |
| `session/update` | `session.message` / 工具调用 / `plan.update` | 消息片段在 runner 内合并后再上报，避免事件过碎 |
| `session/request_permission` | 审批（`approval.requested`） | gated：转给控制台审批；full_auto：按节点策略自动允许 |
| `session/cancel` | 中断 | |
| `fs/*`、`terminal/*`（客户端能力） | 不提供 | 握手时声明不支持，让工具自己读写文件、跑命令，保持最小侵入 |

- **进程模型**：每个会话一个工具进程，由 runner 持有（与现有 runner 生命周期一致）；空闲超时后退出，下次回合用 `session/load` 恢复。
- **版本**：ACP 仍在演进。驱动只依赖核心方法，未知的 `session/update` 类型记日志后忽略，不让回合失败。

### 4.3 第二档：原生驱动

用于功能比 ACP 更全、或者没有 ACP 的重点工具：

- **Claude Code、Codex**：保留现有 Adapter。审批转发、观测本机会话、用量统计都比走 ACP 完整。
- **pi**：优先用它的 RPC 模式（JSON 命令走标准输入输出），会话文件是 JSONL，可以实现本机会话观测。pi 没有权限确认机制，所以 `MaxAutonomy = full_auto`：
  - 派发时如果指定"受控"，Hub 直接拒绝并说明原因，不悄悄降级。
  - 控制台在选中 pi 时禁用"受控"选项。
  - pi 的参数、RPC 命令和会话路径以实测版本为准，写进兼容性测试（§10 第 3 轮）。

### 4.4 第三档：命令行模板驱动

用于只有"一次性执行"模式的工具，例如 Aider：

```json
{
  "kind": "aider", "driver": "cli", "command": "aider",
  "cli": {
    "first":  ["--yes-always", "--message", "{prompt}"],
    "resume": null,
    "prompt_via": "arg",
    "output": "text"
  },
  "max_autonomy": "full_auto"
}
```

- 输出按纯文本处理：整段作为助手回复，没有工具调用、计划和用量。
- 没有续接时，追加指令会新开一次执行，并把上一回合的摘要放进提示（与 §7.3 的交接包同一套格式）。
- 纯终端交互（TUI）的工具不在这一档，等远程终端（§5.4）。

### 4.5 候选工具与接入方式（待实测）

| 工具 | 建议驱动 | 审批 | 续接 | 本机会话观测 | 备注 |
|---|---|---|---|---|---|
| Claude Code | 原生（已有） | ✓ | ✓ | ✓ | 已按 2.1.302 验证 |
| Codex | 原生（已有） | 视版本 | ✓ | ✓ | |
| pi（`pi --mode rpc`） | 原生（RPC 模式） | ✗ | ✓（`--session <id>`） | 可做 | 只允许全自动；1.11.0 实测握手、会话、未登录报错 |
| Gemini CLI（`gemini --acp`） | ACP | 待实测 | ✓（loadSession） | 后续 | 0.74.1 握手通过；未登录时任务失败并写明原因 |
| OpenCode（`opencode acp`） | ACP | ✓（需 `gated_env`） | ✓ | 后续 | 1.19.6 实测：任务、续接、批准 / 拒绝、用量 |
| Goose（`goose acp`，文档未确认） | ACP | 待实测 | 待实测 | 后续 | |
| Qwen Code（`qwen --acp`）等 | ACP | 待实测 | 待实测 | — | |
| Aider | 命令行模板 | ✗ | ✓（`--restore-chat-history`，历史存在会话状态目录） | — | 0.86.2 实测：不改项目（非 git 目录加 `--no-git`），无 key 时立即报未登录 |

表中"待实测"的列，由兼容性测试（§10 第 5 轮）自动填写，并在控制台展示为能力矩阵。

### 4.6 能力上报

`AgentInstall` 新增可选字段（老 Hub 忽略，老 daemon 不发，兼容）：

```go
type AgentInstall struct {
    Kind     AgentKind `json:"kind"`
    Version  string    `json:"version"`
    Path     string    `json:"path"`
    LoggedIn *bool     `json:"logged_in,omitempty"`   // V0.7.1
    Name     string    `json:"name,omitempty"`        // V0.8 显示名
    Driver   string    `json:"driver,omitempty"`      // native | acp | cli
    Caps     []string  `json:"caps,omitempty"`        // resume, interrupt, approvals, plan, usage, observe
    MaxAutonomy Autonomy `json:"max_autonomy,omitempty"`
    Profile  string    `json:"profile,omitempty"`     // 当前生效的配置档 id@版本（§5.2）
}
```

控制台据此显示或隐藏操作：不支持中断的不显示"中断"，不支持续接的把"继续对话"换成"带上下文重开"。

## 五、远程环境管理

### 5.1 环境分层

| 层 | 内容 | 真相在哪里 | 桌面端管理方式 |
|---|---|---|---|
| 安装 | 程序与版本 | 机器 | 能力矩阵与版本漂移提醒（已有）；安装 / 升级经远程终端或安装模板 |
| 凭据 | 订阅登录、API Key | 机器上由智能体自己保存，或 Hub 凭据库 | 登录向导、凭据下发（§5.3） |
| 配置 | 模型、权限模式、MCP、技能 / 插件、全局指令、环境变量 | Hub 配置档 | 编辑一次，按机器组 / 项目套用（§5.2） |
| 项目上下文 | 仓库里的 `AGENTS.md` / `CLAUDE.md`；Hub 项目说明与目标说明 | 仓库 + Hub | 项目页、目标页编辑（§7.1） |
| 会话上下文 | 对话历史 | 机器上的原生会话文件 | 续接、交接、归档（§7.2–7.3） |

### 5.2 配置档（Agent Profile）

**数据模型**（Hub，新增表；凡是 GUI 可见的变更，都在同一事务写 `changes`）：

```
agent_profiles(id, name, agent_kind, version, body JSON, created_at, updated_at, archived)
profile_assignments(profile_id, scope, scope_id)   -- scope: default | machine_group | project | goal_group
```

`body` 的字段与驱动无关，由驱动负责翻译：

```json
{
  "model": "claude-opus-5-5",
  "permission_mode": { "full_auto": "auto", "gated": "manual" },
  "isolate_user_config": false,
  "instructions": "所有提交使用 Conventional Commits……",
  "mcp_servers": { "issues": { "command": "issues-mcp", "args": [] } },
  "plugins": [],
  "env": { "HTTP_PROXY": "http://proxy:3128" },
  "secrets": ["ANTHROPIC_API_KEY"]
}
```

**生效优先级**：会话 › 目标组 › 项目 › 机器组 › 默认，与自治档位的覆盖链一致。冲突的键以更具体的一层为准；`instructions` 按层拼接。

**下发与落地**

1. Hub 在生成 `session.start` / `session.send` 时，把各层合并成**生效配置档**：`profile: {sources[], sha256, body}`，直接放在命令体里（能力 `cmd.profile`，老 daemon 不发）。
2. daemon 按本地 `env_deny` 去掉不允许的环境变量后交给 runner；runner 记下本回合用的版本，与上一回合不同就在对话里写一行"配置档：A v1 → A v2"。

> **实现时的调整（第 4 轮）**：原设计是命令只带 `{id, version, sha256}`、daemon 经节点发起的 RPC `profile.get` 拉取并缓存。但节点发起的 RPC 通道还不存在，而配置档不含凭据、体积小（上限 64 KiB），直接随命令下发更简单：没有缓存失效和"离线拉不到"的失败路径，"改版本后下一回合生效"天然成立。凭据仍按 §5.3 走 `secret.fetch`，不进命令。
3. 驱动把配置档翻译成启动参数，**不修改用户自己的智能体配置**：

| 配置项 | Claude Code | Codex | ACP 工具 | 命令行模板 |
|---|---|---|---|---|
| 模型 | `--model` | `-m`（已有选项） | 暂不支持（ACP 没有统一方式） | 模板变量 `{model}`；pi 用 `--model` |
| 权限模式 | `--permission-mode`（已有） | 已有映射 | 驱动内处理 `request_permission` | — |
| 全局指令 | `--append-system-prompt` | 首条提示前缀 | 首条提示前缀 | 提示前缀 |
| MCP | `--mcp-config <文件>`（隔离时加 `--strict-mcp-config`） | `-c mcp_servers…`（待实测） | `session/new` 的 mcpServers | — |
| 插件 / 技能 | `--plugin-dir` | — | — | — |
| 其他设置 | `--settings <文件>`；隔离时 `--setting-sources project,local` | `-c key=value` | — | — |
| 环境变量 | 进程环境（仍受 `env_deny` 约束） | 同左 | 同左 | 同左 |

上表 Claude Code 的参数已按本机 2.1.302 的 `claude --help` 核对；其余以兼容性测试为准。

- `isolate_user_config: true` 时，忽略机器上用户自己的全局配置，只用配置档。适合专用构建机，保证 30 台机器行为一致。
- 配置档变更不影响正在进行的回合，从下一回合生效；对话里显示"配置档 v3 → v4"。

### 5.3 凭据

**三种方式，按场景选**

| 方式 | 适用 | 流程 | 风险控制 |
|---|---|---|---|
| A. 机器本地登录 | 少量机器、个人订阅 | 远程登录向导（下文），凭据由智能体自己保存在机器上 | daemon 不读凭据；登录状态靠状态命令 |
| B. Hub 凭据库下发 | 多台机器用同一组 API Key | 桌面端填一次，按配置档的 `secrets` 名称下发 | 见下文"下发规则" |
| C. 长期令牌 | 订阅用户批量接入 | 在桌面端执行 `claude setup-token` 生成令牌，存为凭据 B 下发（`CLAUDE_CODE_OAUTH_TOKEN`） | 使用前确认订阅条款是否允许多台机器自动化共用；规模大时改用 API Key |

> **实现时的调整（第 6 轮）**：`secret.fetch` 由 daemon 发起（runner 与 daemon 之间没有反向通道），值经 runner 的进程环境变量（新 runner，启动即清除）或内存中的控制请求（在跑的 runner）交给 runner，都不落盘；节点的 `env_deny` 不作用于显式下发的凭据。端到端测试用一个唯一值扫描 Hub 与节点写下的全部文件、日志、事件和同步流，确认值不出现。

**凭据库与下发规则（方式 B / C）**

- Hub 用独立的密钥文件（`<hub 数据目录>/secrets.key`，不在数据库里）加密保存，数据库只存密文。GUI 只能写、不能读回明文，只显示"已设置 · 最后更新时间 · 适用范围"。
- **凭据不进可靠流**：指令会被双方持久化（Hub 的 `commands` 表、节点的收件箱文件），所以命令体里只放凭据名称。回合开始时，runner 经 daemon 发起在线请求 `secret.fetch{session_id, names}`。Hub 核对"这台机器 + 这个会话的配置档确实引用了这些名称"后才返回；拿到的值只放进智能体进程的环境变量，不写磁盘，也不进日志和事件。
- 节点 `policy.json` 必须有 `"accept_secrets": true`，否则 Hub 不下发，任务失败并提示原因。
- 凭据只在节点在线时可用。离线排队的任务等上线后才拉取。
- 每次下发写审计日志（哪个凭据、给了哪台机器的哪个会话），不记录值。

> **实现时的调整（第 5 轮）**：登录向导做成终端的一种（`term.open{kind: login}`，能力 `term.login`），不另设 `agent.login` 命令和 `LoginMachine`：两者都是"在 PTY 里跑一个程序、实时转发"，合并后只有一套流控、审计和关闭逻辑；登录是否成功看退出码，随后 daemon 立即重新探测登录状态。登录向导默认允许（节点 `allow_agent_login` 可关），只能运行智能体定义里的登录命令；打开前同样需要二次验证；不录制（输出含登录链接）。

**远程登录向导（方式 A）**

1. 机器页的智能体条目显示"未登录 · 登录"（v0.7.1 已能识别未登录）。
2. 点"登录"后，Hub 下发新命令 `agent.login{agent_kind}`（新能力 `cmd.agent_login`）。daemon 在 PTY 里执行该智能体定义的 `Login` 命令，例如 `claude auth login`。
3. 终端输出实时转给控制台，以一个小终端窗口显示，用户能看到登录链接和提示。用户在**自己的浏览器**里完成登录，需要粘贴验证码时直接在小窗口里输入。
4. 命令退出后，daemon 立即重新探测；状态变为"已登录"，窗口自动关闭。
5. 超时（默认 10 分钟）自动结束；整个过程写审计日志。

> 登录命令具体如何提示链接、是否支持粘贴验证码，因工具和版本而异，作为兼容性测试的一项逐个记录。

### 5.4 远程终端与文件

兜底能力：在控制台里直接操作那台机器，用来装软件、排查环境、手动改配置。

**远程终端**

- 复用协议里已预留的能力 `term.attach` 和节点策略里已有的 `allow_terminal`（默认 `false`）。
- 传输：走 daemon 已有的出站连接，新增 `term.open / term.data / term.resize / term.close` 消息。数据分块（单帧低于 1 MiB），带窗口流控，防止大量输出阻塞控制流。
- PTY：Unix 用纯 Go 实现，Windows 用 ConPTY，不引入 CGO。
- 以 daemon 的运行用户身份执行。**终端无法限制到某个目录**，文档和界面都如实说明：开了终端，就等于这台机器上这个用户的全部权限。
- **二次验证**：打开终端前，必须在 5 分钟内重新完成一次 SCRAM 登录。
- **审计**：会话开始 / 结束写审计日志；可选录制（asciicast 格式，存 Hub，按保留期清理）。
- 同一台机器同时只允许一个操作者的终端；空闲 15 分钟断开。

**文件面板**

- 已有 `fs.list`。新增 `fs.read`、`fs.write` 两个 RPC，用于在控制台里查看、编辑配置文件和项目说明文件。
- 范围限定：`allowed_project_roots` 加上智能体的配置目录（由智能体定义声明）。超出范围一律拒绝。
- 由节点策略 `allow_file_edit` 开启（默认 `false`）。这是对"daemon 只写自己的目录"这条规则的**显式例外**，实现时同步修改 CLAUDE.md 和架构文档的安全模型。

## 六、控制台交互

- **机器页新增"环境"标签**：每个智能体一行，显示版本、驱动、能力、登录状态、生效的配置档，以及操作按钮"登录 / 重新探测 / 打开终端"。按钮是否显示，取决于这台机器的策略是否允许。
- **配置档页**：列表、编辑（表单加 JSON 视图）、版本历史与回滚、套用范围，以及"会影响哪些机器"预览。
- **凭据页**：只写不读；显示引用它的配置档和适用机器。
- **新建任务**：智能体选择器按所选机器列出可用智能体，显示能力和"未登录"；不支持"受控"的智能体自动锁定为全自动并说明原因。
- **能力矩阵**：总览里新增一张"智能体 × 能力"表，数据来自兼容性测试和机器上报。

## 七、上下文管理

### 7.1 项目级与目标级说明

- 仓库里的 `AGENTS.md` / `CLAUDE.md` 随代码版本走，由智能体自己读取，系统不干预。
- Hub 的项目、目标新增可选的 `instructions` 字段。派发时与配置档的 `instructions` 按"默认 → 机器组 → 项目 → 目标"拼接，通过 §5.2 的注入方式交给智能体。这样所有智能体拿到同一份背景说明。

### 7.2 会话续接

保持现状：会话固定在执行它的机器上，追加指令用原生续接。不支持续接的驱动（命令行模板），每次带上一回合的摘要重开。

### 7.3 交接（换机器、换智能体）

新增 `POST /v1/api/sessions/{id}/handoff {node_id?, agent_kind?, instruction}`：

1. Hub 生成**交接包**：原始指令、各回合摘要、最近 N 条对话（总长度有上限）、最后一次 Git 摘要（分支、HEAD、改动文件），以及来源会话链接。
2. 在目标机器 / 智能体上新建会话，交接包作为首条提示的前缀（带明确分隔标记）。新会话与原会话互相关联，并归入同一目标。
3. 原生会话文件不复制：格式不通用，而且可能含敏感内容。

### 7.4 并行隔离

同一仓库并行多个任务时使用已有的 `workdir_mode = worktree`（工作树放在 daemon 数据目录下）。配置档可以设置项目默认的 workdir_mode。

## 八、协议与存储变更汇总

| 类别 | 变更 | 兼容方式 |
|---|---|---|
| 字段 | `AgentInstall.name/driver/caps/max_autonomy/profile` | 可选字段 |
| 字段 | `SessionStartBody.profile` / `SessionSendBody.profile`（生效配置档，第 4 轮）、`secret_names[]` | 可选字段，能力 `cmd.profile` 开启 |
| 命令 | `agent.login` | 新能力 `cmd.agent_login` |
| 消息 | `term.open/data/resize/close` | 已预留能力 `term.attach` |
| RPC | `secret.fetch`（节点发起）、`fs.read`、`fs.write`（`profile.get` 已取消，见 §5.2） | 新能力 `rpc.secret`、`rpc.fs_edit` |
| API | 配置档 CRUD 与分配、凭据（只写）、`/sessions/{id}/handoff`、`/nodes/{id}/terminal`（WS）、`/nodes/{id}/login` | 新接口 |
| 存储 | `agent_profiles`、`profile_assignments`、`secrets`（密文）、`projects.instructions`、`goal_groups.instructions`、`terminal_recordings` | 增量迁移 |
| 节点策略 | `agents[]`（自定义定义）、`accept_secrets`、`allow_file_edit`；`allow_terminal` 已有 | 缺省即关闭 |
| 状态机 | 新增 `TerminalMachine`（opening → open → closed）、`LoginMachine`（running → succeeded / failed / timed_out） | 改 `proto/states.go` 后运行 `go run ./cmd/fsmdoc` |

所有新消息都靠能力协商开启，不升 `ProtocolVersion`。

## 九、安全模型调整

| 约束 | 现状 | V0.8 | 默认 |
|---|---|---|---|
| Hub 能让节点执行什么 | 只能启动已检测到的智能体 | 不变：内置目录按名称引用；自定义命令只能在本地策略里写 | — |
| daemon 读凭据 | 禁止 | 不变；登录状态靠状态命令 | — |
| 凭据经过 Hub | 无 | 可选（方式 B / C），不进可靠流，不落节点磁盘 | 关闭（`accept_secrets`） |
| daemon 写项目目录 | 禁止 | 文件面板是显式例外，限定范围 | 关闭（`allow_file_edit`） |
| 远程终端 | 预留未实现 | 实现，二次验证 + 审计 + 单人 + 空闲断开 | 关闭（`allow_terminal`） |
| 审计 | 操作者动作、审批 | 增加凭据下发、终端、登录、配置档变更 | 始终开启 |

**威胁模型重点**：Hub 被攻破时，攻击者能做到的事情上限，由各节点本地策略决定。三项高风险能力全部关闭的节点，与 V0.7 的风险面相同。

## 十、迭代计划

每轮一个小分支，依次叠加；每轮结束时 `gofmt` / `go vet` / `go test ./...` 全绿，e2e 补对应场景，并在浏览器里验证。

| 轮次 | 分支 | 内容 | 验收 |
|---|---|---|---|
| 1 ✅ | `feat/v0.8-agent-registry` | 驱动层与智能体定义、开放 `AgentKind`、`AgentInstall` 新字段、控制台按能力显隐、`MaxAutonomy` 拒绝 | 假智能体声明"不支持审批"时，派发"受控"被拒且原因清楚；能力矩阵显示正确 |
| 2 ✅ | `feat/v0.8-acp-driver` | ACP 通用驱动（新建、续接、提示、更新、审批、取消），e2e 加一个假 ACP 智能体 | 假 ACP 智能体跑通审批往返与中断；用 Gemini CLI、OpenCode 实测一轮 |
| 3 ✅（真实模型调用待有 key 后验证） | `feat/v0.8-pi-and-cli` | pi 原生驱动（RPC 模式）、命令行模板驱动 | pi 全自动任务跑通并能续接（若支持）；Aider 模板任务跑通 |
| 4 ✅ | `feat/v0.8-profiles` | 配置档模型、分配、随命令下发、Claude / Codex / ACP / pi / 命令行注入、控制台配置档页、项目 / 目标说明 | 一份配置档套用到机器组后，两台机器上的 Claude 用同一模型和 MCP；改版本后下一回合生效 |
| 5 ✅（文件面板 `fs.read/fs.write` 与逐工具兼容性测试顺延） | `feat/v0.8-login-terminal` | PTY（Unix / ConPTY）、登录向导、远程终端、二次验证、审计、兼容性测试与能力矩阵 | 在控制台完成一台机器的 `claude auth login`；终端未开启的机器上，按钮不出现且 API 拒绝 |
| 6 ✅（worktree 并行隔离 §7.4 仍未实现，顺延） | `feat/v0.8-secrets-handoff` | 凭据库、`secret.fetch`、文件面板、交接 | API Key 不出现在任何磁盘文件、日志或事件中（测试扫描）；交接到另一台机器后新会话带有摘要 |

第 1–3 轮解决"接得进来"，第 4–6 轮解决"管得起来"。第 3 轮后可以先发 `v0.8.0-dev` 给少量机器试用。

## 十一、风险与待验证

- **ACP 仍在演进**：各工具实现程度不一。驱动只依赖核心方法，兼容性测试按工具和版本记录结果；版本不兼容时，在能力矩阵里标红，不静默失败。
- **pi 的 RPC 模式**：命令格式和会话路径要按当前版本实测，并锁定兼容的版本范围。
- **订阅条款**：多台机器共用一个订阅（方式 C）是否允许，需要使用者自行确认；文档和界面里给出提示。
- **Windows ConPTY**：需要 Windows 10 1809 及以上；更早的系统不提供终端和登录向导，按钮不显示。
- **凭据泄露面**：智能体进程能看到环境变量，它执行的命令也能看到。这是"交给智能体使用"的固有代价，需要在凭据页说明；建议为舰队单独申请、可随时吊销的 Key。
- **配置档与用户配置混用**：不隔离时，两者合并后的行为可能出乎意料。控制台在对话里显示生效的配置档版本，便于排查。

## 十二、待拍板

> 2026-12-22：按下列推荐值开工（第 1 轮起）。

1. **首批接入的工具**：建议 pi、Gemini CLI、OpenCode、Aider（分别覆盖原生、ACP、命令行三档）。
2. **默认策略**：建议配置档默认可用；凭据下发、远程终端、文件编辑默认关闭，逐台开启。
3. **凭据是否经过 Hub**：建议允许（方式 B / C），但必须由节点 `accept_secrets` 开启；只接受方式 A 也能用，只是登录要逐台完成。
4. **终端录制**：建议默认开启录制并保留 30 天；如果担心录制里出现敏感内容，可以改为只记开始 / 结束时间。
