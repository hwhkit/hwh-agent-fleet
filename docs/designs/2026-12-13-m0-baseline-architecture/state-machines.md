---
title: agent-fleet 状态机规范（M0 标准基线）
category: design
date: 2026-12-13
status: active
milestone: M0
---

# 状态机规范

所有状态机都以**声明式表**的形式定义在 `proto/states.go`。Hub、Daemon、Runner 用同一份表校验迁移，本页下半部分的图和表由 `go run ./cmd/fsmdoc` 从代码生成；`TestStateMachineDocsInSync` 在两者不一致时让测试失败。

## 1. 总览

| 状态机 | 实体 | 由谁推进 | 持久化位置 |
|---|---|---|---|
| **Session** | 会话 | Hub：`pending` 与送达前取消；Node（runner）：其余全部 | Hub `sessions`；节点 `sessions/<id>/meta.json` |
| **Command** | 指令 | Hub，依据节点的传输 ack 与 `command.*` 事件 | Hub `commands`；节点 `inbox.json` |
| **Approval** | 审批 | Hub 落库；用户或节点策略/超时决定，先到先得 | Hub `approvals` |
| **NodeAdmin** | 节点管理状态 | 操作员 | Hub `nodes.admin_state` |
| **DaemonConnection** | 节点到 Hub 的连接 | Daemon 本地 | 仅内存 |
| **EnrollToken** | 纳管令牌 | Hub | Hub `enroll_tokens` |
| **DaemonUpgrade** | 自更新 | Daemon 本地，事件上报 | 节点 `upgrade.json`；Hub `nodes` 字段 |

## 2. 通用规则

1. **非法迁移**：`Machine.Check(from, to)` 返回 `*TransitionError`。API 层把它映射为 `409 invalid_transition`。
2. **自迁移不是迁移**：重复上报当前状态视为无操作（幂等重放的自然结果）。
3. **版本号**：Session 每次迁移 `state_version + 1`（由节点分配，Hub 在 `pending` 阶段使用 0）。Hub 丢弃 `version ≤ 当前值` 的上报，用于消除重放和乱序。
4. **权威冲突**（详见 protocol.md §6）：对节点权威的状态，若上报迁移非法，Hub **仍然采纳**节点状态并记录 `anomaly` 审计项——节点代表执行事实，Hub 只负责暴露异常，不拒绝事实。
5. **终态**：终态不得有出边（`NewMachine` 在初始化时会 panic）。“重新开始”永远意味着创建新实体（新会话、新指令、新令牌）。
6. **派生而非存储**：注意力分桶（`AttentionOf`）、Dispatch 聚合状态都从 Session 状态派生，不单独存状态。

## 3. 跨状态机的联动

| 触发 | Command | Session | Approval |
|---|---|---|---|
| 派发创建 | `queued` | `pending` | — |
| 节点持久化指令并 ack | `queued → delivered` | — | — |
| 节点接受 `session.start` | `delivered → accepted` | `pending → starting` | — |
| runner 启动，首回合开始 | `accepted → completed` | `starting → running` | — |
| 节点拒绝（policy / 不支持） | `delivered → rejected` | `pending → failed` | — |
| 节点离线期间指令过期 | `queued → expired`（以 `noop` 占位） | `pending → failed` | — |
| 送达前用户停止 | `queued → canceled`（以 `noop` 占位） | `pending → stopped` | — |
| Agent 请求权限（gated） | — | `running → awaiting_approval` | 新建 `pending` |
| Agent 请求权限（full_auto） | — | 保持 `running` | 新建后立即 `approved(decided_by=policy)` |
| 用户审批 | 新 `approval.decide` 指令走完整生命周期 | `awaiting_approval → running` | `pending → approved/denied` |
| 等待审批时中断/停止/丢失 | — | `→ idle / stopping / lost` | `pending → canceled` |
| 回合结束 | — | `running → idle`（成功/中断）或 `→ failed` | — |
| 机器重启，回合进行中 | — | `running → lost`（daemon 启动扫描时上报） | 未决审批 `→ canceled` |
| 用户恢复 | `session.resume` 指令 | `lost → starting → running` | — |

## 4. 各状态机详图

<!-- fsm:generated:begin (do not edit; run `go run ./cmd/fsmdoc`) -->

### Session

Managed sessions start in `pending`; observed (passively discovered) sessions start in `idle` or `running`. Interrupt ends the current turn and returns to `idle` with outcome `interrupted`.

