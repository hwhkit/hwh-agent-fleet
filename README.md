# agent-fleet

分布式多 Agent 控制塔：在一台控制端上管理几十到上百台机器上的 Claude Code / Codex / Zcode / DeepSeek Harness 等 AI Coding Agent。在 GUI 里下达指令后就可以关机离开：离线的节点上线后会自动认领并执行，下次打开 GUI 时增量同步进度。

```text
GUI (内嵌 Web) ──HTTPS/WSS──▶ fleet-hub (公网 VPS) ◀──出站 WSS── fleet-daemon × N ──▶ runner ──▶ Agent CLI
```

## 文档与分支管理（先读 `docs/README.md`）

文档按 **想法（`ideas/`）/ 计划（`plans/`）/ 设计（`designs/`）** 三分类 + `YYYY-MM-DD-<topic>` 日期前缀管理；分支采用 **`main` + 短期工作分支（`<type>/<topic>`）+ 次版本发布分支（`release/v<major>.<minor>`）**，完整规范、当前分支状态与实时生效索引见 **[docs/README.md](docs/README.md)**。

当前生效的核心设计文档（M0 基线，已随 M1 实现原地修订）：

| 文档 | 内容 |
|---|---|
| [docs/README.md](docs/README.md) | 文档管理规范、分支与发版流程（`release/vX.Y`）、分支现状与总索引 |
| [architecture.md](docs/designs/2026-12-13-m0-baseline-architecture/architecture.md) | 组件、关键决策（ADR）、流程、最小侵入规则、安全模型、里程碑 |
| [data-model.md](docs/designs/2026-12-13-m0-baseline-architecture/data-model.md) | 五层组织、实体、ID 规范、自治档位覆盖链、节点 policy |
| [protocol.md](docs/designs/2026-12-13-m0-baseline-architecture/protocol.md) | 信封、握手、可靠指令/事件流、消息目录、GUI API、同步、纳管 |
| [state-machines.md](docs/designs/2026-12-13-m0-baseline-architecture/state-machines.md) | 7 个状态机（从代码生成） |
| [adapters.md](docs/designs/2026-12-13-m0-baseline-architecture/adapters.md) | Adapter 接口、runner 本地协议、各 Agent 的参数映射 |

历史评审与修订案（均已落地、留档备查）见 [docs/README.md](docs/README.md) 的索引。

**唯一真相是 [proto/](proto/)**：协议类型、枚举和状态机表都定义在这里，文档里的状态机图由 `go run ./cmd/fsmdoc` 自动更新到最新日期设计目录。

## 安装（下载发布包）

