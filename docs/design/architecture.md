# 架构

## 一张图

```mermaid
flowchart LR
    A[agent A] <-->|HTTPS/WS + 节点令牌| H[hub<br/>SQLite]
    B[agent B] <-->|HTTPS/WS + 节点令牌| H
    H -->|HTTPS + 管理令牌| C[CLI / farm ui]
```

- **只有 agent 主动出站**：agent 连 hub 的 `/v1/agent/ws`，不开任何入站端口。
- **hub 单点**：一个 hub 一份 SQLite；多 hub 不共享状态，所以默认单 hub。
- **CLI 与 UI 都只是 HTTP 客户端**：`internal/cli` 不 import `hub`，UI 不碰数据库。

## 组件

| 包 | 职责 |
|---|---|
| `internal/protocol` | 帧格式、消息类型、WS 连接与 ping/pong。不认识 hub/agent |
| `internal/hub` | 路由、派发、blob 中转、证书、高危门禁、TTL 回收、节点管理 |
| `internal/agent` | 拨号、指纹校验、心跳、执行、断网 spool |
| `internal/storage` | SQLite 单写协程、迁移、任务五态机、审计 |
| `internal/cli` | 命令行与 REST 客户端、`--json`、指纹校验 |
| `internal/ui` | 网页面板，静态资源内嵌，只走 cli 客户端 |
| `internal/kit` | 生成安装包（zip / tar.gz） |
| `internal/pathx` `safepath` `acl` | 路径归一 / 真实路径 / 文件权限 |

## 一次任务的生命周期

```
queued ──claim──▶ running ──exit 0──▶ done
   │                 │
   │                 ├─exit≠0──────▶ failed
   │                 ├─timeout─────▶ failed(timeout)
   │                 └─agent 掉线──▶ unknown
   └─超时未认领──────────────────▶ failed(no_data)
```

- `unknown` **永不自动重试**，只能 `farm job resolve` 人工定论。
- `request_id` 有 partial unique index，重试同一个请求不会产生两条任务。
- 槽位真相在库里（`nodes.active_slots` 是实时子查询），不是缓存。

## 通信

- WebSocket over TLS，Bearer 令牌每节点一个；帧上限 8 MB，文件分片 256 KB。
- 心跳 15 s；hub 每 25 s 发 WS ping；读超时 90 s 由 pong 续期。
- 文件传输双路：≥2 MB 默认 P2P 直连（CLI 起一次性 HTTPS 端点、远端主动拉/推，两边都不用开入站；接收端按声明大小限读 + SHA-256 校验），25 s 连不上回退 hub 的 `blob` 中转；`--no-direct` 强制走 hub。`--limit 5MB` 可限速。

## 权限分层

1. **网络层**：组网 mesh（`10.144.0.0/24`，直连部署可跳过），拿到 secret 才能进。
2. **节点层**：节点令牌 + hub 证书指纹钉死。
3. **目录层**：`allowed_dirs` 管 `fs`/`tail`/`cwd`。
4. **执行层**：**无沙箱**。`shell` 以 LocalSystem/root 跑，高危命令要 `--yes` 并进审计。

## 目录约定

```
cmd/farm/          入口：hub / agent / ui / CLI 分发
internal/          实现
docs/guide/        部署、接入、快速开始
docs/design/       架构、安全
tools/             安装、部署脚本
```
