# Changelog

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
