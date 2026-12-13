# gui

## 当前（V0.6）：内嵌控制台 `gui/web/`

零依赖的 HTML + ES 模块，通过 `go:embed` 打包进 `fleet-hub`，由 Hub 在 `/` 提供服务。构建时不需要 Node 工具链，Hub 依然是单个二进制。开发时用 `fleet-hub -gui-dir gui/web` 直接读磁盘上的文件，改完刷新即可。

- **布局**（参照桌面端 Agent 应用）：
  - 顶部工具栏：状态分段控件（全部 / 需要处理 / 进行中 / 已完成）+ 下拉筛选（来源、节点、智能体、项目、目标组、机器组），不显示计数。
  - 左侧：新任务、搜索（⌘/Ctrl+K）、对话列表，按「需要处理 / 进行中 / 今天 / 更早」分组，状态用色点表示。
  - 中间：对话本身。用户消息为气泡，助手回复为正文，工具调用折叠成一行可展开；审批卡片和输入框固定在底部（⌘/Ctrl+Enter 发送）。新任务也在这里填写，先预览目标再派发。
  - 右侧：功能列表（新任务、节点、机器组、目标组、项目、纳管新机器、急停）与当前对话的详情、进度、同批任务；窄屏时收起，工具栏按钮切换。
- **设计约定**：系统字体与按字号调整的字距；工具栏、提示用半透明材质；颜色随浅色/深色模式变化；按下即反馈；适配 `prefers-reduced-motion`、`prefers-reduced-transparency`、`prefers-contrast`。
- **同步**：登录后先拉 `GET /v1/api/snapshot`，再用快照的 `hub_seq` 作为游标打开 `WSS /v1/api/stream?after=`。断线后指数退避重连，重连时从当前游标继续（见当前生效 `protocol.md` §5.3，索引在 `docs/README.md`）。
- 按钮是否可用由会话状态决定，与 `proto.SessionMachine` 保持一致。
- 所有来自 Hub 或 Agent 的文本都经过 `esc()` 转义后再渲染。

## 规划（M3）：React + TypeScript + Tauri

- TS 类型由 `proto/` 生成（tygo），不手写协议类型。
- 本地 IndexedDB 缓存与游标持久化，冷启动时先展示缓存，再增量同步。
- 终端接管、diff 视图。
- 后端 API 不变，`gui/web/` 将被整体替换。
