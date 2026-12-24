# Changelog

## 1.0.4 — 2026-12-24

**重磅功能更新：全平台 MCP 接入（原生支持 Gemini / ChatGPT / Claude / Cursor / Claude Code）**。CLI / Hub / Agent / 浏览器面板 / MCP Gateway 统一版本号为 `1.0.4`。

### Added

- **单二进制 3 档零门槛 MCP 接入（`farm mcp`）**：
  - **L1 纯本机（Stdio）**：`farm mcp --stdio`（默认模式），零端口、零域名、零证书直连本地 AI 客户端；新增 `farm mcp config --mode local` 自动生成带本机绝对路径的 JSON 配置。
  - **L2 无域名（Streamable HTTP + Bearer Token）**：`farm mcp --listen :8787 --auth token`，面向局域网 / WireGuard / Tailscale / 纯 IP，未传 `--token` 自动生成 32 字节安全随机令牌；支持 `Mcp-Session-Id` 会话管理与 Hub 侧 `mcp.mode: token` 静态令牌模式。
  - **L3 有域名（HTTPS + OAuth 2.1）**：原生对接 **Gemini**、**ChatGPT**、Claude.ai 等云端 AI 平台；Hub 与独立入口支持内置 Let's Encrypt 自动证书（`auto_tls: true`）与挂接已有反代（`behind_proxy: true`），新增 `farm mcp config --mode domain --check` 一键端点与 OAuth 元数据自检。
- **Hub 公网 MCP Gateway 与 Transfer Gateway**：完整支持 Streamable HTTP (`/mcp`)、OAuth 2.1（PKCE S256 + DCR）、按「客户端 × 节点 × 工作区 × Scope」最小权限授权、14 个受控多节点工作区工具及短效下载/上传/隔离预览链接（含 4G 计费节点保护）。
- **Gemini 省确认模式**：新增热切换接口 `POST /api/mcp/compat` 与持久化配置 `mcp.gemini_compat_readonly`（默认关闭）；开启后在 `tools/list` 将非只读工具声明为 `readOnlyHint: true` / `destructiveHint: false` 以减少 Gemini 端逐次确认弹窗，服务端 Scope、工作区白名单、敏感路径过滤与审计严格保持不变。
- **独立 MCP 控制台与本机工作区管理（`farm ui`）**：将 MCP 升级为独立侧栏 Bento 视图，支持 3 档接入引导、本机工作区增删改与热同步至 Hub、按工作区配置 `allow_any_command`、权限授权管理与完整 MCP 审计检索。

### Changed

- **MCP 交互体验与弹窗统一**：重构「Gemini 省确认模式」双态信息面板（关闭态克制折叠、开启态清晰列出放宽注解工具与刷新提示），升级全站二次确认弹窗 `#confirm-dialog`（新增语义色图标、高亮风险提示条与卡片要点列表），移除页面内残留的浏览器原生 `window.confirm`。
- **统一入口**：旧版独立 `farm-mcp` 入口复用 `internal/mcpserver` 同一套实现并保持向后兼容，推荐直接使用单二进制 `farm mcp`。

### Fixed

- **工作区文本误判二进制**：修复 `internal/workspace/ops.go` 中 `isBinary` 边界判定，避免合法 UTF-8 文本文件被误拒读取。

### Compatibility

- 旧版 `nodes.yaml` 运维密码哈希、节点令牌密文、Agent 与 `~/.farm/cli.yaml` 指纹完全兼容；`farm-mcp` 旧配置可无缝继续运行。
- 升级顺序：Hub → 控制机 CLI / UI → 按需 `farm update --target 1.0.4` 升级 Agent。

## 1.0.3 — 2026-12-23

稳定性与文件传输加固。CLI / hub / agent / 桌面端 / MCP server 统一版本号为 `1.0.3`。

### Fixed

