# 安全策略

## 支持范围

| 版本 | 状态 |
|---|---|
| 1.0.x | 当前维护 |

## 报告漏洞

**不要开公开 Issue。**

- 首选：仓库的 *Security → Report a vulnerability*（GitHub Private Vulnerability Reporting）。
- 备选：发邮件到维护者邮箱（见仓库 profile），标题以 `[farm security]` 开头。

请附：影响版本、复现步骤、影响面（能否越权执行 / 读取 / 横向移动）、你的环境（OS、直连 hub 还是经组网接入）。48 小时内确认，7 天内给出初步结论；修复发布后会在 CHANGELOG 记一条 `Security:`。

## 安全模型（先读这段）

Farm 支持两种网络形态，安全边界不同：

- **直连部署（不组网）**：任何能访问 hub `8710/tcp` 的客户端都可以发起 TLS 握手；身份安全依赖 TLS、每节点独立令牌和客户端固定的 hub 证书指纹。请用云安全组 / 防火墙限制来源，管理令牌只留在控制机。
- **组网部署（可选 EasyTier）**：在令牌校验前多一层私有 mesh，只有拿到 `network_name` + `network_secret` 的机器能进 `10.144.0.0/24`。mesh secret 是全网共享，泄露等于半个内网失守；但组网不是唯一防线，下面两层在两种形态下都有效。

无论是否组网：

1. **节点层：每节点独立令牌 + hub 证书指纹钉死**。agent 只主动出站，不开入站端口；hub 用 TLS 自签证书，agent 首次连接即固定 SHA-256 指纹，防中间人。
2. **目录层：`allowed_dirs`**。只管 `fs get/put`、`tail`、`--cwd` 的落点。

**执行层没有沙箱。** agent 以 `LocalSystem`（Windows）/ `root`（Linux）运行，`shell` 子命令等于把本机管理员权限交出去。高危命令需要显式 `--yes`，且全部写入审计；但这是**防误操作**，不是防恶意。能拿到节点令牌的人，等价于能在那台机器上以管理员身份执行任意命令。

## 默认安全姿态

- `farm ui` 默认只监听 `127.0.0.1`；登录后即为完全权限，没有只读模式。非回环部署必须显式给 token 与 Host 白名单。
- hub 托管的 `/ui` 默认**关闭**，打开需要显式开关 + 访问口令。
- 管理令牌只在启动时打印一次；UI 会话 Cookie 为 `HttpOnly` + `SameSite=Strict`。
- `nodes.yaml` 权限 `0600`，目录 `0700`；节点令牌在 `nodes.yaml` 里是 AES-256-GCM 密文（`token_enc`），
  密钥单独存在 `token.key`（0600）。
- 所有任务输出、任务摘要、UI 读侧经过 `internal/redact` 脱敏；`jobs.cmd` 与 agent 本地日志仍是原文，操作时不要贴进对话。
- 关闭不再用的节点：`farm node rm <id>` 会让令牌立刻失效。

## 部署加固清单

- [ ] 换掉默认管理员令牌，并只存在 `~/.farm/cli.yaml`（0600）。
- [ ] `nodes.yaml` 与 `state_dir` 只允许 root 读；不要把整个 `state_dir` 打进备份镜像。
- [ ] 不要把 mesh secret 提交进仓库；组网密钥只留在 hub 的 `nodes.yaml`。
- [ ] 不组网时只对外开放 `8710/tcp`；使用 EasyTier 组网时按其要求只开放 `11010/11011`；不要额外暴露 UI 端口。
- [ ] 定期 `farm audit` 看 `submit_rejected` / `danger_blocked` / `node_*`。
- [ ] 离职/换机：`farm node set <id> --rotate-token`，再 `farm node rm <id>`。
- [ ] 开启 `--log info` 以上，保留 journald/事件日志。

## 已知边界

- 单一管理员令牌，没有多用户/RBAC；谁拿到它谁是管理员。
- 审计库对 hub 本机 root 可读可改；要防内部人需要外部日志汇聚。
- 节点令牌在 `nodes.yaml` 中虽是密文，agent 侧仍是明文（服务参数里），本机管理员可取；`nodes.yaml` 与
  `token.key` 一起泄露也等同于明文。
- 组网 mesh secret 是全网共享，无法按节点吊销；泄露只能整网换 secret。
- `shell` 不受 `allowed_dirs` 限制，这是设计，不是缺陷。
