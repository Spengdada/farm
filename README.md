<p align="center">
  <img src="docs/assets/farm-icon.png" width="96" alt="Farm 图标">
</p>

<h1 align="center">全端总控 · Farm</h1>

<p align="center">
  <strong>一个固定公网 IP 装 hub，一个 AI 控制所有设备。</strong>
</p>

<p align="center">
<img alt="Version" src="https://img.shields.io/badge/version-1.0.3-2F7BF6?style=flat-square">
  <img alt="Platforms" src="https://img.shields.io/badge/Windows%20%7C%20Linux-111827?style=flat-square">
  <img alt="Single binary" src="https://img.shields.io/badge/single%20binary-~15%20MB-16A34A?style=flat-square">
  <img alt="MCP" src="https://img.shields.io/badge/MCP-16%20tools-8B5CF6?style=flat-square">
  <img alt="License" src="https://img.shields.io/badge/license-PolyForm%20Noncommercial-6B7280?style=flat-square">
</p>

<p align="center">
  <a href="#快速开始"><b>快速开始</b></a> ·
  <a href="#mcp-接入">MCP 接入</a> ·
  <a href="docs/guide/deploy-hub.md">部署 hub</a> ·
  <a href="docs/guide/onboard-device.md">接入设备</a> ·
  <a href="CHANGELOG.md">更新日志</a>
</p>

---

**Farm（全端总控）** 是自托管的设备控制面：只需一台有固定公网 IP 的机器安装 hub（推荐轻量云服务器），就能接入任意 Windows / Linux 设备。被管设备只主动出站连接 hub，**不需要公网 IP，也不用开放入站端口**。通过 CLI、浏览器面板或 MCP，统一执行命令、传输文件、查看日志和调度任务。

> 支持系统：**Windows / Linux**（暂不支持 macOS）。

## 为什么是 Farm

| | 传统远程控制 | Farm |
| --- | --- | --- |
| 接入设备 | 每台装客户端、填地址、配端口 | 一条命令接入，自动注册开机服务 |
| AI 操作 | 教它写 SSH、记路径、拼命令 | 配套 MCP，16 个工具直接用 |
| 批量任务 | 一台台手动分配 | 设备池按空闲槽位自动分摊，最高约 10 倍提速 |
| 资源占用 | 客户端偏重，部分需要图形会话 | 约 15 MB 单二进制，常驻内存 16–18 MB |

## 架构

```text
       CLI / Web UI / MCP client
                   │ HTTPS · token · cert pinning
             ┌─────▼─────┐
             │  farm hub │  SQLite · audit · scheduler
             └──┬─────┬──┘
   outbound WSS │     │ outbound WSS
        ┌───────┘     └───────┐
   ┌────▼────┐           ┌────▼────┐
   │  agent  │    ...    │  agent  │
   │ Windows │           │  Linux  │
   └─────────┘           └─────────┘
```

agent 只主动出站连接 hub，设备在 4G、公司 NAT、家宽后面都能接入；hub 只需要一个固定公网 IP。更多设计见 [架构设计](docs/design/architecture.md)。

## 快速开始

**1. 装 hub**（有固定公网 IP 的机器，推荐轻量云服务器；云安全组放行 `8710/tcp`）

Linux：

```bash
curl -fsSL https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh | sudo bash
```

Windows（管理员 PowerShell）：

```powershell
irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex
```

脚本会先检查环境（Linux：root、架构、systemd，缺少的基础工具自动安装；Windows：管理员、x64、PowerShell 5.1+），再下载二进制、做固定公网 IP 自检、初始化 `/var/lib/farm`（Windows 为 `C:\ProgramData\farm`）、注册并启动 `farm-hub`，最后打印管理员令牌（只显示一次）。全程使用预编译二进制，**不需要安装 Go**（Go 1.27+ 仅源码构建时需要）。自检不通过会停下，确认地址不会变时可设 `FARM_ALLOW_DYNAMIC_IP=1`。细节见 [部署 hub](docs/guide/deploy-hub.md)。

**2. 在控制机登录**

控制机也需要同一个 `farm` 单文件：从 Releases 下载 `farm-windows-amd64.exe`（改名 `farm.exe`）或 `farm-linux-amd64`（改名 `farm`）。

```bash
farm login https://<公网IP>:8710 --token <管理员令牌>
```

登录信息写入 `~/.farm/cli.yaml`，之后的命令不用再带地址和令牌。浏览器面板：`farm ui`（只读这份配置，所以第一次必须先命令行登录）。

**3. 接第一台设备**

在控制机登记并打印节点令牌和接入命令：

```bash
farm node add win-demo --os windows --alias 我的电脑 --show-token
# Linux 设备：farm node add linux-demo --os linux --alias 我的服务器 --show-token
```