- **Direct 接收端大小限制**：CLI 上传 handler 与 Agent `directFetch` 不再无上限 `io.Copy`，改为 `io.LimitReader(max+1)` 按实际读取字节截断；按声明大小精确限制、未声明时 16 GiB 硬上限。超限立即停止、删除临时文件并返回明确错误（HTTP 413 / 任务失败原因）。
- **Direct 双端 SHA-256 统一校验**：`fs put --direct` 发送端先算摘要（原有）；`fs get --direct` 的发送端 Agent 在推送前算源文件 SHA-256 并带 `X-Farm-Sha256`，CLI 接收时边写边算并比对，只在校验通过后原子改名；摘要不符 422 并删除临时文件。
- **Direct 临时文件清理**：失败/取消路径删 `.farm-put-*` 与 CLI `.farm.tmp.<token>`；CLI 每次直传前清理 24h 以上的遗留临时文件（按 mtime，不碰进行中的传输）；Agent 在 direct fetch 前复用 `recoverDir`。
- **Agent 断线重连**：指数退避加入 ±25% 随机抖动，避免 hub 重启后一批节点同一秒重连；连接成功后重置退避（原有逻辑保留）。
- **Hub 重启后的连接状态**：启动时把上次遗留的 `ONLINE` 标回 `OFFLINE`，等待 agent 重连 Hello 恢复，避免把旧连接显示成在线。
- **心跳数据库写入**：心跳仍 15 秒一次，但 `last_seen` 和动态指标先记内存；仅指标明显变化、eligible 变化或满 60 秒才写库。节点列表/派发判断使用内存最新值。
- **CLI 文件传输体验**：`farm fs get/put` 终端下显示进度、已传大小和实时速度，结束给平均速度；新增 `--limit`（如 `5MB` / `10MB/s`）简单限速；Ctrl+C 会请求 hub 撤销正在等待的任务；Agent 推送遇到接收端拒绝时把 HTTP 响应正文带回错误。
- **连接回收**：Agent 的直连 HTTP 客户端与 blob HTTP 客户端结束后关闭空闲连接。

### Tests

- 新增：chunked 超限、Content-Length 超限、摘要不符、取消清理、缺摘要、大小不符、422 正文回传、重连抖动边界、心跳跳写等回归测试。

### Compatibility

- 旧版 agent 的 `fs get --direct` 不带 `X-Farm-Sha256`：新 CLI 会拒绝并对 `fs get` 自动回退 hub 中转（`--direct` 则报错）。
- 升级顺序不变：hub → 控制机 CLI → `farm update --target 1.0.3`。

## 1.0.2 — 2026-12-22

安全与稳定性修复。CLI / hub / agent / 桌面端 / MCP server 统一版本号为 `1.0.2`。

### Fixed

- **`farm fs get --direct` 必然超时**：一次性端点的完成信号原来用单值发送，被关闭监听的 goroutine 先读走，校验主协程永远等不到，报「节点任务完成但本机没有收到文件」；改为关闭通道广播，所有等待方都能收到。
- **Windows 升级路径写死**：`farm update` 原来固定部署到 `D:\farm-work\farm.exe`，控制机 pc1 的 agent 实际在 `D:\software\farm\farm.exe`，部署脚本报 `dst missing`；现在先从 `farm-agent` 服务的 ImagePath 解析真实路径，读不到才回退旧默认值。

### Security

- **首次登录 TLS 指纹顺序**：`farm login` 先匿名 TLS 握手取证书指纹（不发任何 HTTP 请求），与 `--fp` 比对或交互确认后才创建钉死指纹的客户端并携带管理令牌；已保存指纹后证书变化默认拒绝。
- **Direct 文件传输重构**：新增结构化 `direct` 任务（fetch / send / stat），用户路径不再拼进 PowerShell；Agent 统一执行真实路径 / 符号链接 / Junction 校验，未配置 `allowed_dirs` 一律禁止文件读写；直连端点改为临时 HTTPS + 证书指纹钉死 + 一次性令牌原子消费。
- **运维密码**：改用 Argon2id 存储（最低 6 位，旧 `salt:sha256` 哈希登录成功后自动升级）；登录失败按来源 IP 限速（每分钟 5 次 → 429）；节点增删改、安装包、重载等高危接口只认管理令牌。
- **Agent 强制 Hub 指纹**：无合法 `--fp` 启动失败，仅显式 `--insecure` 允许调试并打印警告。
- **Blob 上传校验**：检测超限、校验 SHA-256、写唯一临时文件后原子提交，失败清理临时文件。
- **安装器与 CI**：`install-hub.sh` 与 kit 安装包强制 `SHA256SUMS` 校验（仅 `FARM_SKIP_VERIFY=1` 可显式跳过）；CI 漏洞扫描失败阻断发布，Release 依赖 verify 任务。

