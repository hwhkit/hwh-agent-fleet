---
title: V0.6 加固与发布：冗余清理、网络与资源整改、SCRAM 登录、Makefile 与 GitHub Release
category: plan
date: 2026-12-13
status: done
milestone: V0.6
---

# V0.6 加固与发布

> **状态：已完成，已发版 `v0.6.0`**（工作分支 `chore/v0.6-cleanup-release` → `feat/v0.6-console-redesign`，基于 `v0.5.0`）。按三轮迭代推进，外加安全整改与控制台重做。

## 第一轮：冗余清理

| 项 | 处理 |
|---|---|
| 本地构建产物 `dist/` | 删除（已在 `.gitignore`，由 `make dist` 重新生成） |
| `deploy/build.sh` | 由 `Makefile` 的 `dist` 目标取代，删除 |
| 已合入 `main` 的本地工作分支 `feat/v0.1`–`feat/v0.5`、`docs/merge-architecture-review` | 删除（远端分支按 docs/README.md §二.4 的清理规则，需维护者确认后删除） |
| 状态过期的文档 | M0 评审、M0.5 修订案改为 `archived`；M0.5 路线图改为 `superseded` 并填 `superseded_by` |
| 死代码 | 全量扫描函数引用：没有未被引用的函数，不做删除 |

## 安全整改：登录改为 SCRAM-SHA-256

V0.5 的登录请求体是 `{username, password}`，虽然走 HTTPS，但密码明文到达 Hub；自签证书被用户点过警告后，中间人即可拿到密码。改为 RFC 5802 / 7677 的 SCRAM-SHA-256（`proto/scram.go`，用 RFC 7677 测试向量校验）：

- 浏览器用 WebCrypto 做 PBKDF2-HMAC-SHA256（600,000 次）得到一次性证明，**密码不经过网络**；
- Hub 只存 `StoredKey` / `ServerKey`，不是密码等价物，库泄露不能直接登录；
- 质询单次有效、60 秒过期，内存中最多 4096 个，抓包重放无效；
- Hub 回传 `server_signature`，浏览器验证通过才接受令牌（双向认证）；
- 未知账号返回同形质询（按进程密钥派生的稳定假盐），不暴露账号是否存在；
- V0.5 的 PBKDF2 哈希就是 SCRAM 的 SaltedPassword，Hub 启动时原地转换，原密码继续可用。

## 第二轮：网络连接与资源整改

两路独立审查（Hub 侧、节点侧）共 36 项，按影响分级处理。

**Hub**

| 问题 | 处理 |
|---|---|
| Hub 重启后节点永远显示在线 | 启动时把全部节点置为离线并写 `changes`；捕获 SIGTERM；`BaseContext` 让信号能结束 WebSocket 处理器，退出前等待它们记录离线 |
| 首次清理大量历史事件时阻塞整个 Hub | 分批删除（每批 5000 行） |
| 表无限增长 | 过期/吊销的令牌定期清理；即使事件永久保留也清理幂等键 |
| 观测会话挤掉托管会话（列表上限 1000） | 托管会话优先排序，上限 2000；`sessions(updated_at)` 加索引 |
| 观测对话只显示最早 2000 行且每 15 秒全量重拉 | 首屏取最新的行，之后按偏移增量拉取 |
| 节点 WebSocket 每连接常驻约 1.2 MB 压缩缓冲（认证前就分配） | 改为无上下文接管压缩；未认证握手并发上限 64 |
| HTTP 无空闲超时、请求体超限被静默截断 | `IdleTimeout`、`MaxHeaderBytes`；`MaxBytesReader` 超限返回明确错误 |
| 关闭/吊销旧连接同步等待关闭握手（死连接最多卡 10 秒） | 异步关闭 |
| 每次提交都 fsync | WAL 下改 `synchronous=NORMAL`（进程崩溃不丢数据） |
| 标记已读会改写观测会话的活动时间 | 观测会话保留原生活动时间 |
| GUI 退出登录后重连定时器仍在请求 | 重连按代际取消，退出即停止 |

**节点**：见 CHANGELOG v0.6.0（运行器崩溃后会话卡死、发件箱无上限、重传风暴、超长输出行挂起、观测全量重扫、失败时偏移仍前进、空闲轮询、握手超时、每次 ack 一次 fsync、日志轮转、SIGTERM 等）。

**暂不处理（记录在案）**：SQLite 读写分池（需要改动全部读路径，收益在百节点规模才明显）；`changes` 表按下限游标裁剪（需配合 GUI 快照回退）；反向代理后的真实客户端 IP；节点信任自签证书（建议正式域名证书）。

## 第三轮：部署与发布

| 项 | 内容 |
|---|---|
| `Makefile` | `help` / `build` / `fmt` / `fmt-check` / `vet` / `test` / `check` / `fsmdoc` / `run-hub` / `dist` / `release` / `publish` / `clean` |
| `.github/workflows/ci.yml` | 每次推送与 PR：Linux + Windows 上 vet 和全量测试，Linux 上 gofmt 检查与 `make dist` 打包（产物保留 7 天） |
| `.github/workflows/release.yml` | 推送 `v*` Tag：`make check`、`make dist`，以 CHANGELOG 对应章节为说明创建 GitHub Release；带后缀的 Tag 标为预发布 |
| `deploy/install.sh` / `deploy/install.ps1` | 一行命令下载最新正式版，SHA256 校验后安装，无需管理员权限 |

## 控制台重新设计

按用户反馈重做 Web 控制台：左侧对话列表、顶部筛选（状态分段控件 + 下拉，去掉计数）、中间对话内容、右侧功能列表与详情，参照桌面端 Agent 应用，遵循 Apple 设计规范（系统字体与字距、材质、浅色/深色、减少动态效果等辅助功能偏好）。详见 `gui/README.md`。

## 验收

- [x] `gofmt -l .`、`go vet ./...`、`go test ./...` 全绿（含新增 SCRAM、迁移、在线状态重置、分批清理、对话分页测试与 e2e 登录重放场景）
- [x] 浏览器实测：错误密码被拒，正确密码登录成功，登录请求体不含密码
- [x] 推送分支后 CI 通过（Linux + Windows 测试、`make dist` 打包）；打 `v0.6.0` Tag 由 Actions 自动发布 Release
- [x] 参考机器上的 Hub 升级到 V0.6，原账号密码可直接登录（V0.5 哈希自动转换）
