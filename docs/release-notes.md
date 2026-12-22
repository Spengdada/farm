<h1 align="center">Farm 1.0.3</h1>

<p align="center">
  <strong>一台电脑 + 一个 AI，控制你加入的所有设备。</strong><br>
  内置 MCP · 自动任务调度 · 约 15 MB 单二进制 · Windows / Linux
</p>

---

### 下载

| 文件 | 适用 |
| --- | --- |
| [`farm-linux-amd64`](https://github.com/Spengdada/farm/releases/download/v1.0.3/farm-linux-amd64) | Linux x86_64 |
| [`farm-linux-arm64`](https://github.com/Spengdada/farm/releases/download/v1.0.3/farm-linux-arm64) | Linux ARM64 |
| [`farm-windows-amd64.exe`](https://github.com/Spengdada/farm/releases/download/v1.0.3/farm-windows-amd64.exe) | Windows x86_64 |
| [`farm-mcp-linux-amd64`](https://github.com/Spengdada/farm/releases/download/v1.0.3/farm-mcp-linux-amd64) | MCP server · Linux |
| [`farm-mcp-windows-amd64.exe`](https://github.com/Spengdada/farm/releases/download/v1.0.3/farm-mcp-windows-amd64.exe) | MCP server · Windows |
| [`install-hub.sh`](https://github.com/Spengdada/farm/releases/download/v1.0.3/install-hub.sh) | Linux 一键安装 hub |
| [`install-hub.ps1`](https://github.com/Spengdada/farm/releases/download/v1.0.3/install-hub.ps1) | Windows 一键安装 hub（管理员 PowerShell） |
| [`SHA256SUMS`](https://github.com/Spengdada/farm/releases/download/v1.0.3/SHA256SUMS) | 校验 |

### 本次修复（稳定性与文件传输）

- **Direct 接收端大小限制**：上传/下载两端都按实际读取字节限制（`LimitReader(max+1)`），不依赖 `Content-Length`；超限立即停止、删临时文件并返回 413 或明确失败原因。
- **Direct 双端 SHA-256 统一校验**：Agent 推送前计算源文件摘要并带 `X-Farm-Sha256`，CLI 边写边算并比对；校验通过才原子改名，失败 422 并删除临时文件。
- **临时文件清理**：失败、取消和崩溃遗留都会有对应清理；24h 以上的 CLI 直传残留会在下次传输前清掉，不碰进行中的文件。
- **Agent 断线重连**：指数退避加入 ±25% 随机抖动，连接成功后重置间隔。
- **Hub 重启状态**：启动时把上次遗留的 ONLINE 标回 OFFLINE，等 agent 重连恢复，不再假在线。
- **心跳降写入**：心跳仍 15 秒一次，但 `last_seen`/指标先记内存，只在明显变化或满 60 秒时写库。
- **文件传输反馈**：`farm fs get/put` 显示进度、已传大小、实时速度；新增 `--limit 5MB` 简单限速；Ctrl+C 会请求 hub 撤销任务；错误带接收端响应正文。
- **连接回收**：Agent 的直连与 blob HTTP 客户端结束后关闭空闲连接。

### 兼容与升级

- 先升 hub（`tools/deploy-hub.sh`），再换控制机 `farm`，最后 `farm update --target 1.0.3` 滚动升级 agent。
- 旧版 agent 的 `fs get --direct` 不带 SHA-256 响应头：新 CLI 会拒绝并自动回退 hub 中转（`--direct` 则报错）。
- 旧 `nodes.yaml` 的运维密码哈希与旧 `~/.farm/cli.yaml` 指纹继续有效。

### 开始使用

- [README](https://github.com/Spengdada/farm#readme)
- [快速开始](https://github.com/Spengdada/farm/blob/main/docs/guide/quickstart.md)
- [部署 hub](https://github.com/Spengdada/farm/blob/main/docs/guide/deploy-hub.md)
- [接入设备](https://github.com/Spengdada/farm/blob/main/docs/guide/onboard-device.md)
