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

待评审的修订案：[M0.5 设计修订](docs/designs/2026-12-13-m0.5-design-updates/design-updates.md)、[M0 架构评审](docs/ideas/2026-12-13-m0-architecture-review/review.md)、[路线图](docs/plans/2026-12-13-m0.5-revision-and-roadmap/plan.md)。

**唯一真相是 [proto/](proto/)**：协议类型、枚举和状态机表都定义在这里，文档里的状态机图由 `go run ./cmd/fsmdoc` 自动更新到最新日期设计目录。

## 快速开始（单机试用）

需要 Go 1.26+（见 go.mod）。

```sh
go build -o bin/ ./cmd/fleet-hub ./cmd/fleet-daemon

# 1. 启动 Hub（会内嵌并提供 Web 控制台）
bin/fleet-hub -listen :8080 -public-url http://localhost:8080 -admin-token <自定义令牌>

# 2. 浏览器打开 http://localhost:8080，用令牌登录
#    在「节点与配置 → 纳管新机器」生成一次性令牌，然后在目标机器上执行：
fleet-daemon enroll --hub http://localhost:8080 --token <令牌>
fleet-daemon run

# 3. 在「节点与配置 → 项目」中登记项目及其在节点上的路径，然后点击「派发任务」
```

- 节点要先登录 Agent CLI（例如在 `claude` 里执行 `/login`）；agent-fleet 不接管任何 Agent 的凭据。
- 想不依赖真实 Agent 体验完整流程：以 `AGENT_FLEET_FAKE=1 fleet-daemon run` 启动，派发时选择 “Fake（测试）”。
- 需要在同一台机器上跑多个节点时，用 `AGENT_FLEET_HOME=<目录>` 给每个节点隔离配置和状态目录。
- 节点本地的硬限制（允许的项目根目录、Agent、最高自治档位、并发数）写在 `policy.json` 中，见 [data-model.md §5](docs/designs/2026-12-13-m0-baseline-architecture/data-model.md)。

## 目录

```text
proto/      协议、实体、状态机（唯一真相）
hub/        中心控制面：store（SQLite）、节点网关、GUI API、变更流
daemon/     节点守护：连接状态机、发件箱/收件箱、会话管理、runner、ipc
adapters/   Agent 适配器：claude（已实现）、fake（测试）
gui/        内嵌 Web 控制台（零依赖 HTML + ES 模块）
e2e/        端到端测试（真实 Hub + daemon + 独立 runner 进程）
cmd/        fleet-hub / fleet-daemon / fsmdoc
deploy/     部署模板（规划中）
docs/       文档体系（ideas / plans / designs 按日期目录管理，见 docs/README.md）
```

## 开发

```sh
go test ./...                    # 单元测试 + 状态机文档一致性 + 端到端
go run ./cmd/fsmdoc              # 修改 proto/states.go 后同步最新日期目录的 state-machines.md
go run ./cmd/fleet-daemon doctor # 查看本机路径与探测到的 Agent
```

交叉编译（无 CGO，单文件静态二进制）：

```sh
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/fleet-daemon
GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 go build ./cmd/fleet-daemon
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/fleet-daemon
```

## 状态

- **M0 标准基线**：已完成。
- **M1 端到端闭环**：已完成。包括纳管、连接状态机、可靠指令/事件流（离线排队、断线续传、幂等）、脱离 daemon 运行的 runner（daemon 重启不会中断任务，崩溃后可识别为 lost 并恢复）、Claude Code 适配器、Web 控制台。
- **下一步 M2**：Codex 与 PTY 兜底适配器、被动观测本地已有会话、Claude 审批往返（host 权限协议）、Git 摘要与 RPC（diff）、部署模板与用户态自启动。
