# `docs/` 文档与分支管理规范（总索引）

本文件是仓库的统一管理手册，包含两套轻量规则：
1. **文档管理**：采用 **「三分类 + 日期前缀目录 + 状态元数据」**，沉淀从 **想法 → 设计 → 计划 → 落地演进** 的完整脉络。
2. **分支与版本管理**：面向 **单人主力开发 + 多 AI 协作 + 按次版本灰度发版**，采用 `main` + 短期工作分支 + `release/v<major>.<minor>` 三类分支模型。

---

## 一、文档管理规范

### 1. 目录分类规范（三大类）

`docs/` 根目录下**仅允许存在本说明文件 `README.md` 以及以下三个一级分类目录**，禁止在 `docs/` 根目录直接散落未分类文件：

| 一级目录 | 中文分类 | 收录范围（判断标准） | 典型文档 |
|---|---|---|---|
| `docs/ideas/` | **想法与探索** | 未拍板的灵感、需求背景、架构评审意见、技术对比讨论、痛点剖析、竞品调研 | `vision.md`、`review.md`、`rfc-*.md` |
| `docs/plans/` | **计划与路线图** | 阶段里程碑排期、迭代实施方案、任务拆解 Checklist、验收标准、发布/迁移计划 | `plan.md`、`roadmap.md`、`checklist.md` |
| `docs/designs/` | **设计与架构** | 拍板或待合入的正式架构设计、ADR、数据模型、通信协议、状态机、适配器契约、UI 交互规格 | `architecture.md`、`protocol.md`、`data-model.md`、`state-machines.md`、`adapters.md`、`gui.md` |

> **一句话分界线**：
> - 回答 **“为什么做 / 有什么问题 / 怎么权衡”** → `ideas/`
> - 回答 **“系统长什么样 / 接口与状态怎么定义”** → `designs/`
> - 回答 **“分几步做 / 谁先谁后 / 怎么验收”** → `plans/`

### 2. 日期前缀与命名规范

每个分类目录下的**每一个子文件夹都必须带有 `YYYY-MM-DD-` 时间前缀**，代表这一天产出了什么想法、什么计划或什么架构/设计：

```text
docs/
├── README.md                                            # 本文件：文档与分支管理规范 + 当前生效总索引
├── ideas/
│   └── YYYY-MM-DD-<kebab-slug>/
│       └── <doc>.md
├── plans/
│   └── YYYY-MM-DD-<kebab-slug>/
│       └── <doc>.md
└── designs/
    └── YYYY-MM-DD-<kebab-slug>/
        └── <doc>.md
```

**命名约定**：
1. **日期格式**：`YYYY-MM-DD`（统一采用本地日期 `Asia/Shanghai`，按字典序排序即按时间正序）。
2. **主题 Slug**：小写英文 + 数字 + 连字符（kebab-case），简洁概括当天核心主题，例如 `2026-12-13-m0-baseline-architecture`。
3. **同日多主题**：同一天若围绕同一里程碑/主题产出多篇文档（如 M0 五份基线设计），放在同一个日期文件夹内；若同一天出现相互独立的主题（如基线设计与评审修订），各自建立独立的日期前缀文件夹。
4. **文件名**：文件夹内使用清晰语义名（`architecture.md`、`protocol.md`、`plan.md`、`review.md` 等），避免重复拼接日期。

### 3. 文档生命周期与 Frontmatter 规范

#### 3.1 生命周期流转

```mermaid
flowchart LR
  I["ideas/<br/>想法 / 评审<br/>(draft → review)"] -->|拍板收敛| D["designs/<br/>架构 / 规格设计<br/>(draft → review → active)"]
  D -->|拆解排期| P["plans/<br/>执行计划 / 路线图<br/>(active → done)"]
  P -->|代码落地| C["proto/ · hub/ · daemon/ · gui/"]
  D -->|后续大版本演进| S["旧设计标为 superseded<br/>新建当天日期设计目录"]
```

#### 3.2 标准 YAML Frontmatter（每篇文档顶部必填）

```yaml
---
title: 文档标题
category: idea | plan | design
date: YYYY-MM-DD
status: draft | review | active | done | superseded | archived
milestone: M0 | M0.5 | M1 | M2 | M3
supersedes: ""      # 可选：替代了哪份旧文档（相对 docs/ 路径）
superseded_by: ""   # 可选：被哪份新文档替代（相对 docs/ 路径）
---
```

