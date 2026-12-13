---
title: M0.5 修订收口计划与 M1–M3 分阶段实施路线图
category: plan
date: 2026-12-13
status: superseded
superseded_by: "plans/2026-12-13-v0.1-v0.4-release-roadmap/plan.md"
milestone: M0.5
---

# M0.5 收口计划与 M1–M3 实施路线图

> **依据来源**：
> - 评审与问题清单：[`ideas/2026-12-13-m0-architecture-review/review.md`](../../ideas/2026-12-13-m0-architecture-review/review.md)
> - 详细设计修订案：[`designs/2026-12-13-m0.5-design-updates/design-updates.md`](../../designs/2026-12-13-m0.5-design-updates/design-updates.md)
>
> **排期原则**：不在进入 M1 前陷入过度文档化——先用半天集中收口 **8 项 P0 阻塞点（M0.5）**，确保协议、状态机、跨平台路径与工具链全部无硬伤，其余 P1/P2 项按 M1/M2/M3 里程碑自然挂载落地。

---

## 1. 阶段总览

| 阶段 | 目标 | 包含修订项 | 核心验收里程碑 |
|---|---|---|---|
| **M0.5 标准收口** | 消除全部 P0 死锁/漂移/工具链阻塞，对齐代码与设计 | `U-01` ~ `U-08` | 本地 `go test ./...` 绿灯；`fsmdoc` 零漂移；P0 协议/状态机/路径/Schema 全部定稿 |
| **M1 端到端闭环** | 跑通「纳管 → 离线派发 → Claude 执行 → 增量同步 → 最小 GUI」 | `U-09` ~ `U-15`、`U-18`(基础)、`U-20` | 2 台以上真实节点（含断网重连）可完成派发、增量拉齐与离屏摘要展示 |
| **M2 异构与审批** | 补齐 Codex/PTY 适配、被动观测与两段式离线异步审批 | `U-04`(实现)、`U-16`、`U-18`(进阶)、`U-19` | `gated` 审批支持热批与离线 12 小时后 `--resume` 续跑；支持多 Agent 与 `adopt` |
| **M3 百台运维与桌面端** | 终端接管、灰度自更新、Worktree 并行与 Tauri 桌面端 | `U-17`、`U-19`(worktree)、Tauri 封装 | 百台级压测稳定；支持 `xterm.js` 终端接管、灰度自更新回滚与 Tauri 托盘通知 |

---

## 2. M0.5 快速收口任务清单（进入 M1 前必做）

预计耗时：半天内完成，按顺序执行：

- [ ] **T-01（U-01）对齐 Go 工具链版本**：将 `go.mod` 与 `README.md` 调整为稳定 Go 版本（如 `go 1.26`），确保 `GOTOOLCHAIN=local go test ./...` 与 `go vet ./...` 一次通过。
- [ ] **T-02（U-02 / U-03 / U-08）修补协议与 `proto/node.go` / `proto/api.go`**：
  - 写入 `outbox.dropped` 区间推进规则（防 `eseq` 空洞死锁）；
  - 确立 GUI WS 鉴权机制（`HttpOnly Cookie + Origin` / `POST /v1/api/ws-ticket`）；
  - 补齐 `session.start.turn_id`、`ProjectRef.DefaultBranch/BaseRef`、`approval.note` 全链路（含 `runner.ControlRequest`、`adapters.Control`）、`ErrExpired`、`ErrCapacityExceeded`；
  - 统一 `last_cseq` 为“已持久化接收序号”并明确 `inbox.json` 启动重放规则；
  - 对齐 `hub/server.go` 与协议路由表（RPC 改 `POST`）。
- [ ] **T-03（U-04 / U-05）修补状态机并重新生成文档**：
  - `proto/states.go` 补全 `DaemonConnection` 的 `dialing/handshaking/syncing → disconnected (shutdown)` 出边；
  - `proto/states.go` 补全 `Session` 的 `idle → stopped (observed vanished)` 及 `stopping` 失联对账规则；
  - 固化两段式 `gated` 审批规范（`Approval.suspended` 字段不破坏原状态机）；
  - 运行 `go run ./cmd/fsmdoc` 自动更新最新 `state-machines.md` 并通过 `TestStateMachineDocsInSync`。
- [ ] **T-04（U-06 / U-07）固化跨平台路径与子进程契约**：
  - 统一 `daemon/paths.go` 与文档中的控制通道路径（macOS 迁至 `/tmp/agent-fleet-<uid>/`，Windows 规划 Named Pipe/SDDL）；
  - 修正 `adapters/claude/claude.go` 骨架，规定 Prompt 一律走 `stdin`，补充 Unix `-pgid` / Windows Job Object 中断契约。
- [ ] **T-05（U-08 / U-10）补齐初始 SQLite Schema**：
  - `hub/store/schema.sql` 增补 `goal_groups.default_instruction_template`、`sessions.git_summary`、`sessions.plan`、`approvals.note/suspended/expires_at`、`sync_meta` 表、`projects.vcs_remote` 部分唯一索引。
- [ ] **T-06 文档状态收口**：将合入后的基线设计更新至 `docs/designs/` 对应日期目录，更新 `docs/README.md` 索引，将本计划 M0.5 勾选完成。