```mermaid
stateDiagram-v2
  [*] --> pending
  [*] --> idle
  [*] --> running
  pending --> starting : command.accepted
  pending --> failed : command rejected / expired
  pending --> stopped : user stop before delivery
  starting --> running : runner up, first turn started
  starting --> failed : spawn / policy error
  starting --> lost : runner died
  running --> awaiting_approval : approval.requested
  running --> awaiting_input : agent asks user
  running --> idle : turn.completed success / interrupted
  running --> failed : turn.completed error
  running --> stopping : session.stop
  running --> lost : runner died mid-turn
  awaiting_approval --> running : approval decided
  awaiting_approval --> idle : session.interrupt
  awaiting_approval --> stopping : session.stop
  awaiting_approval --> lost : runner died
  awaiting_input --> running : session.send
  awaiting_input --> idle : session.interrupt
  awaiting_input --> stopping : session.stop
  awaiting_input --> lost : runner died
  idle --> running : session.send / observed activity
  idle --> stopping : session.stop
  failed --> running : session.send (retry)
  failed --> stopping : session.stop
  lost --> starting : session.resume
  lost --> stopped : session.stop
  stopping --> stopped : runner exited
  stopped --> [*]
```

| From | To | Trigger |
|---|---|---|
| `pending` | `starting` | command.accepted |
| `pending` | `failed` | command rejected / expired |
| `pending` | `stopped` | user stop before delivery |
| `starting` | `running` | runner up, first turn started |
| `starting` | `failed` | spawn / policy error |
| `starting` | `lost` | runner died |
| `running` | `awaiting_approval` | approval.requested |
| `running` | `awaiting_input` | agent asks user |
| `running` | `idle` | turn.completed success / interrupted |
| `running` | `failed` | turn.completed error |
| `running` | `stopping` | session.stop |
| `running` | `lost` | runner died mid-turn |
| `awaiting_approval` | `running` | approval decided |
| `awaiting_approval` | `idle` | session.interrupt |
| `awaiting_approval` | `stopping` | session.stop |
| `awaiting_approval` | `lost` | runner died |
| `awaiting_input` | `running` | session.send |
| `awaiting_input` | `idle` | session.interrupt |
| `awaiting_input` | `stopping` | session.stop |
| `awaiting_input` | `lost` | runner died |
| `idle` | `running` | session.send / observed activity |
| `idle` | `stopping` | session.stop |
| `failed` | `running` | session.send (retry) |
| `failed` | `stopping` | session.stop |
| `lost` | `starting` | session.resume |
| `lost` | `stopped` | session.stop |
| `stopping` | `stopped` | runner exited |

### Command

Canceled/expired commands keep their cseq; the hub sends a `noop` in their place so the stream stays gap-free.

```mermaid
stateDiagram-v2
  [*] --> queued
  queued --> delivered : node ack >= cseq
  queued --> canceled : user cancel
  queued --> expired : deadline passed
  delivered --> accepted : command.accepted
  delivered --> rejected : command.rejected
  delivered --> completed : command.completed (instant apply, e.g. noop)
  accepted --> completed : command.completed
  accepted --> failed : command.failed
  completed --> [*]
  failed --> [*]
  rejected --> [*]
  expired --> [*]
  canceled --> [*]
```

| From | To | Trigger |
|---|---|---|
| `queued` | `delivered` | node ack >= cseq |
| `queued` | `canceled` | user cancel |
| `queued` | `expired` | deadline passed |
| `delivered` | `accepted` | command.accepted |
| `delivered` | `rejected` | command.rejected |
| `delivered` | `completed` | command.completed (instant apply, e.g. noop) |
| `accepted` | `completed` | command.completed |
| `accepted` | `failed` | command.failed |

### Approval

First writer wins at the hub; a late decision gets 409 conflict.

```mermaid
stateDiagram-v2
  [*] --> pending
  pending --> approved : user / policy approve
  pending --> denied : user deny
  pending --> expired : timeout
  pending --> canceled : session left awaiting_approval
  approved --> [*]
  denied --> [*]
  expired --> [*]
  canceled --> [*]
```

| From | To | Trigger |
|---|---|---|
| `pending` | `approved` | user / policy approve |
| `pending` | `denied` | user deny |
| `pending` | `expired` | timeout |
| `pending` | `canceled` | session left awaiting_approval |

### NodeAdmin

Presence (`online`/`offline`) is a separate field driven by heartbeats, not part of this machine.

```mermaid
stateDiagram-v2
  [*] --> active
  active --> cordoned : operator cordon
  cordoned --> active : operator uncordon
  active --> revoked : operator revoke
  cordoned --> revoked : operator revoke
  revoked --> [*]
```