**状态含义**：
- `draft`：起草中，尚未评审。
- `review`：已完成初稿，等待确认/评审拍板。
- `active`：当前正在生效的标准设计或执行中的计划。
- `done`：已全部完成验收的计划（主要用于 `plans/`）。
- `superseded`：已被后续新日期目录中的文档替代（保留历史追溯，不再修改正文）。
- `archived`：历史想法/讨论已采纳或放弃，封存备查。

### 4. 演进与日常维护规则

1. **何时原地改 vs 何时新建日期目录**：
   - **原地修订**：同一里程碑内的勘误、措辞微调、补充少量字段说明 → 直接修改当前 `active` 目录下的对应文件。
   - **新建日期目录**：跨天开启的新主题、阶段性评审、新里程碑计划、或涉及协议/架构较大演进的修订案 → 必须新建 `YYYY-MM-DD-<topic>/` 目录；一旦新设计定案生效，将旧设计 Frontmatter 的 `status` 改为 `superseded` 并填写 `superseded_by`，禁止静默覆写历史快照。
2. **代码与文档单一真相约束**：
   - 协议、实体与状态机的唯一代码真相始终在 `proto/`。
   - `go run ./cmd/fsmdoc` 与 `TestStateMachineDocsInSync` 会按日期前缀自动定位 `docs/designs/` 下**最新日期目录中的 `state-machines.md`**（也支持显式传参指定路径），保证代码与最新状态机设计零漂移。
3. **提交流程检查清单（人 & AI 协作者通用）**：
   - [ ] 新文档已放入正确分类（`ideas/`、`plans/` 或 `designs/`）且位于 `YYYY-MM-DD-<topic>/` 目录内。
   - [ ] 文档顶部已填写标准 YAML Frontmatter。
   - [ ] 已同步更新本文件（`docs/README.md`）下方的 **「当前生效总索引」** 与 **「时间线归档」**。
   - [ ] 若修改了 `proto/states.go`，已执行 `go run ./cmd/fsmdoc`。

---

## 二、分支与版本管理规范（单人 + AI 协作轻量流程）

不引入多余的 `develop` 分支，全仓仅维护 **3 类分支**，既保持极简心智负担，又为每个发版周期提供独立的 `release/v<major>.<minor>` 稳定线。

### 1. 分支模型

| 分支类型 | 命名规范 | 生命周期 | 职责与硬性约束 |
|---|---|---|---|
| **主干分支** | `main` | 永久 | 唯一集成主干，始终保持**可编译、测试通过**；**不直接 push**，所有改动通过工作分支合入（单人自审 PR / Squash Merge）。 |
| **工作分支** | `<type>/<topic>` | 短期（合完即删） | 日常开发、修复、文档整理与 AI 并行任务的隔离分支。<br/>固定前缀：`feat/`、`fix/`、`docs/`、`refactor/`、`chore/`。<br/>例：`docs/m0-architecture-review`、`feat/m1-hub-store`。 |
| **版本分支** | `release/v<major>.<minor>` | 按次版本保留 | **每个次版本对应一条分支**（如 `release/v0.1`、`release/v0.2`、`release/v1.0`），从 `main` 切出；冻结新特性，仅接收稳定性修复与补丁，并在此打正式 Tag（`v0.1.0`、`v0.1.1`…）用于构建 Hub / Daemon 发布包。 |

### 2. 三条标准工作流

```mermaid
flowchart LR
  M["main (始终可构建)"] -->|1. 日常开发 / AI 任务| W["feat/xxx · fix/xxx · docs/xxx"]
  W -->|测试通过 → PR 合入并删分支| M
  M -->|2. 里程碑验收通过| R["release/v0.1"]
  R -->|打正式版本 Tag| T0["v0.1.0"]
  M -->|3. 线上 Hotfix: 先修 main| F["fix/urgent-bug"]
  F -->|合入 main 后 cherry-pick| R
  R -->|打补丁 Tag| T1["v0.1.1"]
```

#### 流程 A：日常开发 / 文档 / AI 协作
```sh
git checkout main && git pull --ff-only
git checkout -b feat/m1-hub-store       # 多 AI 并行时各自建独立工作分支，互不覆盖
# ... 编码 / 写文档 / 运行 gofmt, go vet, go test ...
git push -u origin feat/m1-hub-store    # 创建 PR → 自审合入 main → 删除工作分支
```