每个版本都在 [GitHub Releases](https://github.com/hwhkit/hwh-agent-fleet/releases) 发布六个平台的压缩包（含 `fleet-hub`、`fleet-daemon` 和部署文件）与 `SHA256SUMS`。一行命令安装最新正式版（会先校验 SHA256）：

```sh
curl -fsSL https://raw.githubusercontent.com/hwhkit/hwh-agent-fleet/main/deploy/install.sh | sh      # Linux / macOS
```

```powershell
irm https://raw.githubusercontent.com/hwhkit/hwh-agent-fleet/main/deploy/install.ps1 | iex         # Windows
```

指定版本：`VERSION=v0.6.0`（PowerShell 里 `$env:VERSION="v0.6.0"`）。装好后按 [deploy/README.md](deploy/README.md) 部署服务端、纳管控制端。

## 快速开始（从源码单机试用）

需要 Go 1.26+（见 go.mod）。

```sh
go build -o bin/ ./cmd/fleet-hub ./cmd/fleet-daemon

# 1. 创建控制台账号，再启动 Hub（会内嵌并提供 Web 控制台）
bin/fleet-hub user -db fleet-hub.db -name admin        # 交互输入密码（或用环境变量 FLEET_PASSWORD）
bin/fleet-hub -listen :8080 -public-url http://localhost:8080

# 2. 浏览器打开 http://localhost:8080，用账号密码登录
#    在「节点与配置 → 纳管新机器」生成一次性令牌，然后在目标机器上执行：
fleet-daemon enroll --hub http://localhost:8080 --token <令牌>
fleet-daemon run                 # 前台运行；或 fleet-daemon install 安装为开机（登录）自启的用户态服务

# 3. 在「节点与配置 → 项目」中登记项目及其在节点上的路径，然后点击「派发任务」
```

- 节点要先登录 Agent CLI（例如在 `claude` 里执行 `/login`）；agent-fleet 不接管任何 Agent 的凭据。
- 想不依赖真实 Agent 体验完整流程：以 `AGENT_FLEET_FAKE=1 fleet-daemon run` 启动，派发时选择 “Fake（测试）”。
- 需要在同一台机器上跑多个节点时，用 `AGENT_FLEET_HOME=<目录>` 给每个节点隔离配置和状态目录。
- 节点本地的硬限制（允许的项目根目录、Agent、最高自治档位、并发数、`extra_paths`、`env_deny`）写在 `policy.json` 中，见 [data-model.md §5](docs/designs/2026-12-13-m0-baseline-architecture/data-model.md)。
- 想在控制台里看到节点上已有的 Claude 会话及其对话内容：`fleet-daemon run --observe`（只读）。
- 公网部署（HTTPS、systemd + Caddy、每晚备份、Windows 一键安装、三平台自启动）见 [deploy/README.md](deploy/README.md)；版本历史见 [CHANGELOG.md](CHANGELOG.md)。

## 目录

```text
proto/      协议、实体、状态机（唯一真相）
hub/        中心控制面：store（SQLite）、节点网关、GUI API、变更流
daemon/     节点守护：连接状态机、发件箱/收件箱、会话管理、runner、ipc
adapters/   Agent 适配器：claude、codex、fake（测试）；两段式审批 Gate；进程树管理
gui/        内嵌 Web 控制台（零依赖 HTML + ES 模块）
e2e/        端到端测试（真实 Hub + daemon + 独立 runner 进程）
cmd/        fleet-hub / fleet-daemon / fsmdoc
deploy/     Hub 的 systemd / Caddy / 备份模板、Windows 安装脚本、一行安装脚本 install.sh / install.ps1
Makefile    构建、检查、打包与发版命令（make help）
.github/    CI（Linux + Windows 全量测试、打包）与打 Tag 自动发布 GitHub Release
docs/       文档体系（ideas / plans / designs 按日期目录管理，见 docs/README.md）
```

## 开发

常用命令都在 Makefile 里（`make help` 列出全部；Windows 用 Git Bash + GNU make）：

```sh
make check                       # gofmt 检查 + go vet + go test ./...（提交前必跑，CI 同样执行）
make build                       # 本机构建到 bin/
make fsmdoc                      # 修改 proto/states.go 后同步最新日期目录的 state-machines.md
make dist                        # 六平台交叉编译（无 CGO 静态二进制），打包到 dist/ 并生成 SHA256SUMS
make release VERSION=v0.6.0      # 打 Tag 并推送；GitHub Actions 构建并发布 GitHub Release
go run ./cmd/fleet-daemon doctor # 查看本机路径与探测到的 Agent
```

## 状态

按 [V0.1–V0.4 路线图](docs/plans/2026-12-13-v0.1-v0.4-release-roadmap/plan.md) 发版，每个版本依次打 `-dev`、`-test`、正式三个 Tag：

| 版本 | 内容 |
|---|---|
| M0 / M1 | 标准基线；纳管、可靠指令/事件流、脱离 daemon 运行的 runner、Claude Code 适配器、Web 控制台 |
| v0.1.0 | 闭环加固：WebSocket 一次性票据、追加指令互斥、进程树中断、`stopping` 对账、`fsync` 原子写 |
| v0.2.0 | 百台运维：派发预览与整批停止、急停、纳管限流、`env_deny`、事件保留期清理、热备份 |
| v0.3.0 | 异构与可观测：Codex 适配器、被动观测本机 Claude 会话、回合后 Git 摘要 |
| v0.4.0 | 离线审批与部署：两段式审批（超时挂起、批准后自动续跑）、`fleet-daemon install`、Hub 部署模板、带版本号的交叉编译 |
| v0.5.0 | 开箱交付：控制台账号密码登录、Hub 内置 HTTPS（可自签）、观测会话同步完整对话内容、Windows Hub 一键安装 |
| v0.6.0 | 加固与发布：SCRAM-SHA-256 登录（密码不出浏览器）、网络与资源问题全面整改、Makefile、GitHub Release 自动发布与一行安装；控制台三栏重做（本地缓存、按机器切换、Codex 式对话、快速新建任务） |
| v0.7.0 | 操作者体验：机器总览与「需要处理」、按项目管理与合并、目标进度与批次重试、多次使用的纳管令牌与健康提醒、归档、全文搜索与键盘操作 |

| v0.8.0 | 多智能体接入与远程环境：开放的智能体登记与能力上报、ACP 通用驱动（Gemini CLI / Qwen Code / OpenCode / Goose）、pi 与命令行模板驱动（Aider）、配置档与项目 / 目标说明、登录向导与远程终端、凭据下发、上下文交接、文件面板 |

后续（V0.9+）：Worktree 并行、灰度自更新、Tauri 桌面端。
