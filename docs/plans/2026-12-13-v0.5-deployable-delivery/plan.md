---
title: V0.5 开箱交付：部署即可用
category: plan
date: 2026-12-13
status: done
milestone: V0.5
---

# V0.5 开箱交付

> **状态：已完成，已发版 `v0.5.0`。** 已在参考机器（Windows Server 2025，AWS）上部署 Hub 和节点并连通，控制台能看到本机 Claude 会话的对话内容。从公网访问还需要在云安全组放行 TCP 443，这一步不在本机能控制的范围内。

## 目标

部署 Server（Hub）并配置账号后直接可用；在用户自己的机器上装好控制端（daemon），两者连通，登录控制台就能看到这台机器上的 Agent 对话。

## 范围与验收

| 项 | 内容 | 验收 |
|---|---|---|
| 账号登录 | `operators` 表（PBKDF2-SHA256）；`POST /v1/api/login` / `logout`；登录令牌 7 天过期，改密码吊销；按 IP 限流；`fleet-hub user` 与 `FLEET_ADMIN_USER/PASSWORD` | `store` 单测 + e2e `checkLogin`；浏览器实测错误密码提示与登录 |
| 内置 HTTPS | `-tls-listen`，未给证书时按 `-tls-hosts` 生成自签证书 | 本机 `https://127.0.0.1/healthz` 可达 |
| 对话同步 | `Transcriber` 可选接口；Claude 读 transcript；daemon 按字节偏移增量上报（每次 ≤200 行），Hub 按 `(session, pos)` 去重存 `observed_messages`；`GET /sessions/{id}/transcript`；GUI 抽屉展示，默认看板显示最近 24 小时的本机会话 | Claude 单测 + e2e 追加行场景；真机同步 31 个会话 |
| Windows 部署 | `deploy/windows/install-hub.ps1`（schtasks XML、netsh、数据目录 ACL）；daemon 计划任务改用 `schtasks /XML` + 用户 SID | 真机安装，开机任务运行中 |
| 同机纳管 | 通过回环地址纳管的节点保留本机地址，不受公网自签证书影响 | 真机节点在线 |

## 遗留

- 远端 Windows 节点对自签证书的信任：建议用域名 + 正式证书。
- 控制台内修改密码、多账号管理界面：当前用 `fleet-hub user` 命令。
