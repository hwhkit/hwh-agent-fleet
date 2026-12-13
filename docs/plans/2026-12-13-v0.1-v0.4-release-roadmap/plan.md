---
title: V0.1–V0.4 版本路线图与 dev / test / release 三段发版流程
category: plan
date: 2026-12-13
status: done
milestone: V0.1–V0.4
supersedes: plans/2026-12-13-m0.5-revision-and-roadmap/plan.md（排期部分；U-xx 问题清单仍以评审为准）
---

# V0.1–V0.4 版本路线图

> **状态：已完成。** 四个版本均已按 dev → test → release 发版：`v0.1.0`、`v0.2.0`、`v0.3.0`、`v0.4.0`（分支 `release/v0.1` … `release/v0.4`）。未在真机上验证的两项：Codex 适配器（参考机器未安装 Codex）、Claude 两段式审批的完整往返（参考机器 Claude 登录已过期，只确认了 MCP 握手）。

> **为什么重排**：原路线图按「M0.5 → M1 → M2 → M3」排期，但 M1 端到端闭环已先于 M0.5 落地（`a6486da`）。
> 本计划把剩余的评审项（[review.md](../../ideas/2026-12-13-m0-architecture-review/review.md) U-01~U-20）
> 与原 M2/M3 内容重新切成 **4 个可独立发版的次版本**。每个版本都要可部署、可验收，并带完整的 dev → test → release 记录。

## 1. 版本总览

| 版本 | 主题 | 覆盖评审项 | 一句话验收 |
|---|---|---|---|
| **V0.1** | 闭环收口与加固 | U-01、U-03、U-05、U-06、U-08(部分)、U-12、U-13、U-14(fsync) | 单 Hub + 多节点长期运行无卡死状态；GUI 不再在 URL 中携带长期令牌 |
| **V0.2** | 百台批量与安全治理 | U-11、U-15、U-18(基础) | 能对一个机器组预览后批量派发、一键急停；事件按保留期清理；Hub 可热备份 |
| **V0.3** | 异构 Agent 与可观测 | U-16、U-19(codex)、Git 摘要 | Codex 节点可派发；节点上已有的 Claude 会话能在 GUI 里被看到；会话卡片显示 Git 分支与改动摘要 |
| **V0.4** | 离线审批与部署运维 | U-04、部署模板、自启动 | `gated` 会话可在离线数小时后批准并自动续跑；三平台一键安装为用户态服务；VPS 有 Caddy 模板 |

终端接管（U-17）、Worktree 并行、灰度自更新与 Tauri 桌面端留到 V0.5+，不在本计划范围。

## 2. 发版流程：dev → test → release

每个次版本 `vX.Y` 都按三个阶段推进，每个阶段对应一个**推送到远端的 Tag**：

| 阶段 | Tag | 打 Tag 的条件 | 所在分支 |
|---|---|---|---|
| **dev** | `vX.Y.0-dev` | 本版本全部功能已实现，`go build` / `go vet` / 单元测试通过 | `feat/vX.Y` |
| **test** | `vX.Y.0-test` | 补齐本版本的 e2e 场景与回归测试，`go test ./...`（含 e2e）全绿，文档同步完成 | `feat/vX.Y` |
| **release** | `vX.Y.0` | 从 test 点切出 `release/vX.Y`，更新 CHANGELOG 与分支状态表 | `release/vX.Y` |

- 这三个 Tag 都符合 SemVer：`v0.1.0-dev < v0.1.0-test < v0.1.0`，Go 模块与发布脚本可以直接比较。
- 发现缺陷时，test 阶段可以追加 `vX.Y.0-test.2`；release 之后的修复走补丁 Tag `vX.Y.1`（流程见 [docs/README.md §二](../../README.md)）。
- **合入 `main`**：项目规则禁止直接推 `main`。每个 `feat/vX.Y` 在 release 后保留在远端，由维护者按顺序开 PR 合入 `main`（`feat/v0.1` → `feat/v0.2` → …，后一版本基于前一版本的 release 点，PR 可依次快进）。

## 3. V0.1 闭环收口与加固

- [x] **U-01 工具链**：`go.mod` 降到 `go 1.26`（全部依赖最高只要求 1.26）。
- [x] **U-03 GUI WebSocket 鉴权**：新增 `POST /v1/api/ws-ticket`，签发 60 秒一次性票据；`/v1/api/stream` 只接受 `?ticket=`，不再接受 `?token=`；校验 `Origin`。
- [x] **U-05 状态机缺口**：
  - daemon 启动对账：runner 已消失的 `stopping` 会话直接报 `stopped`；
  - `DaemonConnection` 状态机补 `dialing / handshaking / syncing → disconnected (shutdown)` 出边。