---

## 3. M1 端到端闭环实施计划

### 3.1 后端与节点（Hub + Daemon + Claude）
- [ ] **Store 实现（U-09 / U-11）**：实现 `hub/store` SQLite WAL 读写分离连接池（1 writer + N `mode=ro` readers）；所有实体写操作同事务写 `changes`；高频 `resources`/心跳走内存与 `metrics`，绝不落 `changes`；实现 `sync_meta.min_retained_seq` 与 `410 cursor_expired`。
- [ ] **纳管与连接（U-14 / U-18）**：实现 `fleet-hub init-token`、`POST /v1/enroll`（带限流）、Ed25519 挑战握手、`ConnFSM` 重连退避、跨平台 `fsync` 原子写 `writeFileAtomic`。
- [ ] **可靠指令/事件流（U-02 / U-12）**：实现 `cseq` / `eseq` 序号流、`noop` 补洞、持久化 `inbox.json` 启动重放与本地 `outbox` 分段 JSONL；实现同 Session 并发 `session.send` 互斥校验与 `Policy.MaxConcurrent` 槽位排队。
- [ ] **Runner 与 Claude Adapter（U-06 / U-13）**：实现脱离式 `runner`（Windows `CREATE_BREAKAWAY_FROM_JOB` 降级、防 PID 复用校验）；实现后台服务 Login Shell `PATH` 探测 + `policy.extra_paths`；实现 `claude -p --output-format stream-json`（`stdin` 传 Prompt、进程树干净中断、单条 64 KiB 截断、区分 `full_auto` 权限策略）。
- [ ] **百台批量 API（U-15）**：实现 `POST /v1/api/dispatches/preview`、`POST /v1/api/dispatches`、`POST /v1/api/dispatches/{id}/stop`、`POST /v1/api/ws-ticket`。

### 3.2 最小控制台 GUI（U-20）
- [ ] 建立 `gui/`（React + TS + Vite）与 `tygo` 自动生成 `gui/src/proto/` 管线（含 CI 漂移检查）。
- [ ] 实现 IndexedDB 本地缓存 + `sync?after=` → `410` 无感切 `snapshot` → `WSS /v1/api/stream?ticket=` 增量引擎。
- [ ] 实现三栏核心界面：左侧五层树（含微标计数与多维筛选）+ 中栏注意力收件箱（顶部带 **离屏归来摘要 Catch-up Digest**）+ 右侧详情抽屉（结构化进度、回合日志、Git 摘要、追加指令）。
- [ ] 实现带 `preview` 二次确认的批量派发弹窗。

### 3.3 M1 验收标准
1. 在 VPS 启动单二进制 `fleet-hub`（Caddy TLS），用一键命令纳管至少 2 台机器（含 macOS/Linux 或 Windows）。
2. 节点离线时在 GUI 预览并派发任务 → 关掉 GUI → 节点开机上线自动认领执行 Claude 回合 → 重新打开 GUI 秒级增量同步并看到离屏汇总与完整结果。
3. 回合运行期间手动重启 `fleet-daemon`，Claude 任务不中断且事件零丢失。

---

## 4. M2 异构、观测与离线异步审批计划

- [ ] **两段式 `gated` 审批（U-04）**：实现 Claude `--permission-prompt-tool` 本地 MCP 桥接、热等待窗口（默认 300s）、超窗自动挂起回合与用户数小时后批准自动 `--resume` 续跑；补齐批量审批与批量已读 API。
- [ ] **被动观测与 `adopt`（U-16）**：实现 Claude/Codex 原生 JSONL 按 `mtime` 增量发现；实现 `idle` 校验防双写冲突与 `session.adopt` / `session.resume` 增强载荷。
- [ ] **异构适配器扩展（U-19）**：实现 `codex`（`codex exec --json -`）与 `pty` 兜底（Unix pty / Windows ConPTY），调研接入 `zcode` / `deepseek_harness`。
- [ ] **安全与数据治理（U-11 / U-18）**：落地 `env_allow` 策略封顶与 `env_deny` 黑名单、正则脱敏钩子、`events`/`changes` 定期清理与 `fleet-hub backup` 热备份。

---

## 5. M3 百台运维、终端接管与桌面端计划

- [ ] **实时终端接管（U-17）**：实现 `term.*` 全链路、`WSS /v1/api/sessions/{id}/terminal`、单写多读接管锁、`policy.allow_terminal` 校验、`xterm.js` 集成与审计记录。
- [ ] **外部 Worktree 并行与保护（U-19）**：实现 `<data>/worktrees/<project>/<session>` 自动建分支并行开发、脏目录防误删保护与显式 `worktree.prune`。
- [ ] **百台灰度自更新与密钥轮换（U-18）**：实现离线发布密钥签名校验、`DaemonUpgrade` 试用期自动回滚、分批灰度下发与 `node.rotate_key` 双公钥轮换、重复纳管指纹去重。
- [ ] **Tauri v2 桌面端套壳**：复现全套 Web SPA，新增系统托盘未读角标、`Waiting` 审批原生系统弹窗通知与全局快捷键。
