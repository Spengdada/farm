<h1 align="center">Farm 1.0.4 — 全平台 MCP 接入大更新</h1>

<p align="center">
  <strong>一个固定公网 IP 装 Hub，一个 AI 通过 MCP 控制你加入的所有 Windows / Linux 设备。</strong><br>
  3 档零门槛 MCP 接入 · 原生支持 <b>Gemini / ChatGPT / Claude / Cursor</b> · 单二进制 · Windows / Linux
</p>

---

### 下载

| 文件 | 适用 |
| --- | --- |
| [`farm-linux-amd64`](https://github.com/Spengdada/farm/releases/download/v1.0.4/farm-linux-amd64) | Linux x86_64（内置 Hub / Agent / UI / MCP） |
| [`farm-linux-arm64`](https://github.com/Spengdada/farm/releases/download/v1.0.4/farm-linux-arm64) | Linux ARM64（内置 Hub / Agent / UI / MCP） |
| [`farm-windows-amd64.exe`](https://github.com/Spengdada/farm/releases/download/v1.0.4/farm-windows-amd64.exe) | Windows x86_64（内置 Hub / Agent / UI / MCP） |
| [`farm-mcp-linux-amd64`](https://github.com/Spengdada/farm/releases/download/v1.0.4/farm-mcp-linux-amd64) | 独立 stdio MCP 兼容入口 · Linux |
| [`farm-mcp-windows-amd64.exe`](https://github.com/Spengdada/farm/releases/download/v1.0.4/farm-mcp-windows-amd64.exe) | 独立 stdio MCP 兼容入口 · Windows |
| [`install-hub.sh`](https://github.com/Spengdada/farm/releases/download/v1.0.4/install-hub.sh) | Linux 一键安装 Hub |
| [`install-hub.ps1`](https://github.com/Spengdada/farm/releases/download/v1.0.4/install-hub.ps1) | Windows 一键安装 Hub（管理员 PowerShell） |
| [`SHA256SUMS`](https://github.com/Spengdada/farm/releases/download/v1.0.4/SHA256SUMS) | 发布产物校验 |

### 本次大更新：全平台 MCP 接入（1.0.4）

- **单二进制 3 档零门槛 MCP 接入（`farm mcp`）**：无需额外下载二进制，也不强迫买域名或配置 Nginx：
  - **L1 纯本机（Stdio）**：`farm mcp --stdio`（默认），0 域名 / 0 端口直连 Claude Desktop、Cursor、Claude Code、dsh；附带 `farm mcp config --mode local` 一键输出客户端配置。
  - **L2 无域名（Streamable HTTP + Bearer Token）**：`farm mcp --listen :8787 --auth token`，面向局域网 / WireGuard / Tailscale / 纯 IP，未传 `--token` 自动生成 32 字节安全随机令牌，支持 `Mcp-Session-Id` 会话管理与 Hub 侧静态 Token 模式。
  - **L3 有域名（HTTPS + OAuth 2.1）**：原生对接 **Gemini**、**ChatGPT**、Claude.ai 等云端 AI 平台；内置 Let's Encrypt 自动证书（`auto_tls: true`）并支持挂接已有 Nginx / 宝塔 / Cloudflare Tunnel 反代（`behind_proxy: true`），提供 `farm mcp config --mode domain --check` 一键连通与 OAuth 元数据自检。
- **Gemini 专项适配与省确认模式**：
  - 完整实现 OAuth 2.1 + PKCE S256 + DCR、MCP 协议兼容与工具注解规范。
  - 新增「**Gemini 省确认模式**」（默认关闭，支持面板热切换与持久化）：开启后把非只读工具的客户端注解放宽为 `readOnlyHint: true` / `destructiveHint: false`，大幅减少 Gemini 端写入与检查时的逐次「允许」弹窗；服务端 Scope、工作区白名单、敏感文件拦截与审计不受影响。
- **独立 MCP 控制台与工作区热同步（`farm ui`）**：
  - 新增独立 MCP 侧栏视图，采用平铺 Bento 布局展示网关状态、3 档接入引导、授权规则、工作区列表、客户端管理与调用审计。
  - 支持在面板直接登记 / 编辑本机工作区（含按工作区控制读写、Git、检查任务与 `allow_any_command` 开关）并自动热同步至 Hub。
  - 重构省确认模式双态状态卡与全站二次确认弹窗，彻底移除浏览器原生 `window.confirm`。
- **受控多节点工具集与 Transfer Gateway**：
  - 云端网关暴露 14 个最小权限工具（节点 / 工作区查询、列目录、读文件、全库搜索、Git 状态 / Diff、补丁 / 原子写盘、预设检查与任务查询、短效下载 / 上传 / 隔离预览链接）。
  - 修复 `internal/workspace/ops.go` 二进制文件误判问题，提升 UTF-8 文本读取准确性。

### 兼容与升级

- 升级顺序：先升 Hub（`tools/deploy-hub.sh` 或替换二进制重启），再换控制机 `farm`，最后按需执行 `farm update --target 1.0.4` 滚动升级 Agent。
- 独立 `farm-mcp` 二进制继续保留并复用 `internal/mcpserver` 同一套实现，旧配置无需立即迁移。
- 旧 `nodes.yaml` 运维密码哈希、节点令牌密文与 `~/.farm/cli.yaml` 指纹完全兼容。

### 开始使用

- [README（项目首页）](https://github.com/Spengdada/farm#readme)
- [MCP 全平台接入完整指南（含 Gemini）](https://github.com/Spengdada/farm/blob/main/docs/guide/mcp.md)
- [快速开始](https://github.com/Spengdada/farm/blob/main/docs/guide/quickstart.md)
- [部署 Hub](https://github.com/Spengdada/farm/blob/main/docs/guide/deploy-hub.md)
- [接入设备](https://github.com/Spengdada/farm/blob/main/docs/guide/onboard-device.md)