#### 流程 B：里程碑发版（切 `release/vX.Y` 分支）
```sh
git checkout main && git pull --ff-only
git checkout -b release/v0.1            # 冻结 v0.1 范围；main 立即继续开发 v0.2
git push -u origin release/v0.1
git tag -a v0.1.0 -m "release v0.1.0 (M1)"
git push origin v0.1.0                  # 触发 Hub / Daemon 构建与灰度发布
```

#### 流程 C：已发布版本打补丁（Hotfix）
> **硬性原则：永远先修 `main`，再 `cherry-pick` 到 `release/vX.Y`**，杜绝旧版修复在下一版本丢失。

```sh
# 1. 在 fix/* 分支修复并合入 main，拿到 commit SHA
# 2. 切到对应 release 分支同步补丁并打补丁 Tag
git checkout release/v0.1 && git pull --ff-only
git cherry-pick <fix-commit-sha>
git tag -a v0.1.1 -m "release v0.1.1"
git push origin release/v0.1 v0.1.1
```

### 3. 里程碑与版本分支映射

| 里程碑 | 对应 Release 分支 | Tag 规范 | 说明 |
|---|---|---|---|
| **M0 / M0.5** | 不建 release（留在 `main`） | 可选 `v0.0.1-m0.5` | 标准基线与协议收口阶段 |
| **M1（端到端闭环）** | `release/v0.1` | `v0.1.0`, `v0.1.1`… | 首个可部署到 VPS 与受控机的闭环版本 |
| **M2（异构 + 离线审批）** | `release/v0.2` | `v0.2.0`, `v0.2.1`… | Codex / PTY 适配 + 两段式离线异步审批 |
| **M3（百台运维 + 桌面端）** | `release/v0.3` / `release/v1.0` | `v0.3.0` / `v1.0.0`… | 终端接管、Worktree、灰度自更新、Tauri 桌面端 |

### 3.1 版本三段式 Tag：dev → test → release（V0.1 起执行）

| 阶段 | Tag | 打 Tag 的条件 | 所在分支 |
|---|---|---|---|
| dev | `vX.Y.0-dev` | 本版本功能全部实现，构建 / vet / 单测通过 | `feat/vX.Y` |
| test | `vX.Y.0-test` | 补齐 e2e 与回归测试，`go test ./...` 全绿，文档同步 | `feat/vX.Y` |
| release | `vX.Y.0` | 从 test 点切出 `release/vX.Y`，写 CHANGELOG、更新分支状态表 | `release/vX.Y` |

三个 Tag 按 SemVer 排序：`v0.1.0-dev < v0.1.0-test < v0.1.0`。下一版本的 `feat/vX.(Y+1)` 从上一版本的 release 点切出；因为禁止直接推 `main`，各 `feat/vX.Y` 由维护者按版本顺序开 PR 合入 `main`。详见 [V0.1–V0.4 路线图](plans/2026-12-13-v0.1-v0.4-release-roadmap/plan.md)。

### 4. 提交信息、分支清理与文档联动

1. **Commit 前缀**：统一使用 Conventional Commits（`feat:`、`fix:`、`docs:`、`refactor:`、`chore:`），方便切 `release` 时直接生成变更记录。
2. **分支与文档联动**：每次切出 `release/vX.Y` 时，将 `docs/plans/` 对应里程碑计划标为 `done`，并在下表登记该 `release` 分支与对应设计基线。
3. **分支生命周期清理**：
   - 工作分支（`feat/*`、`fix/*`、`docs/*`）合入 `main` 后立即删除；
   - `release/vX.Y` 仅长期保留「当前线上运行版本 + 上一个版本」用于紧急补丁或回滚，更早的历史版本保留 Tag 后可删除分支。

### 5. 当前分支状态表（Branch Inventory）

