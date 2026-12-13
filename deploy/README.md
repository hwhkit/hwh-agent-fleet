# deploy（V0.4）

## 构建发布包

```sh
deploy/build.sh                  # 版本号取 git describe，产物在 dist/<os>-<arch>/
VERSION=v0.4.0 deploy/build.sh   # 指定版本号
```

六个平台（linux / darwin / windows × amd64 / arm64），都是无 CGO 的静态二进制，并生成 `dist/SHA256SUMS`。版本号通过 `-ldflags -X main.version=…` 注入，`fleet-hub version`、`fleet-daemon version` 和 `/healthz` 都会显示。

## Hub（公网 VPS）

| 文件 | 作用 |
|---|---|
| [`hub/fleet-hub.service`](hub/fleet-hub.service) | systemd 系统服务：以专用 `fleet` 用户运行，只监听 `127.0.0.1:8080`，带沙箱加固 |
| [`hub/Caddyfile`](hub/Caddyfile) | Caddy 反向代理：自动 HTTPS，透传节点与 GUI 的 WebSocket |
| [`hub/backup.service`](hub/backup.service) + [`hub/backup.timer`](hub/backup.timer) | 每晚 03:30 用 `fleet-hub backup` 热备份，保留 14 天 |

步骤：

1. 把 `fleet-hub` 放到 `/usr/local/bin/`，按 `fleet-hub.service` 顶部注释创建 `fleet` 用户并安装服务。
2. 在 `/etc/fleet-hub.env` 里写 `FLEET_ADMIN_TOKEN=<操作员令牌>` 和 `FLEET_PUBLIC_URL=https://你的域名`（权限 `0600`）。
3. 把 `Caddyfile` 里的 `fleet.example.com` 改成你的域名，`systemctl reload caddy`。
4. 浏览器打开 `https://你的域名`，用操作员令牌登录。

## 节点（Linux / macOS / Windows）

节点不需要管理员权限，以当前用户身份运行；Agent CLI 的登录状态也属于这个用户。

```sh
fleet-daemon enroll --hub https://你的域名 --token <控制台生成的一次性令牌>
fleet-daemon install            # 安装为用户态服务并立即启动；加 --observe 开启被动观测
fleet-daemon install --print    # 只打印将要安装的服务定义，不做改动
fleet-daemon uninstall          # 移除服务（正在运行的会话会自己跑完）
```

| 平台 | 安装位置 | 说明 |
|---|---|---|
| Linux | `~/.config/systemd/user/fleet-daemon.service` | `KillMode=process`，重启 daemon 不会杀掉 runner；想在未登录时也运行，执行 `loginctl enable-linger $USER` |
| macOS | `~/Library/LaunchAgents/dev.agentfleet.daemon.plist` | `AbandonProcessGroup`，runner 不随 daemon 退出 |
| Windows | 计划任务 `agent-fleet-daemon`（登录时触发，隐藏窗口） | 失败后每分钟重试 |

日志写在数据目录的 `daemon.log`（路径见 `fleet-daemon doctor`）。后台服务拿不到登录 shell 的 `PATH` 时，在 `policy.json` 里用 `extra_paths` 补上 Agent CLI 所在目录。
