# agent-fleet — 给 AI 协作者的约定

- **分支与发版规范**（详见 `docs/README.md` §二）：
  - **严禁直接 push 到 `main`**；所有开发、修复、文档整理一律从 `main` 切出短期工作分支（`feat/`、`fix/`、`docs/`、`refactor/`、`chore/`），合入后删除。
  - 每个次版本对应一条 `release/v<major>.<minor>` 分支（如 `release/v0.1`），只收补丁；Hotfix 必须**先合 `main`，再 `cherry-pick` 到 `release/vX.Y`** 并打补丁 Tag（`v0.1.1`）。
  - Commit 使用 Conventional Commits 前缀（`feat:` / `fix:` / `docs:` / `refactor:` / `chore:`）。
- **文档管理规范**（详见 `docs/README.md` §一）：**禁止在 `docs/` 根目录直接新增散落文档**，必须按分类放入 `docs/ideas/`（想法与评审）、`docs/plans/`（计划与路线图）或 `docs/designs/`（架构与详细设计）下的 `YYYY-MM-DD-<kebab-slug>/` 日期目录，补齐 YAML Frontmatter 并同步更新 `docs/README.md`。
- 标准在 `docs/designs/`，唯一真相在 `proto/`。改协议时先改 `proto/`，再同步当前 `active` 的 `protocol.md`；改状态机后必须运行 `go run ./cmd/fsmdoc`（会自动定位 `docs/designs/` 下最新日期目录的 `state-machines.md`，`go test ./proto` 会检查是否过期）。
- 协议兼容规则见当前 `active` 的 `protocol.md` §1：新字段只能是可选字段；新增的可选消息或枚举值要靠能力协商开启；删除字段或改变语义要升 `ProtocolVersion`。
- 状态变更一律经过 `Machine.Check`，不要直接给 state 字段赋值。
- Hub 中任何 GUI 可见的实体变更，都必须在同一事务里写入 `changes` 表。
- Daemon 只能写 `daemon.Paths` 下的目录：不能写项目目录，不能监听 TCP 端口，不能读取 Agent 的凭据文件。V0.8 的远程终端（`allow_terminal`，默认关）和登录向导（`allow_agent_login`）以 daemon 用户身份运行操作者交互的程序，是由节点策略开关控制的显式例外；daemon 自己的代码仍不得直接写这些位置。
- 不使用 CGO（三平台都要能静态交叉编译）。
- daemon 与 runner 之间只通过 `daemon/ipc` 通信：Unix 用 AF_UNIX，Windows 用命名管道。Windows 上不要改回 AF_UNIX，实测不可用。
- 改动 Hub、daemon 或 runner 的行为时，要同步更新 `e2e/e2e_test.go` 中对应的场景。测试二进制会自己充当 runner 进程，调试时用 `go test ./e2e -v` 查看日志。
- 在 Windows 的 Git Bash 里用 curl 提交非 ASCII 数据时，要把请求体写进 UTF-8 文件再用 `--data-binary @file` 发送；直接放在命令行参数里会被改坏。
- 提交前运行 `gofmt -l .`、`go vet ./...` 和 `go test ./...`。