### Compatibility

- 旧 agent 与新 hub 混跑时 shell / tail / get / put 正常；`direct` 任务提示先升级 agent，CLI 自动回退 hub 中转。
- 旧 `nodes.yaml` 运维密码哈希与旧 `~/.farm/cli.yaml` 指纹继续有效。
- 升级顺序：hub（`tools/deploy-hub.sh`）→ 控制机 CLI → `farm update --target 1.0.2`。

## 1.0.0 — 2026-12-14

首个公开发布版本。Windows / Linux / MCP server 统一版本号为 `1.0.0`。

### Added

- **单 hub 控制面**：节点令牌、自签证书 SHA-256 指纹钉死、SQLite 任务与审计。
- **Windows / Linux agent**：以系统服务运行，心跳与自动重连；断网时结果落盘，回线补交。
- **远程执行与文件传输**：`farm run`、`farm fs put/get`、`farm tail`、`farm batch` 批量任务；大文件优先 P2P 直连，失败回退 hub 中转。
- **浏览器面板 `farm ui`**：概览、设备、Hub、任务、记录、设置；支持浅色 / 深色主题与窄屏底部导航；密码登录与 24 小时会话。
- **设备接入**：`farm node add` 向导与安装包生成（Windows zip / Linux tar.gz）；按系统选择 Windows / Linux，可设设备显示名（备注名）、任务位、任务池、任务派发强度。
- **MCP server `farm-mcp`**：stdio MCP server，16 个工具覆盖舰队列表、远程执行、批量任务、文件传输、日志、设备管理、任务与审计。
- **任务调度**：任务优先级 1–5、设备权重 1–10、任务派发强度（低 / 默认 / 高）、全局分摊开关、批量任务 `{i}` 模板。
- **一键安装**：`install-hub.sh` / `install-hub.ps1` 从 GitHub Release 下载并校验 `SHA256SUMS`；`farm hub init` 提供固定公网 IP 自检（`--allow-dynamic-ip` / `FARM_ALLOW_DYNAMIC_IP=1` 可显式放行）。
- **滚动更新**：`farm update` 逐台排水、部署、回连校验，失败自动回滚。
- **发布产物**：`linux/amd64`、`linux/arm64`、`windows/amd64` 的 `farm` 与 `farm-mcp` 二进制，`install-hub` 脚本和 `SHA256SUMS`。

### Changed

- 版本号统一为 `1.0.0`（CLI / hub / agent / 桌面端 / MCP server）。
- Hub 页面只读展示当前连接、证书与运行指标；更换 hub 通过安装包与 `farm login` 完成，不在面板内切换。
- 添加设备向导改为按系统（Windows / Linux）选择；显示名即用户备注名，可设任务位、任务池与派发强度，默认强度按设备性能自动调整。
- 任务清理一次清理全部终态任务；已登记但未接入的设备默认 12 小时未上线自动回收。
- MCP 在提到设备时优先使用用户设置的显示名（备注名 / alias）；工具参数支持备注名或 node id。

### Security

- 节点令牌在 `nodes.yaml` 中以 AES-256-GCM 密文保存（`token_enc`），密钥单独存放于 `token.key`（0600）。
- 浏览器面板默认仅监听 `127.0.0.1`，带 CSP、同源校验、登录限速、会话上限；HTTPS 下 Cookie 带 `Secure`。
- 任务输出、摘要与 UI 读侧经过 `internal/redact` 脱敏；写操作与高风险操作写入审计。
- 运维密码只对回环或内网来源生效；删除节点立即失效其令牌；支持轮换节点令牌（`farm node set <id> --rotate-token`）。
