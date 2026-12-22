# 安全设计

## 资产与威胁

要保护的东西，按重要性：

1. **节点令牌** —— 持有者可以在对应机器上以管理员身份执行任意命令。
2. **mesh secret**（启用组网时）—— 持有者可以加入 `10.144.0.0/24`，看到并访问所有节点。
3. **管理令牌** —— 持有者可以增删节点、下发任务、读审计。
4. **任务输出与审计** —— 可能含路径、主机名、业务数据。

主要威胁：

- 内网/互联网上的扫描器（hub 暴露在公网时）
- 拿到一台工位机的攻击者横向移动到 hub
- 配置文件/备份泄露（`nodes.yaml`、仓库误提交）
- 浏览器侧攻击（CSRF、DNS rebinding、XSS）
- 误操作：危险命令、删错节点

**不在防护范围**：hub 本机 root、已拿到管理员令牌的人、组网组件本身的 0day。

## 信任边界

```
[CLI / Web UI / MCP] ── HTTPS + 管理员令牌 ──▶ hub:8710
[agent] ── 出站 WSS + 节点令牌 + 证书指纹 ──▶ hub:8710
（可选）EasyTier mesh 10.144.0.0/24 只提供私有可达性，不是强制网络层
```

- 没有 CA、没有 OAuth、没有目录服务；身份信任来自**节点令牌 + 固定的 hub 证书指纹**，启用组网时再加 mesh secret。
- agent 只出站；hub 不主动连 agent。
- UI 是独立进程，只监听回环；远程访问靠 SSH 隧道或显式 `--allow-host`。

## 令牌处理

- 节点令牌 32 字节随机（64 hex），**每节点独立**。
- `nodes.yaml` 里存 `token_enc`：AES-256-GCM，密钥在 `token.key`（0600）。
  - 配置文件泄露 ≠ 令牌泄露；但 `token.key` 和配置一起泄露就等同于明文。
  - 轮换：`farm node set <id> --rotate-token`，旧令牌立刻失效。
- 管理令牌只在 `farm hub init` 时打印一次；CLI 存在 `~/.farm/cli.yaml`（0600）。
- 运维密码是管理令牌之外的第二凭据：`farm hub passwd --set` 写 `operator_password_hash`（Argon2id，最低 6 位；旧 `salt:SHA-256` 哈希在登录成功后自动升级），REST 管理接口接受它，但只对 `10.144.0.0/24` 或本机回环来源生效。登录失败按来源 IP 限速（每分钟 5 次失败后返回 429，窗口到期自动恢复）；节点增删改/改名/安装包/重载/分摊开关/GC/resolve 等高危接口只认管理令牌。轮换管理令牌、改运维密码只认原管理令牌。
- 比较全部用常量时间（`internal/secure.Equal`）。

## 传输

- hub 强制 TLS 1.2+，证书自签，agent 首次连接固定 SHA-256 指纹（`--fp`）。
- 指纹变化 = 拒绝连接；换证书必须重新出包。
- WebSocket 帧有大小上限；blob 分片 256 KB，整体有水位限制。
- 直连传输：CLI 临时起一个只服务单文件的 HTTPS 端点（一次性随机令牌 + 临时证书指纹钉死），10 分钟（>1 GB 按体积放宽，上限 6 h）自动关闭。接收端按声明大小精确限制（未声明 16 GiB 硬上限）并用 `LimitReader(max+1)` 按实际读取截断；写入过程同步算 SHA-256，校验通过才原子落盘。Agent 用 `safepath` 做真实路径终审，`allowed_dirs` 空=禁止。

## 网页面板

- 默认 `127.0.0.1`；登录后即为完全权限，没有只读模式。非回环部署必须显式给 token 与 Host 白名单。
- 登录：`/login` 输入访问密码，换 24 小时会话 Cookie（`HttpOnly` + `SameSite=Strict`，HTTPS 下加 `Secure`）。密码首次启动自动生成（至少 6 位），存在 `~/.farm/ui-password`（0600 / Windows ACL），用 `farm ui password` 查看；启动时仍兼容一次性 `?t=<token>` 链接。
- 会话表落在同目录 `ui-sessions.json`，只存 token 的 SHA-256（Windows ACL / Unix 0600）；`farm ui` / `farm-ui` 服务重启后仍保持登录。会话上限 32，过期自动清理；退出登录立即删除落盘会话，改密码后下次启动旧会话整体失效。登录失败按 IP 限速（5 次/分钟 → 429）。
- 所有写请求校验 `Origin` 与 `Host` 同源；`Host` 白名单防 DNS rebinding。
- 响应头：CSP（`default-src 'self'`、禁内联脚本）、`X-Frame-Options: DENY`、`nosniff`、`no-referrer`。
- 前端不用 `innerHTML` 拼用户数据；下载安装包走 Cookie 认证，不把令牌写进 URL。
- 删除节点必须手打节点 id 才能提交；删除后令牌立即失效，历史任务与审计保留。
- Hub 页只读；「更换 Hub」抽屉只按当前系统生成 `install-hub` 命令、`farm login` 命令和安装包下载链接，
  不在面板内切换或改写 `~/.farm/cli.yaml`。更换 hub 需在新机器装好 hub 后，在控制机用命令行
  `farm login`（非回环地址只允许 https，证书指纹先探测再确认），再重启 `farm ui`。
- `farm ui --config <path>` 可指向另一份 cli.yaml，便于隔离测试环境。

## 审计与脱敏

- 所有任务、节点变更、令牌轮换、安装包生成都写 `audit_logs`。
- 输出落盘、任务摘要、日志读取、UI 读侧都过 `internal/redact`（令牌、私钥块、常见 secret 形态）。
- 审计保留 180 天（可配），`farm audit` 可按节点/动作/来源/时间过滤。

## 危险操作

- `shell` 无沙箱：高危命令（`reboot`、`dd`、`DROP TABLE`、`Format-Volume`…）需要显式 `--yes`，并在审计里留痕。
- `unknown` 任务只能人工 `resolve`，系统不自动重跑。
- 删节点前会提示：agent 服务需要自己卸载。

## 部署检查清单

见 [SECURITY.md](../../SECURITY.md) 的「部署加固清单」。最少要做这四件：

1. 换掉默认管理员令牌，只存 `~/.farm/cli.yaml`。
2. `nodes.yaml` + `token.key` 分开备份，权限 0600。
3. 面板不要直接暴露公网；远程用 SSH 隧道。
4. 定期看 `farm audit` 的 `submit_rejected` / `danger_blocked` / `node_*`。
