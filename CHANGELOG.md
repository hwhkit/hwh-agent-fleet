# Changelog

版本按 `vX.Y.0-dev` → `vX.Y.0-test` → `vX.Y.0` 三段发版，规则见 [docs/README.md §二](docs/README.md)。

## 未发布（V0.7 操作者体验迭代）

### 第 1 轮 · 看全局
- **总览**：左侧新增「总览」，一屏看全部机器：在线 / 忙碌 / 运行中 / 需要处理 / 今天完成的汇总，按机器组分区的机器卡片（状态、智能体、负载、标签、正在跑的任务、最近活动），可按忙闲筛选、按名称 / 标签 / 机器组搜索，卡片上直接「新任务」。
- **需要处理**：跨机器集中显示待审批、等待输入、失败与中断的任务，可就地批准 / 拒绝、恢复、标记「知道了」；有待处理项时左侧有提示点。看过的失败不再长期占据列表的「需要处理」分组。
- **机器切换器**：按忙碌 / 空闲 / 离线分组并显示任务数，搜索同时匹配标签、机器组和智能体，支持方向键与回车选择。

### 第 2 轮 · 按仓库管理
- **项目视图**：左侧新增「项目」，按最近活动列出全部项目（检出机器数、在线数、进行中 / 需要处理）；项目页显示检出位置表（机器、路径、对话数、最近活动）和最近的对话，对话标题旁的项目名可直接跳转。
- **一次派发到全部检出位置**：项目页的输入框默认勾选所有在线检出机器，一句话在每台机器上各开一个会话。
- **批量登记与去重**：「添加到更多机器」把同一路径一次登记到多台机器（可按机器组勾选）；同名项目会被标出，一键「合并到这里」，检出位置与对话移入；项目可重命名。新增 API：`POST /projects/{id}/locations` 支持批量、`PATCH /projects/{id}`、`POST /projects/{id}/merge`。

### 第 3 轮 · 推进目标
- **目标视图**：左侧新增「目标」，每个目标一张卡片（完成百分比、进度条、进行中 / 需要处理 / 失败、涉及的机器和项目）；目标页按「需要处理 / 进行中 / 失败与中断 / 已完成」列出任务，可编辑、归档，并在目标下新建任务。
- **会话归入目标与改名**：对话右侧可直接把会话归入或移出目标；托管会话可重命名。
- **批次视图与重试**：同一次派发到多台机器的任务可「查看整批」，逐台对比状态、结果和尝试次数；「重试失败的」只在失败 / 中断的机器上用原指令重跑，新会话留在同一批次。已被重试覆盖的旧失败不再出现在「需要处理」。新增 API：`PATCH /sessions/{id}`、`PATCH /goal-groups/{id}`、`POST /dispatches/{id}/retry`。

## v0.6.0 — 加固、控制台重做与自动发布

### 安全
- **登录改为 SCRAM-SHA-256**（RFC 5802 / 7677）：密码在浏览器内经 PBKDF2-HMAC-SHA256（600,000 次）算成一次性证明，不再随请求发送；Hub 只保存 `StoredKey` / `ServerKey`；质询单次有效、60 秒过期，抓包重放无效；浏览器校验 Hub 回传的签名后才接受令牌。新接口 `POST /v1/api/login/challenge`，`POST /v1/api/login` 改收证明；**V0.5 的明文 `{username, password}` 形式已移除**。V0.5 保存的密码哈希在 Hub 启动时自动转换，原密码继续可用。非 HTTPS（且非本机）访问时登录页给出明确提示。

### 控制台重新设计
- 三栏布局（参照桌面端 Agent 应用）：左侧对话列表（搜索、按「需要处理 / 进行中 / 今天 / 更早」分组），中间是对话本身（气泡、可折叠的工具调用、底部审批卡片与输入框），右侧是功能列表（节点、机器组、目标组、项目、纳管、急停）和当前对话的详情。
- 筛选移到顶部：状态分段控件 + 下拉选择，去掉所有计数；新任务改为在主区域填写。
- 按 Apple 设计规范统一字体、间距、材质与浅色/深色配色，支持减少动态效果、降低透明度和增强对比度。
- `fleet-hub -gui-dir <目录>`：开发时直接从磁盘提供控制台文件。
- **快速新建任务**：空白页直接是任务输入框，任意位置按 N 打开；一句话按 Enter 派发；机器 / 目录 / 智能体以标签形式默认沿用上次选择，目录可直接输入新路径；`@机器`、`#项目` 带候选提示；对话顶部「新建」按同一台机器和目录开新任务；少用选项和多机批量派发收进「更多」。另修复：节点拒绝的会话一直显示「等待节点认领」，现在显示失败原因。
- **对话区重新设计（参照 Codex）**：人和智能体的消息明确区分（右侧「你」气泡 / 左侧带头像的智能体回复）；回复按 Markdown 渲染（表格、嵌套列表、代码块与复制）；连续工具调用折叠为一句摘要；长消息折叠；去掉与最后回复重复的「结果」；进行中状态提示；刷新时保留展开状态。所有内容先转义再渲染，链接只允许 http(s)。
- **按机器切换**：左侧顶部的机器切换器可以选中某一台机器，列表只显示这台机器上的全部会话；在这台机器上新建会话时可直接选用过的目录或输入新目录（自动登记为项目），智能体只列已安装的；离线机器会排队、已隔离机器不可新建。顶部的节点下拉随之移除。
- **本地缓存与增量加载**：控制台把数据、同步游标和打开过的对话存在浏览器 IndexedDB，刷新后立即显示，只从 Hub 拉取变化部分；对话只补新增消息。Hub 新增 `hub_id`（快照与增量同步响应中的可选字段，用于识别缓存属于哪个 Hub）和 `GET /sessions/{id}/messages?after_event=`；页面文件带 ETag，未改动时 304。缓存按账号隔离，退出登录即清空。

