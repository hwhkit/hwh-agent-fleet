# Changelog

版本按 `vX.Y.0-dev` → `vX.Y.0-test` → `vX.Y.0` 三段发版，规则见 [docs/README.md §二](docs/README.md)。

## v0.3.0 — 异构 Agent 与可观测

### 新增
- **Codex 适配器**：`codex exec --json`，指令走 stdin，后续回合用 `resume <thread_id>` 续接；`full_auto` 映射为 `--full-auto`，`gated` 映射为只读沙箱。解析消息、命令、文件改动、待办清单与用量。（本机未安装 Codex，尚未做真机验证。）
- **被动观测**：节点开启 `observe`（`daemon.json`、`fleet-daemon run --observe` 或 Hub 下发 `node.configure`）后，只读扫描本机已有的 Claude Code 会话，在控制台「来源 → 本机观测」中列出。观测会话挂到路径匹配的项目下，找不到时自动按目录名建一个发现项目；它们是只读的，不能追加指令。
- **Git 摘要**：每个回合结束后，runner 用只读 git 命令采集分支、HEAD、改动文件、增删行数和 ahead/behind；卡片和详情抽屉都会显示。
- `fleet-daemon doctor` 显示可被观测的本机会话数。

### 变更
- 数据库新增 `sessions.git_summary` 列，旧库启动时自动 `ALTER TABLE` 补齐（只增不改）。
- 节点握手能力新增 `evt.session_discovered`。

## v0.2.0 — 百台批量与安全治理

### 新增
- `POST /v1/api/dispatches/preview`：派发前预演，列出将创建的会话、在线与离线排队的节点、被跳过的节点及原因。控制台派发改为「预览 → 确认」两步。
- `POST /v1/api/dispatches/{id}/stop`：一键停止同一次派发的全部会话；会话抽屉新增「停止整批」。
- 急停：`GET/POST /v1/api/emergency-stop`。启用后立即停止所有活跃托管会话，并拒绝新的派发与追加指令；控制台顶栏有急停按钮和警示横幅，状态经变更流实时同步。
- `fleet-hub backup <file>`：在 Hub 运行中热备份数据库（`VACUUM INTO`）；`fleet-hub version`。
- 节点 `policy.json` 新增 `env_deny`：runner 与 Agent 不继承匹配的环境变量（支持通配）。

### 变更
- `POST /v1/enroll` 按来源 IP 限流（默认每分钟 10 次，`-enroll-rate`），超出返回 `429` 与 `Retry-After`。
- Hub 定期清理超过保留期的事件归档（`-retain-days`，默认 90 天）、24 小时前的幂等键和过期一周以上的纳管令牌；变更流不清理。
- `/healthz` 返回 Hub 版本号。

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
