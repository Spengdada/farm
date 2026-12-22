<h1 align="center">Farm 1.0.2</h1>

<p align="center">
  <strong>一台电脑 + 一个 AI，控制你加入的所有设备。</strong><br>
  内置 MCP · 自动任务调度 · 约 15 MB 单二进制 · Windows / Linux
</p>

---

### 下载

| 文件 | 适用 |
| --- | --- |
| [`farm-linux-amd64`](https://github.com/Spengdada/farm/releases/download/v1.0.2/farm-linux-amd64) | Linux x86_64 |
| [`farm-linux-arm64`](https://github.com/Spengdada/farm/releases/download/v1.0.2/farm-linux-arm64) | Linux ARM64 |
| [`farm-windows-amd64.exe`](https://github.com/Spengdada/farm/releases/download/v1.0.2/farm-windows-amd64.exe) | Windows x86_64 |
| [`farm-mcp-linux-amd64`](https://github.com/Spengdada/farm/releases/download/v1.0.2/farm-mcp-linux-amd64) | MCP server · Linux |
| [`farm-mcp-windows-amd64.exe`](https://github.com/Spengdada/farm/releases/download/v1.0.2/farm-mcp-windows-amd64.exe) | MCP server · Windows |
| [`install-hub.sh`](https://github.com/Spengdada/farm/releases/download/v1.0.2/install-hub.sh) | Linux 一键安装 hub |
| [`install-hub.ps1`](https://github.com/Spengdada/farm/releases/download/v1.0.2/install-hub.ps1) | Windows 一键安装 hub（管理员 PowerShell） |
| [`SHA256SUMS`](https://github.com/Spengdada/farm/releases/download/v1.0.2/SHA256SUMS) | 校验 |

### 本次修复（安全与稳定性）

- **登录先验指纹再发令牌**：`farm login` 先做匿名 TLS 握手计算证书指纹，与 `--fp` 比对或交互核对后才创建钉死指纹的客户端；已保存指纹后证书变化默认拒绝。
- **Direct 传输重构**：直连文件传输改为结构化 `direct` 任务，用户路径不再拼进 PowerShell；Agent 统一做真实路径 / 符号链接 / Junction 校验，未配置 `allowed_dirs` 一律禁止文件读写；直连链路改为临时 HTTPS + 证书指纹钉死 + 一次性令牌原子消费。
- **运维密码与认证限速**：密码改用 Argon2id 存储（最低 6 位，旧哈希登录成功后自动升级）；失败按来源 IP 限速（每分钟 5 次 → 429）；节点增删改、安装包、重载等高危接口只认管理令牌。
- **Agent 强制校验 Hub 指纹**：无合法 `--fp` 启动失败，仅显式 `--insecure` 可临时调试。
- **上传校验**：Blob 上传检测超限、校验 SHA-256、唯一临时文件并原子提交，失败不留半截文件。
- **安装器与发布**：`install-hub.sh` 与 kit 安装包强制 `SHA256SUMS` 校验；CI 漏洞扫描失败阻断发布。
- **`farm fs get --direct` 超时**：一次性端点完成信号改为关闭通道广播，不再被监听收摊 goroutine 抢走。
- **Windows 升级路径**：`farm update` 从 `farm-agent` 服务 ImagePath 解析真实二进制路径（如控制机 `D://software//farm//farm.exe`），不再写死 `D://farm-work//farm.exe`。

### 兼容与升级

- 先升 hub（`tools/deploy-hub.sh`），再换控制机 `farm`，最后 `farm update --target 1.0.2` 滚动升级 agent。
- 新旧混跑：旧 agent 上 shell / tail / get / put 正常，`direct` 任务会提示先升级并自动回退 hub 中转。
- 旧 `nodes.yaml` 的运维密码哈希与旧 `~/.farm/cli.yaml` 指纹继续有效。

### 开始使用

- [README](https://github.com/Spengdada/farm#readme)
- [快速开始](https://github.com/Spengdada/farm/blob/main/docs/guide/quickstart.md)
- [部署 hub](https://github.com/Spengdada/farm/blob/main/docs/guide/deploy-hub.md)
- [接入设备](https://github.com/Spengdada/farm/blob/main/docs/guide/onboard-device.md)
