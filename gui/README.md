# gui

## 当前（M1）：内嵌控制台 `gui/web/`

零依赖的 HTML + ES 模块，通过 `go:embed` 打包进 `fleet-hub`，由 Hub 在 `/` 提供服务。构建时不需要 Node 工具链，Hub 依然是单个二进制。

- **同步**：登录后先拉 `GET /v1/api/snapshot`，再用快照的 `hub_seq` 作为游标打开 `WSS /v1/api/stream?after=`。断线后指数退避重连，重连时从当前游标继续（见当前生效 `protocol.md` §5.3，索引在 `docs/README.md`）。
- **信息架构**：
  - 左侧：五层筛选（目标组 / 机器组 / 节点 / 智能体 / 项目），点击切换。
  - 主视图：注意力收件箱，分为待处理、异常、已完成、进行中四栏；分栏规则与 `proto.AttentionOf` 一致。
  - 右侧会话抽屉：元信息、结构化进度、回合记录、审批卡片、追加指令、中断/停止/恢复。打开时自动标记为已读。
  - 派发对话框；「节点与配置」页面：节点隔离/吊销、机器组、目标组、项目与检出位置、纳管令牌。
- 按钮是否可用由会话状态决定，与 `proto.SessionMachine` 保持一致。
- 所有来自 Hub 或 Agent 的文本都经过 `esc()` 转义后再渲染。

## 规划（M3）：React + TypeScript + Tauri

- TS 类型由 `proto/` 生成（tygo），不手写协议类型。
- 本地 IndexedDB 缓存与游标持久化，冷启动时先展示缓存，再增量同步。
- 终端接管、diff 视图。
- 后端 API 不变，`gui/web/` 将被整体替换。