- [x] **U-06 进程树中断**：Unix 用进程组（`Setpgid` + `kill(-pgid)`），Windows 用 `taskkill /T /F`。
- [x] **U-08 协议补全**：审批 `note` 全链路透传到 runner；RPC 改为 `POST`；`session.start.turn_id` 写入协议表。
- [x] **U-12 追加指令互斥**：会话已有未完成回合（`pending/running`）时，Hub 拒绝新的 `session.send`（`409 turn_in_flight`），不再产生永远停在「等待节点认领」的回合。
- [x] **U-13 Claude 适配**：两种档位都加 `--permission-prompts none`，无人应答时不挂起；`full_auto` 保持 `auto`（带分类器保护），沙箱节点可用 `agent_options.claude_code.full_auto_mode = bypassPermissions` 切换；daemon 支持 `policy.extra_paths` 补齐后台服务的 `PATH`。
- [x] **U-14 原子写**：`WriteJSONAtomic` 写临时文件后 `fsync` 再重命名。

## 4. V0.2 百台批量与安全治理

- [x] **U-15 批量派发**：`POST /v1/api/dispatches/preview`（按目标组 / 机器组 / 节点 + 项目解析出目标节点，返回可执行、离线排队与被拒原因）、`POST /v1/api/dispatches`（一次创建多个会话，记录 `dispatch_id`）、`POST /v1/api/dispatches/{id}/stop`。
- [x] **急停**：`POST /v1/api/emergency-stop`，停止所有活跃会话并隔离新派发，直到解除。
- [x] **U-18 安全基础**：纳管接口按来源 IP 限流；daemon 侧 `env_deny` 黑名单（支持 `AWS_*`、`*_SECRET` 这类通配；默认只拦截 Hub 管理令牌，不拦截 Agent 自身登录所需的 `ANTHROPIC_API_KEY` 等）。
- [x] **U-11 数据治理**：`events` 按保留期清理（`-retain-days`）；`fleet-hub backup <file>` 用 `VACUUM INTO` 热备份。
- [x] GUI：批量派发弹窗先预览再确认；急停按钮。

## 5. V0.3 异构 Agent 与可观测

- [x] **Codex 适配器**：`codex exec --json`，Prompt 走 stdin，`resume` 续接，`full_auto` / `gated` 映射（解析器按文档格式实现并有单测；本机未安装 Codex，尚未做真机验证）。
- [x] **U-16 被动观测**：daemon 周期扫描 Claude 本地会话 JSONL（`~/.claude/projects/**`，按 mtime 增量），以 `node.observed` 上报；GUI 列出「本机已有会话」。只读，不接管。
- [x] **Git 摘要**：回合结束后 runner 采集 `branch / head / dirty 文件数 / ahead`，随 `turn.ended` 上报，GUI 卡片展示。

## 6. V0.4 离线审批与部署运维

- [x] **U-04 两段式审批**：Claude `gated` 回合遇到需要授权的工具时，通过本地权限钩子发起审批；热等待窗口内批准则当场继续；超窗后结束 Agent 进程、回合保持 `awaiting_approval`，用户之后批准时由 runner 用 `--resume` 自动续跑（Claude 已在真机上确认 MCP 握手，完整往返待有效登录后验证）。
- [x] **部署模板**：`deploy/hub/` 提供 Hub 的 systemd 单元（带沙箱加固）、Caddyfile 和每晚热备份定时器；节点侧的 systemd / launchd / 计划任务定义由 `fleet-daemon install` 生成（`--print` 可预览），不再单独维护模板文件。
- [x] **自启动安装**：`fleet-daemon install` / `uninstall`，按平台写用户态服务（不需要管理员权限）。
- [x] `fleet-hub version` / `fleet-daemon version` 输出构建时注入的版本号（`-ldflags -X`）。

## 7. 验收方式

每个版本的 `-test` Tag 必须满足：

1. `gofmt -l .` 无输出，`go vet ./...` 通过，`go test ./...`（含 e2e）全绿；
2. 本版本新增行为在 `e2e/e2e_test.go` 中有对应场景；
3. `go run ./cmd/fsmdoc` 无漂移；
4. 本计划对应小节已勾选，`docs/README.md` 分支状态表已更新。