把打印出的命令拷到目标机器（Windows 管理员 PowerShell / Linux root）执行，形如：

```powershell
farm.exe agent --hub https://<公网IP>:8710 --node win-demo --token <节点令牌> --fp <证书指纹> --workdir D:\farm-work --service install
```

目标机先放好 `farm.exe` / `farm`。执行后回到控制机 `farm ls`，看到该设备 ONLINE 即接入成功（Linux 的 `--workdir` 用 `/var/lib/farm/work`）。

也可以 `farm ui` →「设备 → 添加设备」用面板向导；本机 2 分钟试跑见 [quickstart.md](docs/guide/quickstart.md)，更多接入方式见 [onboard-device.md](docs/guide/onboard-device.md)。

## MCP 接入

`farm-mcp` 是配套的 stdio MCP server（16 个工具），读取控制机上的 `~/.farm/cli.yaml`，请先完成 `farm login`。从 Releases 下载后与 `farm` 放在同一目录：

```bash
curl -fsSL -o farm-mcp https://github.com/Spengdada/farm/releases/latest/download/farm-mcp-linux-amd64
chmod +x farm-mcp
```

```powershell
curl.exe -fsSL -o farm-mcp.exe https://github.com/Spengdada/farm/releases/latest/download/farm-mcp-windows-amd64.exe
```

在 MCP 客户端（Claude Desktop、Cursor 等）配置里加一条，`command` 填本机绝对路径：

```json
{
  "mcpServers": {
    "farm": {
      "command": "C:\\path\\to\\farm-mcp.exe"
    }
  }
}
```

Linux 填 `/path/to/farm-mcp`。`farm` 不在 `farm-mcp` 同目录时，加 `"env": { "FARM_BIN": "C:\\path\\to\\farm.exe" }`。重启客户端即可在工具列表看到 `farm_ls`、`farm_run` 等 16 个工具。

## 能做什么

- **远程执行**：`farm run` 到指定设备或整个池，输出实时回传并进审计。
- **文件传输**：`farm fs put/get` 默认 P2P 直连（进度/速度显示，`--limit 5MB` 限速），25 秒连不上自动回退 hub。
- **批量调度**：`farm batch` / `--pool` 按设备池空闲槽位自动分摊。
- **浏览器面板**：`farm ui` 管理设备、任务、记录和设置，只监听本机回环。
- **断网不丢结果**：agent 掉线时结果先落盘，重连后补交。

## 系统与默认值

| 系统 | 默认任务位 | 默认受管目录 |
| --- | ---: | --- |
| Windows | 2 | `D:\farm-work` |
| Linux | 1 | `/var/lib/farm/work` |

设备 id 自动用 `pc*` / `work*`，显示名就是备注名（`farm ls` 和 MCP 优先用它称呼设备）。任务池、槽位、派发强度可在 `farm ui` 或 `farm node set` 里改；不了解派发强度就保持默认。

## 安全

- 每台设备一枚节点令牌；WSS + 自签证书，客户端和 agent 都校验 SHA-256 指纹。
- 节点令牌在 `nodes.yaml` 里是 AES-GCM 密文；管理员令牌只留在控制机。
- `shell` 是完整管理员权限（不是沙箱），高危命令需 `--yes`，所有操作写审计；文件操作受 `allowed_dirs` 限制。
- `farm ui` 只监听回环，登录后完全权限，24 小时 HttpOnly 会话。

详见 [安全设计](docs/design/security.md) 与 [SECURITY.md](SECURITY.md)。

## 构建

```bash
make build          # 本机
make test           # go test ./...
make release        # linux/amd64、linux/arm64、windows/amd64 + SHA256SUMS
```

要求 Go 1.27+，无 CGO（SQLite 用 `modernc.org/sqlite`）。前端为原生 JS/CSS，无构建步骤。

## 目录

```text
cmd/farm/          入口（hub / agent / ui / CLI）
cmd/farm-mcp/      MCP server（stdio）
internal/          hub、agent、storage、cli、ui、kit……
docs/guide/        快速开始、部署、接入
docs/design/       架构、安全
tools/             安装、部署脚本
```

## 协议

**PolyForm Noncommercial 1.0.0**：个人、研究、教育、政府等非商业用途免费；**商业用途需要单独授权**，见 [COMMERCIAL.md](COMMERCIAL.md)。这是 **source-available**，不是 OSI 定义的开源软件。

## 状态

1.0.3：单 hub、Windows / Linux agent、浏览器面板、安装包生成、调度与优先级、审计与脱敏、MCP server。发布记录见 [CHANGELOG.md](CHANGELOG.md)。
