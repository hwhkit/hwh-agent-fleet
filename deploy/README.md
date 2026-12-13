# deploy（V0.4–V0.6）

## 下载安装（推荐）

每个 Tag 由 GitHub Actions 构建并发布到 [Releases](https://github.com/hwhkit/hwh-agent-fleet/releases)：`agent-fleet_<版本>_<os>_<arch>.tar.gz`（Windows 为 `.zip`），内含 `fleet-hub`、`fleet-daemon`、本目录的部署文件，另附 `SHA256SUMS`。

```sh
curl -fsSL https://raw.githubusercontent.com/hwhkit/hwh-agent-fleet/main/deploy/install.sh | sh   # 装到 /usr/local/bin 或 ~/.local/bin
```

```powershell
irm https://raw.githubusercontent.com/hwhkit/hwh-agent-fleet/main/deploy/install.ps1 | iex      # 装到 %LOCALAPPDATA%\agent-fleet\bin 并加入 PATH
```

两个脚本都会先用 `SHA256SUMS` 校验压缩包，不需要管理员权限；`VERSION=vX.Y.Z` 指定版本，默认最新正式版（`-dev` / `-test` 标为预发布，不会被当成最新版）。

## 构建与发布（维护者）

```sh
make dist                        # 六平台（linux / darwin / windows × amd64 / arm64）打包到 dist/，生成 SHA256SUMS
make release VERSION=v0.6.0      # 检查通过后打 Tag 并推送，.github/workflows/release.yml 自动发布 Release
make publish VERSION=v0.6.0      # CI 不可用时，用 gh CLI 把本地 dist/ 上传到 Release
```

都是无 CGO 的静态二进制，版本号通过 `-ldflags -X main.version=…` 注入，`fleet-hub version`、`fleet-daemon version` 和 `/healthz` 都会显示。正式版 Tag 只能在 `release/vX.Y` 分支上打（`make release` 会检查），`-dev` / `-test` 不限。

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

### 控制台账号（V0.5）

```sh
fleet-hub user -db /var/lib/fleet-hub/fleet-hub.db -name admin   # 新建账号或重置密码；密码从 FLEET_PASSWORD 或标准输入读取
```

也可以在服务环境里设置 `FLEET_ADMIN_USER` 和 `FLEET_ADMIN_PASSWORD`，Hub 启动时会创建或重置该账号。登录令牌 7 天过期；改密码会让该账号所有已登录的浏览器下线。

### 没有域名时：Hub 内置 HTTPS（V0.5）

```sh
fleet-hub -listen 127.0.0.1:8080 -tls-listen :443 -tls-hosts 203.0.113.7 -public-url https://203.0.113.7
```

不给 `-tls-cert/-tls-key` 时，Hub 会在数据库旁的 `tls/` 目录生成一张自签证书（覆盖 `-tls-hosts` 里的 IP/域名），浏览器首次访问会提示证书不受信任，确认后即可，流量仍然加密。有域名时优先用 Caddy。

和 Hub 同机的节点用 `--hub http://127.0.0.1:8080` 纳管，会一直走本机回环地址，不受自签证书影响。其他机器上的节点需要信任这张证书：Linux / macOS 可设置 `SSL_CERT_FILE` 指向它；Windows 节点建议改用有正式证书的域名。

## Hub（Windows Server）

[`windows/install-hub.ps1`](windows/install-hub.ps1) 在管理员 PowerShell 中运行：

```powershell
.\install-hub.ps1 -Exe .\fleet-hub.exe -PublicHost 203.0.113.7 -AdminUser admin
```

它会把 `fleet-hub.exe` 放到 `C:\ProgramData\agent-fleet\bin`，数据目录 `C:\ProgramData\agent-fleet\hub` 只允许 SYSTEM 和管理员访问；创建控制台账号；注册开机计划任务 `agent-fleet-hub`（以 SYSTEM 运行，失败每分钟重试）；在 Windows 防火墙放行 443；然后启动 Hub。云主机还要在云厂商的安全组里放行 TCP 443。脚本只用 `schtasks.exe` 和 `netsh`，不依赖 WMI。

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

日志写在数据目录的 `daemon.log`（路径见 `fleet-daemon doctor`）。Windows 上的计划任务用 `schtasks /XML` 注册，登录触发器写当前用户的 SID，不需要账号名解析。后台服务拿不到登录 shell 的 `PATH` 时，在 `policy.json` 里用 `extra_paths` 补上 Agent CLI 所在目录。