| From | To | Trigger |
|---|---|---|
| `active` | `cordoned` | operator cordon |
| `cordoned` | `active` | operator uncordon |
| `active` | `revoked` | operator revoke |
| `cordoned` | `revoked` | operator revoke |

### DaemonConnection

Backoff is exponential 1s→60s with ±20% jitter; `rate_limited` rejects honour retry_after_sec.

```mermaid
stateDiagram-v2
  [*] --> disconnected
  disconnected --> dialing : start
  dialing --> handshaking : websocket open
  dialing --> backoff : dial error
  handshaking --> syncing : hello.ok
  handshaking --> backoff : hello.reject (retryable) / timeout
  handshaking --> revoked : hello.reject revoked
  syncing --> ready : outbox replay caught up
  syncing --> backoff : connection lost
  ready --> backoff : connection lost / heartbeat miss
  ready --> disconnected : shutdown
  dialing --> disconnected : shutdown
  handshaking --> disconnected : shutdown
  syncing --> disconnected : shutdown
  backoff --> dialing : timer fired
  backoff --> disconnected : shutdown
  revoked --> [*]
```

| From | To | Trigger |
|---|---|---|
| `disconnected` | `dialing` | start |
| `dialing` | `handshaking` | websocket open |
| `dialing` | `backoff` | dial error |
| `handshaking` | `syncing` | hello.ok |
| `handshaking` | `backoff` | hello.reject (retryable) / timeout |
| `handshaking` | `revoked` | hello.reject revoked |
| `syncing` | `ready` | outbox replay caught up |
| `syncing` | `backoff` | connection lost |
| `ready` | `backoff` | connection lost / heartbeat miss |
| `ready` | `disconnected` | shutdown |
| `dialing` | `disconnected` | shutdown |
| `handshaking` | `disconnected` | shutdown |
| `syncing` | `disconnected` | shutdown |
| `backoff` | `dialing` | timer fired |
| `backoff` | `disconnected` | shutdown |

### EnrollToken

Single use unless created with max_uses > 1 (V0.7): it then stays active until its last use. The hub stores only SHA-256(token).

```mermaid
stateDiagram-v2
  [*] --> active
  active --> used : POST /v1/enroll succeeded
  active --> expired : ttl passed
  active --> revoked : operator revoke
  used --> [*]
  expired --> [*]
  revoked --> [*]
```

| From | To | Trigger |
|---|---|---|
| `active` | `used` | POST /v1/enroll succeeded |
| `active` | `expired` | ttl passed |
| `active` | `revoked` | operator revoke |

### DaemonUpgrade

The previous binary is kept until `committed`; probation failure restores it.

```mermaid
stateDiagram-v2
  [*] --> idle
  idle --> downloading : node.upgrade command
  downloading --> verifying : download complete
  downloading --> failed : download error
  verifying --> staged : signature ok
  verifying --> failed : bad hash / signature
  staged --> restarting : no blocking work
  staged --> failed : swap error
  restarting --> probation : new daemon started
  restarting --> rolled_back : new daemon failed to start
  probation --> committed : reached ready in window
  probation --> rolled_back : probation timeout / crash
  committed --> idle : done
  rolled_back --> idle : done
  failed --> idle : done
```

| From | To | Trigger |
|---|---|---|
| `idle` | `downloading` | node.upgrade command |
| `downloading` | `verifying` | download complete |
| `downloading` | `failed` | download error |
| `verifying` | `staged` | signature ok |
| `verifying` | `failed` | bad hash / signature |
| `staged` | `restarting` | no blocking work |
| `staged` | `failed` | swap error |
| `restarting` | `probation` | new daemon started |
| `restarting` | `rolled_back` | new daemon failed to start |
| `probation` | `committed` | reached ready in window |
| `probation` | `rolled_back` | probation timeout / crash |
| `committed` | `idle` | done |
| `rolled_back` | `idle` | done |
| `failed` | `idle` | done |

### Terminal

A remote shell or an agent's login command in a PTY on a node. Best effort: it lives only while both the console and the node are connected; the close reason and exit code say how it ended (for a login: exit 0 = logged in).

```mermaid
stateDiagram-v2
  [*] --> opening
  opening --> open : node started the PTY
  opening --> closed : refused by policy / failed to start / node offline
  open --> closed : program exited / operator closed / idle 15 min / disconnected / login timeout
  closed --> [*]
```

| From | To | Trigger |
|---|---|---|
| `opening` | `open` | node started the PTY |
| `opening` | `closed` | refused by policy / failed to start / node offline |
| `open` | `closed` | program exited / operator closed / idle 15 min / disconnected / login timeout |

<!-- fsm:generated:end -->