| 分支 | 类型 | 状态 | 基准 / 关联里程碑 | 说明 |
|---|---|---|---|---|
| `main` | 主干 | `active` | V0.8 | 与最新正式版一致；各版本按顺序快进合入 |
| `docs/merge-architecture-review` | 工作分支 | `merged` | M0.5 | 评审分支与 M1 的合并结果；已随 v0.4.0 进入 `main` |
| `feat/v0.1` | 工作分支 | `released` | V0.1 | V0.1 开发线：`v0.1.0-dev` → `v0.1.0-test` |
| `release/v0.1` | 版本分支 | `maintained` | V0.1 | 正式版 `v0.1.0`；只收补丁 |
| `feat/v0.2` | 工作分支 | `released` | V0.2 | 基于 `v0.1.0`：`v0.2.0-dev` → `v0.2.0-test` |
| `release/v0.2` | 版本分支 | `maintained` | V0.2 | 正式版 `v0.2.0`；只收补丁 |
| `feat/v0.3` | 工作分支 | `released` | V0.3 | 基于 `v0.2.0`：`v0.3.0-dev` → `v0.3.0-test` |
| `release/v0.3` | 版本分支 | `maintained` | V0.3 | 正式版 `v0.3.0`；只收补丁 |
| `feat/v0.4` | 工作分支 | `released` | V0.4 | 基于 `v0.3.0`：`v0.4.0-dev` → `v0.4.0-test` |
| `release/v0.4` | 版本分支 | `maintained` | V0.4 | 正式版 `v0.4.0`；只收补丁 |
| `feat/v0.5` | 工作分支 | `released` | V0.5 | 基于 `v0.4.0`：`v0.5.0-dev` → `v0.5.0-test` |
| `release/v0.5` | 版本分支 | `maintained` | V0.5 | 正式版 `v0.5.0`；只收补丁 |
| `chore/v0.6-cleanup-release` | 工作分支 | `released` | V0.6 | 基于 `v0.5.0`：冗余清理、SCRAM 登录、网络与资源整改、Makefile 与 GitHub Release |
| `feat/v0.6-console-redesign` | 工作分支 | `released` | V0.6 | 基于 `chore/v0.6-cleanup-release`：控制台重做；`v0.6.0-dev` → `v0.6.0-test` |
| `release/v0.6` | 版本分支 | `maintained` | V0.6 | 正式版 `v0.6.0`；只收补丁 |
| `docs/v0.7-operator-ux-review` | 工作分支 | `released` | V0.7 | 基于 `v0.6.0`：多机多仓库操作者体验评审与迭代计划 |
| `feat/ux1-fleet-overview` … `feat/ux5-focus` | 工作分支 | `released` | V0.7 | 5 轮迭代依次叠加；`v0.7.0-dev` → `v0.7.0-test` 打在 `feat/ux5-focus` |
| `release/v0.7` | 版本分支 | `maintained` | V0.7 | 正式版 `v0.7.0`、补丁 `v0.7.1`（智能体登录状态）；只收补丁 |
| `docs/v0.8-agent-integration-design` | 工作分支 | `released` | V0.8 | 基于 `v0.7.1`：多智能体接入与远程环境管理设计 |
| `feat/v0.8-agent-registry` | 工作分支 | `released` | V0.8 | 基于设计分支：第 1 轮，智能体登记、能力上报与按能力拦截 |
| `feat/v0.8-acp-driver` | 工作分支 | `released` | V0.8 | 基于第 1 轮：第 2 轮，ACP 通用驱动 |
| `feat/v0.8-pi-and-cli` | 工作分支 | `released` | V0.8 | 基于第 2 轮：第 3 轮，pi 原生驱动与命令行模板驱动 |
| `feat/v0.8-profiles` | 工作分支 | `released` | V0.8 | 基于第 3 轮：第 4 轮，配置档与项目 / 目标说明 |
| `feat/v0.8-login-terminal` | 工作分支 | `released` | V0.8 | 基于第 4 轮：第 5 轮，登录向导与远程终端 |
| `feat/v0.8-secrets-handoff` | 工作分支 | `released` | V0.8 | 基于第 5 轮：第 6 轮，凭据下发、交接与文件面板；`v0.8.0-dev` → `v0.8.0-test` 打在这里 |
| `release/v0.8` | 版本分支 | `active` | V0.8 | 正式版 `v0.8.0`；当前最新版本 |
| `docs/v0.9-production-readiness` | 工作分支 | `active` | V0.9 | 基于 `v0.8.0`：生产就绪评估与 7 轮整改计划 |

---

## 三、当前生效文档总索引（Active Index）

> 打开本表即可 1 秒定位当前最新生效的全部文档。

