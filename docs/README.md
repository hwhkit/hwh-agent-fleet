# `docs/` 文档管理规范与总索引

本目录采用 **「三分类 + 日期前缀目录 + 状态元数据」** 的文档管理方式，用于清晰沉淀项目从 **想法 → 设计 → 计划 → 落地演进** 的完整脉络，让任何协作者（人与 AI）既能一眼找到当前生效的最新标准，也能按时间线追溯每一天做过什么思考、设计与计划。

---

## 1. 目录分类规范（三大类）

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

---

## 2. 日期前缀与命名规范

每个分类目录下的**每一个子文件夹都必须带有 `YYYY-MM-DD-` 时间前缀**，代表这一天产出了什么想法、什么计划或什么架构/设计：

```text
docs/
├── README.md                                            # 本文件：管理规范 + 当前生效总索引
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

---

## 3. 文档生命周期与 Frontmatter 规范

### 3.1 生命周期流转

```mermaid
flowchart LR
  I["ideas/<br/>想法 / 评审<br/>(draft → review)"] -->|拍板收敛| D["designs/<br/>架构 / 规格设计<br/>(draft → review → active)"]
  D -->|拆解排期| P["plans/<br/>执行计划 / 路线图<br/>(active → done)"]
  P -->|代码落地| C["proto/ · hub/ · daemon/ · gui/"]
  D -->|后续大版本演进| S["旧设计标为 superseded<br/>新建当天日期设计目录"]
```

### 3.2 标准 YAML Frontmatter（每篇文档顶部必填）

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

---

## 4. 演进与日常维护规则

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

## 5. 当前生效总索引（Active Index）

> 打开本表即可 1 秒定位当前最新生效的全部文档。

| 分类 | 主题 | 当前生效路径 | 状态 | 里程碑 | 说明 |
|---|---|---|---|---|---|
| **Design** | 总体架构与 ADR | [designs/2026-12-13-m0-baseline-architecture/architecture.md](designs/2026-12-13-m0-baseline-architecture/architecture.md) | `active` | M0 | 组件边界、ADR D1–D10、核心流程、最小侵入、安全模型 |
| **Design** | 五层数据模型 | [designs/2026-12-13-m0-baseline-architecture/data-model.md](designs/2026-12-13-m0-baseline-architecture/data-model.md) | `active` | M0 | ID 规范、五层实体关系、字段摘要、自治档位覆盖链 |
| **Design** | 协议规范 v1 | [designs/2026-12-13-m0-baseline-architecture/protocol.md](designs/2026-12-13-m0-baseline-architecture/protocol.md) | `active` | M0 | 信封、Ed25519 握手、可靠流、GUI API、同步、纳管 |
| **Design** | 状态机规范 | [designs/2026-12-13-m0-baseline-architecture/state-machines.md](designs/2026-12-13-m0-baseline-architecture/state-machines.md) | `active` | M0 | 7 个核心状态机（由 `cmd/fsmdoc` 从 `proto/states.go` 自动生成） |
| **Design** | Adapter 与 Runner 契约 | [designs/2026-12-13-m0-baseline-architecture/adapters.md](designs/2026-12-13-m0-baseline-architecture/adapters.md) | `active` | M0 | Adapter 接口、`ctl.sock` 协议、各 Agent 映射 |
| **Design** | M0.5 设计修订规格 | [designs/2026-12-13-m0.5-design-updates/design-updates.md](designs/2026-12-13-m0.5-design-updates/design-updates.md) | `review` | M0.5 | 针对 M0 基线的协议/状态机/Schema/跨平台/安全/GUI 详细修订案 |
| **Plan** | M0.5 收口与 M1–M3 路线图 | [plans/2026-12-13-m0.5-revision-and-roadmap/plan.md](plans/2026-12-13-m0.5-revision-and-roadmap/plan.md) | `review` | M0.5–M3 | U-01~U-20 分级排期、M0.5 必改项与分阶段验收标准 |
| **Idea** | 项目愿景与约束 | [ideas/2026-12-13-project-vision-and-constraints/vision.md](ideas/2026-12-13-project-vision-and-constraints/vision.md) | `active` | M0 | 项目背景、核心目标、五层雏形、最小侵入约束与选型讨论 |
| **Idea** | M0 架构评审观点 | [ideas/2026-12-13-m0-architecture-review/review.md](ideas/2026-12-13-m0-architecture-review/review.md) | `review` | M0.5 | 对 M0 基线的四平面梳理、核心架构观点与 20 项隐患剖析 |

---

## 6. 按日期时间线归档（Timeline）

### 2026-12-13
- **想法（Ideas）**
  - [`ideas/2026-12-13-project-vision-and-constraints/`](ideas/2026-12-13-project-vision-and-constraints/vision.md)：确立分布式多 Agent 控制塔愿景、五层组织构想、最小侵入约束与技术栈方向。
  - [`ideas/2026-12-13-m0-architecture-review/`](ideas/2026-12-13-m0-architecture-review/review.md)：完成 M0 基线全量代码与文档交叉评审，识别 20 项问题（含 8 项 P0 风险点）。
- **设计（Designs）**
  - [`designs/2026-12-13-m0-baseline-architecture/`](designs/2026-12-13-m0-baseline-architecture/architecture.md)：产出 M0 标准基线五份核心设计文档（架构、数据模型、协议 v1、状态机、Adapter 契约）。
  - [`designs/2026-12-13-m0.5-design-updates/`](designs/2026-12-13-m0.5-design-updates/design-updates.md)：产出 M0.5 详细设计修订案（区间推进防空洞死锁、两段式离线异步审批、WS 鉴权、三端进程隔离与 GUI 规格草案）。
- **计划（Plans）**
  - [`plans/2026-12-13-m0.5-revision-and-roadmap/`](plans/2026-12-13-m0.5-revision-and-roadmap/plan.md)：制定 M0.5 收口必改清单与 M1 → M2 → M3 分阶段实施路线图。
