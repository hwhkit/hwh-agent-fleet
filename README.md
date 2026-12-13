# agent-fleet

分布式多 Agent 控制塔：一台控制端管理几十～上百台机器上的 Claude Code / Codex / Zcode / DeepSeek Harness 等 AI Coding Agent。GUI 下达指令后可以关机离开，离线节点上线后自动认领执行，重新打开 GUI 时增量同步进度。

```text
GUI (Web/Tauri) ──HTTPS/WSS──▶ Hub (公网 VPS) ◀──出站 WSS── fleet-daemon × N ──▶ runner ──▶ Agent CLI
```

## 文档与分支管理（先读 `docs/README.md`）

文档按 **想法（`ideas/`）/ 计划（`plans/`）/ 设计（`designs/`）** 三分类 + `YYYY-MM-DD-<topic>` 日期前缀管理；分支采用 **`main` + 短期工作分支（`<type>/<topic>`）+ 次版本发布分支（`release/v<major>.<minor>`）**，完整规范、当前分支状态与实时生效索引见 **[docs/README.md](docs/README.md)**。

当前生效的核心设计文档（M0 基线）：

| 文档 | 内容 |
|---|---|
| [docs/README.md](docs/README.md) | 文档管理规范、分支与发版流程（`release/vX.Y`）、分支现状与总索引 |
| [architecture.md](docs/designs/2026-12-13-m0-baseline-architecture/architecture.md) | 组件、关键决策（ADR）、流程、最小侵入规则、安全模型、里程碑 |
| [data-model.md](docs/designs/2026-12-13-m0-baseline-architecture/data-model.md) | 五层组织、实体、ID 规范、自治档位覆盖链 |
| [protocol.md](docs/designs/2026-12-13-m0-baseline-architecture/protocol.md) | 信封、握手、可靠指令/事件流、消息目录、GUI API、同步、纳管 |
| [state-machines.md](docs/designs/2026-12-13-m0-baseline-architecture/state-machines.md) | Session / Command / Approval / NodeAdmin / Connection / EnrollToken / Upgrade 状态机（从代码生成） |
| [adapters.md](docs/designs/2026-12-13-m0-baseline-architecture/adapters.md) | Adapter 接口、runner 本地协议、各 Agent 映射 |

**唯一真相是 [proto/](proto/)**：协议类型、枚举和状态机表都定义在这里，文档里的状态机图由 `go run ./cmd/fsmdoc` 自动更新到最新日期设计目录。

## 目录

```text
proto/      协议、实体、状态机（唯一真相）
hub/        中心控制面（store 接口 + SQLite schema、HTTP 路由表）
daemon/     节点守护（路径、身份、policy、连接状态机、runner 契约）
adapters/   Agent 适配器接口 + claude
cmd/        fleet-hub / fleet-daemon / fsmdoc
gui/        Web 控制台（M1）
deploy/     部署模板（M1）
docs/       文档体系（ideas / plans / designs 按日期目录管理，见 docs/README.md）
```

## 开发

需要 Go 1.27+（见 go.mod）。

```sh
go test ./...                          # 含状态机文档一致性检查
go run ./cmd/fsmdoc                    # 修改 proto/states.go 后同步最新日期目录的 state-machines.md
go run ./cmd/fleet-daemon doctor       # 查看本机路径与探测到的 Agent
go run ./cmd/fleet-hub -listen :8080   # 启动 Hub 骨架（API 目前返回 not implemented）
```

交叉编译（无 CGO，单文件静态二进制）：

```sh
GOOS=linux  GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/fleet-daemon
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build ./cmd/fleet-daemon
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/fleet-daemon
```

## 状态

**M0 标准基线**：文档、`proto` 包与测试、各组件骨架已就绪。下一步 M1：纳管、连接与可靠流、Claude Code 适配器、最小 GUI。
