# gui（M1）

Web 控制台（React + TypeScript + Vite），后期用 Tauri 套壳成桌面端。

- **TS 类型**：由 `proto/` 生成到 `gui/src/proto/`，生成工具为 tygo。不手写协议类型。
- **同步**：冷启动时先读 IndexedDB 中的缓存和游标，再请求 `GET /v1/api/sync?after=<cursor>`，然后打开 `WSS /v1/api/stream`（见当前生效 `protocol.md` §5.3，索引在 `docs/README.md`）。
- **信息架构**：
  - 左侧：五层树（目标组 / 机器组 / Agent 类型 / 项目 / 会话），支持多维筛选。
  - 主视图：注意力收件箱，分为 Waiting / Error / Completed / Running 四栏，分栏规则见 `proto.AttentionOf`。
  - 右侧会话详情抽屉：结构化进度、回合记录、Git 变更、追加指令、审批、终端接管（M3）。
- 按钮是否可用由会话状态（`proto.SessionMachine`）和 Adapter 能力共同决定。