### 修复（网络与资源）
- Hub：从 v0.4 及更早版本升级时，新增索引会在补齐 `api_tokens.expires_at` 列之后再创建，避免启动失败（新增 v0.4 数据库升级测试）。
- Hub：重启后节点不再一直显示在线（启动时重置在线状态，捕获 SIGTERM，退出前等节点连接处理完）；首次清理大量历史事件改为分批，不再阻塞服务；过期/吊销的令牌定期清理，事件永久保留时也清理幂等键；节点 WebSocket 改为无上下文接管压缩（每连接省约 1.2 MB）并限制未认证握手并发；HTTP 加空闲超时与请求头上限，请求体超限返回明确错误；关闭旧连接不再阻塞；SQLite 在 WAL 下用 `synchronous=NORMAL`；托管会话不再被大量观测会话挤出列表；观测对话首屏显示最新内容并增量拉取；标记已读不再改写观测会话的活动时间。
- 控制台：退出登录后停止 WebSocket 重连；重连不会遗留多余连接。

### 新增（构建与发布）
- `Makefile`：`make check`（gofmt + vet + test）、`make build`、`make dist`（六平台压缩包 + `SHA256SUMS`）、`make release VERSION=…`（打 Tag 推送）、`make publish` 等，`make help` 查看全部。取代 `deploy/build.sh`。
- GitHub Actions：每次推送在 Linux 与 Windows 上跑全量测试并打包；推送 `v*` Tag 自动构建并发布 GitHub Release（带后缀的 Tag 为预发布）。
- 一行安装：`deploy/install.sh`（Linux / macOS）与 `deploy/install.ps1`（Windows）从 Release 下载、校验 SHA256 并安装，无需管理员权限。

### 清理
- 删除过期的本地构建产物与已合入的本地工作分支；M0 评审、M0.5 修订案与路线图的文档状态更新为已归档 / 已取代。

## v0.5.0 — 开箱交付

### 新增
- **控制台账号密码登录**：`fleet-hub user -name <账号>` 新建账号或重置密码（也可用 `FLEET_ADMIN_USER` / `FLEET_ADMIN_PASSWORD` 在启动时创建）。`POST /v1/api/login` 换取 7 天有效的登录令牌，`/v1/api/logout` 吊销，改密码会让该账号全部下线；登录按来源 IP 限流。原有操作员令牌仍可用于脚本，登录页可切换。
- **Hub 内置 HTTPS**：`-tls-listen :443`，可指定证书，或按 `-tls-hosts` 自动生成自签证书，适合没有域名的公网主机。`-log FILE` 写日志文件。
- **观测会话的完整对话**：节点开启观测后，会把本机 Claude 会话的对话内容（用户输入、助手回复、工具调用）按字节偏移增量同步到 Hub，控制台点开观测会话即可阅读，只读。默认看板同时显示最近 24 小时活跃的本机会话；「来源」新增「托管任务」筛选。扫描间隔改为 15 秒。
- **Windows Hub 一键安装**：`deploy/windows/install-hub.ps1` 注册开机计划任务（SYSTEM）、开放防火墙端口、收紧数据目录权限并创建账号。

### 变更
- Windows 上的 `fleet-daemon install` 改用 `schtasks /XML` 注册任务，登录触发器使用当前用户 SID，不再依赖 PowerShell ScheduledTasks（WMI）；失败自动重试。
- 通过回环地址纳管的节点继续使用回环地址连接 Hub，而不是 Hub 的公网地址。
- 观测会话的更新时间改为原生会话的最后活动时间；没有标题时用第一条用户输入。
- JSON 响应声明 `charset=utf-8`；控制台隐藏已吊销的节点。

## v0.4.0 — 离线审批与部署运维

### 新增
- **两段式审批**：`gated` 会话请求授权时先热等待（Claude 默认 5 分钟，`agent_options.claude_code.approval_window` 可改）。超时后结束 Agent 进程，会话保持「待审批」，daemon 重启也不影响；操作员之后批准或拒绝，runner 会用原生会话自动续跑，并把决定和备注告诉 Agent。批准过的同一工具调用在续跑时自动放行一次。
- Claude 通过 MCP 权限工具接入审批：`--permission-prompt-tool mcp__fleet__approve` + 内联 `--mcp-config`，服务端是 `fleet-daemon approval-mcp`。已在 Claude Code 2.1.302 上确认握手成功；完整批准往返待有效登录后验证。可用 `agent_options.claude_code.approvals = "none"` 关闭。
- `fleet-daemon install` / `uninstall`：安装为当前用户的后台服务（Linux systemd --user、macOS LaunchAgent、Windows 登录计划任务），不需要管理员权限；`install --print` 只预览不安装；`run --log FILE`。
- `deploy/`：Hub 的 systemd 单元（带沙箱加固）、Caddyfile、每晚热备份定时器，以及六平台交叉编译脚本 `deploy/build.sh`（注入版本号、生成 `SHA256SUMS`）。

### 变更
- fake 测试适配器改用同一套审批 Gate，可通过 `AGENT_FLEET_FAKE_APPROVAL_WINDOW` 模拟挂起。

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