| 分类 | 主题 | 当前生效路径 | 状态 | 里程碑 | 说明 |
|---|---|---|---|---|---|
| **Design** | V0.8 多智能体接入与远程环境管理 | [designs/2026-12-22-v0.8-agent-integration-and-remote-env/design.md](designs/2026-12-22-v0.8-agent-integration-and-remote-env/design.md) | `active` | V0.8 | 三档驱动（原生 / ACP / 命令行模板）、配置档、凭据下发、登录向导、远程终端、上下文交接、6 轮迭代 |
| **Design** | 总体架构与 ADR | [designs/2026-12-13-m0-baseline-architecture/architecture.md](designs/2026-12-13-m0-baseline-architecture/architecture.md) | `active` | M0 | 组件边界、ADR D1–D10、核心流程、最小侵入、安全模型 |
| **Design** | 五层数据模型 | [designs/2026-12-13-m0-baseline-architecture/data-model.md](designs/2026-12-13-m0-baseline-architecture/data-model.md) | `active` | M0 | ID 规范、五层实体关系、字段摘要、自治档位覆盖链 |
| **Design** | 协议规范 v1 | [designs/2026-12-13-m0-baseline-architecture/protocol.md](designs/2026-12-13-m0-baseline-architecture/protocol.md) | `active` | M0 | 信封、Ed25519 握手、可靠流、GUI API、同步、纳管 |
| **Design** | 状态机规范 | [designs/2026-12-13-m0-baseline-architecture/state-machines.md](designs/2026-12-13-m0-baseline-architecture/state-machines.md) | `active` | M0 | 7 个核心状态机（由 `cmd/fsmdoc` 从 `proto/states.go` 自动生成） |
| **Design** | Adapter 与 Runner 契约 | [designs/2026-12-13-m0-baseline-architecture/adapters.md](designs/2026-12-13-m0-baseline-architecture/adapters.md) | `active` | M0 | Adapter 接口、runner 本地控制通道（AF_UNIX / Windows 命名管道）、各 Agent 映射（Claude 已按 2.1.302 验证） |
| **Design** | M0.5 设计修订规格 | [designs/2026-12-13-m0.5-design-updates/design-updates.md](designs/2026-12-13-m0.5-design-updates/design-updates.md) | `archived` | M0.5 | 修订内容已在 V0.1–V0.4 合入基线与代码，留档备查 |
| **Plan** | V0.9 生产就绪 | [plans/2026-12-23-v0.9-production-readiness/plan.md](plans/2026-12-23-v0.9-production-readiness/plan.md) | `active` | V0.9 | 现状评估（18 项问题，已复核）与 7 轮整改：节点边界、传输与认证、角色与审计、数据安全、可观测、规模、自动升级 |
| **Plan** | V0.7 操作者体验迭代 | [plans/2026-12-13-v0.7-operator-ux-iterations/plan.md](plans/2026-12-13-v0.7-operator-ux-iterations/plan.md) | `done` | V0.7 | 5 轮 × 3 个痛点：总览、仓库、目标与批次、接入维护、降噪 |
| **Plan** | V0.6 加固与发布 | [plans/2026-12-13-v0.6-hardening-and-release/plan.md](plans/2026-12-13-v0.6-hardening-and-release/plan.md) | `done` | V0.6 | 冗余清理、SCRAM 登录、网络与资源整改、Makefile、GitHub Release 自动发布、控制台重做 |
| **Plan** | V0.5 开箱交付 | [plans/2026-12-13-v0.5-deployable-delivery/plan.md](plans/2026-12-13-v0.5-deployable-delivery/plan.md) | `done` | V0.5 | 账号密码登录、内置 HTTPS、观测会话对话同步、Windows 一键部署 |
| **Plan** | V0.1–V0.4 版本路线图 | [plans/2026-12-13-v0.1-v0.4-release-roadmap/plan.md](plans/2026-12-13-v0.1-v0.4-release-roadmap/plan.md) | `done` | V0.1–V0.4 | 按版本切分的剩余评审项与新功能，dev / test / release 三段发版流程 |
| **Plan** | M0.5 收口与 M1–M3 路线图 | [plans/2026-12-13-m0.5-revision-and-roadmap/plan.md](plans/2026-12-13-m0.5-revision-and-roadmap/plan.md) | `superseded` | M0.5–M3 | 排期已由 V0.1–V0.4 路线图取代；U-01~U-20 分级排期、M0.5 必改项与分阶段验收标准 |
| **Idea** | 多机多仓库操作者体验评审 | [ideas/2026-12-13-fleet-operator-ux-review/review.md](ideas/2026-12-13-fleet-operator-ux-review/review.md) | `done` | V0.7 | 以 30 台机器、40 个仓库的操作者视角梳理 15 个痛点 |
| **Idea** | 项目愿景与约束 | [ideas/2026-12-13-project-vision-and-constraints/vision.md](ideas/2026-12-13-project-vision-and-constraints/vision.md) | `active` | M0 | 项目背景、核心目标、五层雏形、最小侵入约束与选型讨论 |
| **Idea** | M0 架构评审观点 | [ideas/2026-12-13-m0-architecture-review/review.md](ideas/2026-12-13-m0-architecture-review/review.md) | `archived` | M0.5 | 20 项隐患已在 V0.1–V0.4 处理完毕，留档备查 |

