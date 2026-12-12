# agent-fleet — 给 AI 协作者的约定

- 标准在 `docs/`，唯一真相在 `proto/`。改协议时先改 `proto/`，再同步 `docs/protocol.md`；改状态机后必须运行 `go run ./cmd/fsmdoc`（`go test ./proto` 会检查文档是否过期）。
- 协议兼容规则见 `docs/protocol.md` §1：新字段只能是可选字段；新增的可选消息或枚举值要靠能力协商开启；删除字段或改变语义要升 `ProtocolVersion`。
- 状态变更一律经过 `Machine.Check`，不要直接给 state 字段赋值。
- Hub 中任何 GUI 可见的实体变更，都必须在同一事务里写入 `changes` 表。
- Daemon 只能写 `daemon.Paths` 下的目录：不能写项目目录，不能监听 TCP 端口，不能读取 Agent 的凭据文件。
- 不使用 CGO（三平台都要能静态交叉编译）。
- 提交前运行 `gofmt -l .`、`go vet ./...` 和 `go test ./...`。
