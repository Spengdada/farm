# Changelog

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