---

## 四、按日期时间线归档（Timeline）

### 2026-12-22
- **设计（Designs）**
  - [`designs/2026-12-22-v0.8-agent-integration-and-remote-env/`](designs/2026-12-22-v0.8-agent-integration-and-remote-env/design.md)：接入 pi、Gemini CLI、OpenCode、Aider 等更多智能体（原生 / ACP / 命令行模板三档驱动），以及在桌面端管理远端智能体环境（配置档、凭据、登录向导、远程终端、交接）。按推荐默认值开工，第 1 轮（`feat/v0.8-agent-registry`）、第 2 轮（`feat/v0.8-acp-driver`，OpenCode 实测通过）、第 3 轮（`feat/v0.8-pi-and-cli`）、第 4 轮（`feat/v0.8-profiles`）、第 5 轮（`feat/v0.8-login-terminal`）、第 6 轮（`feat/v0.8-secrets-handoff`）已完成，已发版 `v0.8.0`。

### 2026-12-13
- **想法（Ideas）**
  - [`ideas/2026-12-13-fleet-operator-ux-review/`](ideas/2026-12-13-fleet-operator-ux-review/review.md)：以管理 30 台机器、40 个仓库的操作者视角梳理 15 个体验痛点。
  - [`ideas/2026-12-13-project-vision-and-constraints/`](ideas/2026-12-13-project-vision-and-constraints/vision.md)：确立分布式多 Agent 控制塔愿景、五层组织构想、最小侵入约束与技术栈方向。
  - [`ideas/2026-12-13-m0-architecture-review/`](ideas/2026-12-13-m0-architecture-review/review.md)：完成 M0 基线全量代码与文档交叉评审，识别 20 项问题（含 8 项 P0 风险点）。
- **设计（Designs）**
  - [`designs/2026-12-13-m0-baseline-architecture/`](designs/2026-12-13-m0-baseline-architecture/architecture.md)：产出 M0 标准基线五份核心设计文档（架构、数据模型、协议 v1、状态机、Adapter 契约）。
  - [`designs/2026-12-13-m0.5-design-updates/`](designs/2026-12-13-m0.5-design-updates/design-updates.md)：产出 M0.5 详细设计修订案（区间推进防空洞死锁、两段式离线异步审批、WS 鉴权、三端进程隔离与 GUI 规格草案）。
- **计划（Plans）**
  - [`plans/2026-12-23-v0.9-production-readiness/`](plans/2026-12-23-v0.9-production-readiness/plan.md)：v0.8.0 之后的生产就绪评估；结论是还不算生产级，分 7 轮整改，附验收标准。
  - [`plans/2026-12-13-v0.7-operator-ux-iterations/`](plans/2026-12-13-v0.7-operator-ux-iterations/plan.md)：按操作者视角分 5 轮迭代，每轮 3 个痛点、一个小分支。
  - [`plans/2026-12-13-v0.6-hardening-and-release/`](plans/2026-12-13-v0.6-hardening-and-release/plan.md)：三轮迭代（冗余清理 → 网络与资源整改 → Makefile 与 GitHub Release），登录改为 SCRAM-SHA-256。
  - [`plans/2026-12-13-v0.5-deployable-delivery/`](plans/2026-12-13-v0.5-deployable-delivery/plan.md)：部署即可用——账号登录、HTTPS、本机对话同步，并在参考机器上完成部署验收。
  - [`plans/2026-12-13-v0.1-v0.4-release-roadmap/`](plans/2026-12-13-v0.1-v0.4-release-roadmap/plan.md)：M1 已先行落地，按 V0.1–V0.4 重排剩余工作，并确立 dev / test / release 三段式 Tag。
  - [`plans/2026-12-13-m0.5-revision-and-roadmap/`](plans/2026-12-13-m0.5-revision-and-roadmap/plan.md)：制定 M0.5 收口必改清单与 M1 → M2 → M3 分阶段实施路线图。
- **管理规范**
  - [`docs/README.md`](README.md)：确立 `ideas / plans / designs` 日期前缀文档体系，以及 `main` + `<type>/<topic>` + `release/v<major>.<minor>` 个人与 AI 协作分支管理流程。
