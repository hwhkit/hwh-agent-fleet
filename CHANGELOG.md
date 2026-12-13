# Changelog

版本按 `vX.Y.0-dev` → `vX.Y.0-test` → `vX.Y.0` 三段发版，规则见 [docs/README.md §二](docs/README.md)。

## v0.1.0 — 闭环收口与加固

在 M1 端到端闭环的基础上，收口 M0 架构评审中影响长期运行和安全的问题。

### 新增
- `POST /v1/api/ws-ticket`：签发 60 秒内有效、只能用一次的 WebSocket 票据；控制台改用票据连接实时流。
- 节点 `policy.json` 新增 `extra_paths`：给以后台服务方式运行的 daemon 补齐 `PATH`。
- `adapters/proc`：Agent 进程树管理（Unix 进程组、Windows `taskkill /T`）。

### 变更
- **不兼容**：`/v1/api/stream` 不再接受 `?token=`，改用 `?ticket=` 或 `Authorization` 请求头；WebSocket 握手校验 `Origin`。
- **不兼容**：RPC 代理改为 `POST /v1/api/nodes/{id}/rpc/{method}`。
- 同一会话已有排队中的回合时，追加指令返回 `409 conflict`（`turn_in_flight`），不再产生永远等不到节点认领的回合。
- Claude 适配器所有档位都加 `--permission-prompts none`，无人应答时不会挂起；中断时终止整棵进程树。
- 审批的 `note` 透传到 runner 与适配器。
- `go.mod` 改为 `go 1.26`。

### 修复
- daemon 重启时，runner 已退出的 `stopping` 会话会被收尾为 `stopped`，不再卡住。
- 连接状态机补充 `dialing / handshaking / syncing → disconnected`（关闭）出边。
- 所有原子状态文件在重命名前先 `fsync`，掉电后不会出现半截文件。
