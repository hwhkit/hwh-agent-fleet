# deploy（M1）

计划包含以下内容：

- `hub/docker-compose.yml`：在 Hub 前面放 Caddy 自动签发 TLS，数据卷挂载 SQLite 文件。
- 用户态自启动模板，不需要 root：
  - Linux：`systemd/agent-fleet.service`（安装到 `~/.config/systemd/user/`，需要 `loginctl enable-linger`）
  - macOS：`launchd/com.agent-fleet.daemon.plist`（放在 `~/Library/LaunchAgents/`）
  - Windows：注册一个“用户登录时”触发的计划任务（`schtasks /SC ONLOGON`）
- 一键纳管脚本 `install.sh` 和 `install.ps1`：下载 daemon、校验签名、执行 `fleet-daemon enroll --hub … --token …`、安装自启动。
