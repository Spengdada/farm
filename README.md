<p align="center">
  <img src="docs/assets/farm-icon.png" width="96" alt="Farm 图标">
</p>

<h1 align="center">全端总控 · Farm</h1>

<p align="center">
  <strong>一个固定公网 IP 装 Hub，一个 AI 通过 MCP 掌控所有 Windows / Linux 设备。</strong><br>
  原生支持 <b>Gemini</b> · <b>ChatGPT</b> · <b>Claude</b> · <b>Cursor</b> · <b>Claude Code</b> — 单二进制 3 档零门槛 MCP 接入
</p>

<p align="center">
  <b>简体中文</b> · <a href="README_EN.md">English</a>
</p>

<p align="center">
  <img alt="Version" src="https://img.shields.io/badge/version-1.0.4-2F7BF6?style=flat-square">
  <img alt="MCP" src="https://img.shields.io/badge/MCP-3--Tier%20%7C%20OAuth%202.1-8B5CF6?style=flat-square">
  <img alt="AI Platforms" src="https://img.shields.io/badge/Gemini%20%7C%20ChatGPT%20%7C%20Claude-0EA5E9?style=flat-square">
  <img alt="Platforms" src="https://img.shields.io/badge/Windows%20%7C%20Linux-111827?style=flat-square">
  <img alt="Single binary" src="https://img.shields.io/badge/single%20binary-~18%20MB-16A34A?style=flat-square">
  <img alt="License" src="https://img.shields.io/badge/license-PolyForm%20Noncommercial-6B7280?style=flat-square">
</p>

<p align="center">
  <a href="#104-重磅更新mcp-全平台接入"><b>1.0.4 MCP 大更新</b></a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#mcp-接入3-档零门槛">MCP 接入</a> ·
  <a href="#gemini-云端接入与省确认模式">Gemini 接入</a> ·
  <a href="#文档导航">文档导航</a> ·
  <a href="CHANGELOG.md">更新日志</a>
</p>

---

**Farm（全端总控）** 是一款轻量、自托管的跨设备远程控制与 **AI MCP 网关**。只需一台有固定公网 IP 的机器安装 Hub（推荐轻量云服务器），就能把家里电脑、公司工位机、Linux 服务器与 4G 边缘设备统一纳入舰队管理。被管设备只主动出站连接 Hub，**不需要公网 IP，也不用开放任何入站端口**。

从 **1.0.4** 开始，Farm 将 **全栈 MCP 接入** 作为核心一等能力内置于同一个 `farm` 单二进制中：无论是本机运行的 Claude Desktop / Cursor / Claude Code，内网组网的私有 Agent，还是云端的 **Gemini / ChatGPT / Claude.ai**，都可以直接按最小权限安全读写跨机工作区、执行构建检查、检索代码并调度全舰队任务。

> 支持系统：**Windows / Linux**（暂不支持 macOS）；全程预编译单二进制，**运行时无需安装 Go**。

## 界面预览

<p align="center">
  <img src="docs/assets/ui-mcp-dark.png" alt="Farm 1.0.4 MCP 网关控制台" width="100%">
  <br>
  <sub>独立 MCP 可视化控制台：3 档接入引导、最小权限授权规则、工作区热同步、调用审计与 Gemini 省确认模式</sub>
</p>

<details>
  <summary>查看多端舰队概览面板（Windows / Linux / 4G 边缘节点实时状态）</summary>
  <p align="center">
    <img src="docs/assets/ui-overview-dark.png" alt="Farm 舰队总览面板" width="100%">
  </p>
</details>

## 1.0.4 重磅更新：MCP 全平台接入

- **单二进制 3 档零门槛接入**：不再强迫买域名或折腾 Nginx——同一个 `farm` 二进制同时覆盖 **L1 纯本机（Stdio）**、**L2 无域名（Streamable HTTP + Bearer Token）**、**L3 有域名（HTTPS + 自动 Let's Encrypt 证书 + OAuth 2.1）**。
- **原生支持 Gemini / ChatGPT 云端 MCP**：Hub 内置完整 OAuth 2.1（PKCE S256 + 动态客户端注册 DCR）与 Streamable HTTP `/mcp` 端点，支持免 Nginx 自动签发证书或挂接已有反代。
- **Gemini 省确认模式**：浏览器面板新增高风险受控开关，开启后可在不放宽服务端 Scope / 工作区白名单 / 审计的前提下，减少 Gemini 端写文件与执行检查时的逐次「允许」确认弹窗。
- **独立 MCP 可视化控制台**：`farm ui` 新增独立 MCP 侧栏视图，平铺管理接入状态、3 档接入引导、最小权限授权规则、本机工作区热同步与完整调用审计。
- **安全文件传输网关（Transfer Gateway）**：支持按节点与工作区签发短效下载、上传与隔离静态预览链接，并对 4G 计费节点提供传输保护。

## 为什么是 Farm

| 维度 | 传统远程控制 / SSH 拼装 | Farm 1.0.4 |
| --- | --- | --- |
| **接入 AI（MCP）** | 只能手写脚本或仅支持本机 Stdio | **L1 / L2 / L3 三档合一**，同时支持本机客户端与 **Gemini / ChatGPT** 云端 OAuth 2.1 |
| **多设备接入** | 每台配公网 / 内网穿透、开端口、管密钥 | Agent 主动出站连 Hub，一条命令注册开机服务，支持 4G / NAT / 断网补交 |
| **权限与安全** | 交给 AI 完整 Shell，风险边界模糊 | 云端网关按 **节点 × 工作区 × Scope** 最小权限授权，自动屏蔽 `.env` / 私钥并全量审计 |
| **批量调度** | 一台台手动跑，靠人工挑空闲机器 | 设备池按空闲槽位与派发强度自动分摊，大文件优先 P2P 直连（可限速） |
| **部署体积** | 依赖运行时、数据库与繁琐反代 | 约 18 MB 单二进制（含 Hub / Agent / CLI / Web UI / MCP），零外部依赖 |

## 架构总览

```text
  本地 AI (L1 Stdio)      内网 AI (L2 Token)     云端 AI: Gemini / ChatGPT (L3 HTTPS + OAuth 2.1)
          │                       │                                   │
          └──────────────┬────────┴───────────────────────────────────┘
                         ▼
         CLI / Web UI / MCP Gateway (HTTPS · OAuth 2.1 / Bearer Token / Cert Pinning)
                         │
                   ┌─────▼─────┐
                   │  farm hub │  SQLite WAL · Scheduler · MCP Auth & Audit · Transfer Gateway
                   └──┬─────┬──┘
         outbound WSS │     │ outbound WSS (无需公网 IP / 无需入站端口)
              ┌───────┘     └───────┐
         ┌────▼────┐           ┌────▼────┐
         │  agent  │    ...    │  agent  │
         │ Windows │           │  Linux  │
         └─────────┘           └─────────┘
```

更多通信协议、任务五态机与权限分层见 [架构设计](docs/design/architecture.md) 与 [安全设计](docs/design/security.md)。

## 快速开始

> 最短路：**装 Hub → 控制机登录 → 接入设备 → 接入 AI（MCP）**。如只想先在本机 2 分钟体验，直接看 [quickstart.md](docs/guide/quickstart.md)。

### 1. 部署 Hub（只需一台固定公网 IP 机器）

推荐轻量云服务器，安全组放行 `8710/tcp`（如需启用 L3 自动证书 MCP 网关，另放行 `80/443`）。

Linux：

```bash
curl -fsSL https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh | sudo bash
```

Windows（管理员 PowerShell）：

```powershell
irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex
```

脚本会自动检查环境、下载预编译二进制并校验 `SHA256SUMS`、执行固定公网 IP 自检、初始化配置并注册开机服务，最后打印**管理员令牌**（仅显示一次）。确认地址固定但无法自动探测时，可设置 `FARM_ALLOW_DYNAMIC_IP=1`。详见 [部署 Hub](docs/guide/deploy-hub.md)。

### 2. 在控制机登录

从 [Releases](https://github.com/Spengdada/farm/releases/latest) 下载对应系统的单文件 `farm.exe` / `farm`：

```bash
farm login https://<Hub公网IP>:8710 --token <管理员令牌>
```

登录后凭证与证书指纹保存在 `~/.farm/cli.yaml`，后续 CLI 命令、`farm ui` 面板与 `farm mcp` 均直接复用。打开浏览器管理面板：

```bash
farm ui
```

### 3. 接入第一台设备

在控制机生成接入命令（Windows 用 `--os windows`，Linux 用 `--os linux`）：

```bash
farm node add win-demo --os windows --alias 我的电脑 --show-token
```

将打印出的 `farm agent --hub ... --service install` 命令复制到目标设备执行（Windows 管理员 PowerShell / Linux root），回到控制机执行 `farm ls` 看到 `ONLINE` 即接入完成。也可在 `farm ui` →「概览 → 添加设备」使用向导生成安装包，更多方式见 [接入设备指南](docs/guide/onboard-device.md)。

## MCP 接入（3 档零门槛）

无需下载独立插件，也无需为了试用被迫购买域名。同一个 `farm` 单二进制内置 **L1 / L2 / L3 三档接入方案**，按你的 AI 客户端与网络环境任选其一即可（完整步骤、Nginx 反代模板、工作区 YAML 与常见问题排查见 **[MCP 全平台接入指南](docs/guide/mcp.md)**）：

| 档位 | 适用 AI 客户端 / 场景 | 启动方式（同一 `farm` 二进制） | 传输协议与鉴权 |
| --- | --- | --- | --- |
| **L1 纯本机**（默认推荐） | Claude Desktop / Cursor / Claude Code / Windsurf / dsh | `farm mcp --stdio`（直接 `farm mcp` 默认即此模式） | **Stdio 管道** · 0 端口 / 0 域名 / 0 证书 |
| **L2 无域名** | 局域网 / WireGuard / Tailscale / 仅有 IP 的远程 Agent | `farm mcp --listen :8787 --auth token` | **Streamable HTTP + Bearer Token**（缺省自动生成 32 字节随机令牌） |
| **L3 有域名** | **Gemini** / **ChatGPT** / **Claude.ai** 等云端 AI 平台 | Hub 开启 `mcp.enabled: true`（内置 `auto_tls` 或反代） | **HTTPS + OAuth 2.1 (PKCE/DCR)** · 多节点工作区最小权限授权 |

### L1 纯本机（30 秒接入本地客户端）

在控制机完成 `farm login` 后，直接生成带本机绝对路径的客户端 JSON 配置：

```bash
farm mcp config --mode local
```

将输出粘贴到 Claude Desktop / Cursor / Claude Code 的 MCP 配置中：

```json
{
  "mcpServers": {
    "farm": {
      "command": "C:\\path\\to\\farm.exe",
      "args": ["mcp", "--stdio"]
    }
  }
}
```

Linux 将 `command` 改为 `/path/to/farm`。重启客户端即可直接使用 `farm_ls`、`farm_run`、`farm_batch`、`farm_fs_get` 等 **16 个舰队控制工具**（兼容保留旧版 `farm-mcp` 入口）。

### L2 无域名（内网 / WireGuard / IP 直连）

无需域名与证书，直接暴露 Streamable HTTP + Bearer Token 端点；未传 `--token` 时会自动生成高强度随机令牌：

```bash
farm mcp --listen :8787 --auth token
# 一键生成客户端 JSON 与 curl 探活命令：
farm mcp config --mode token --addr 127.0.0.1:8787 --token <YOUR_TOKEN>
```

> **安全建议**：L2 明文 HTTP 请仅在局域网、WireGuard 或 Tailscale 私有组网内使用；公网直连请升至 L3。若需在 Hub 侧统一管控多节点工作区，也可在 Hub `nodes.yaml` 中配置 `mcp.mode: token` 与 `mcp.token`。

### L3 有域名（云端 AI · Gemini / ChatGPT / Claude.ai）

支持 **免 Nginx 自动申请 Let's Encrypt 证书** 与 **挂接已有反代（Nginx / 宝塔 / Cloudflare Tunnel）** 两种部署方式。在 Hub 的 `nodes.yaml` 中添加：

```yaml
mcp:
  enabled: true
  domain: mcp.example.com
  auto_tls: true              # 已有 Nginx / 宝塔反代则改为 behind_proxy: true + listen: 127.0.0.1:18080
  public_url: https://mcp.example.com
```

重启 Hub 后一键自检 `/healthz` 与 OAuth 2.1 元数据端点：

```bash
farm mcp config --mode domain --domain mcp.example.com --check
```

## Gemini 云端接入与省确认模式

Farm 1.0.4 针对 **Google Gemini** 的自定义 MCP 接入做了专门适配与端到端联调：

1. **添加连接器**：在 Gemini 中新增自定义 MCP 连接器，填入你的 L3 端点地址 `https://<your-domain>/mcp`，按 OAuth 2.1 引导完成登录与授权确认。
2. **登记工作区并分配最小权限**：打开 `farm ui` → 左侧「**MCP**」页面，在「本机工作区」中登记允许 AI 访问的项目目录（支持保存后热同步至 Hub），并在「授权规则」中按 **客户端 × 节点 × 工作区 × Scope** 细粒度授权（只读、搜索、Git、写入、检查任务、上传/下载链接相互独立）。
3. **可选开启「Gemini 省确认模式」**：若你在高频改代码、跑测试时希望减少 Gemini 端逐次弹出「允许」确认，可在 `farm ui` →「MCP」顶部卡片中手动开启「Gemini 省确认模式」（默认关闭，需二次确认）。开启后仅调整 `tools/list` 返回的客户端提示注解，**服务端的 OAuth Scope、工作区白名单、`.env` / 私钥拦截与审计日志依然严格生效**，随时可一键关闭恢复。

## 核心能力一览

- **多端 MCP 网关**：本地 16 工具舰队控制 + 云端 14 工具受控工作区协作（列目录、读文件、全库搜索、Git 状态/Diff、补丁/写文件、构建与测试检查、短效文件传输与隔离预览）。
- **远程执行与批量调度**：`farm run` / `farm batch` / `--pool` 按设备池空闲槽位与派发强度自动分摊，支持任务优先级与断网结果落盘补交。
- **P2P 加速文件传输**：`farm fs put/get` 默认优先直连并显示实时进度/速度，支持 `--limit 5MB` 限速与双端 SHA-256 校验，25 秒不通自动回退 Hub 中转。
- **现代化浏览器控制台**：`farm ui` 仅监听本机回环，提供概览、Hub、任务、审计记录、MCP 接入与系统设置，支持浅色 / 深色主题与窄屏自适应。
- **零停机滚动更新**：`farm update --target 1.0.4` 逐台排水、替换二进制并校验回连，失败自动回滚。

## 文档导航

| 文档 | 内容说明 |
| --- | --- |
| [快速开始](docs/guide/quickstart.md) | 本机 2 分钟跑通 Hub + Agent + UI + MCP 的最短路径 |
| [MCP 接入完整指南](docs/guide/mcp.md) | **1.0.4 详解**：L1/L2/L3 三档配置、Gemini 接入与省确认模式、Nginx 反代与排查 |
| [部署 Hub](docs/guide/deploy-hub.md) | 云服务器安装、固定 IP 自检、配置项、备份与升级 |
| [接入设备](docs/guide/onboard-device.md) | Windows / Linux 在线命令接入、安装包向导与跨 NAT 组网 |
| [架构设计](docs/design/architecture.md) | 通信协议、任务五态机、调度与代码模块划分 |
| [安全模型](docs/design/security.md) | 证书指纹钉死、令牌加密、工作区隔离与审计机制 |
| [版本发布说明](docs/release-notes.md) | `1.0.4` 下载清单、亮点更新与升级步骤 |
| [完整更新日志](CHANGELOG.md) | 各版本变更明细与兼容性说明 |

## 系统默认值与安全摘要

| 系统 | 默认任务位 | 默认受管目录 |
| --- | ---: | --- |
| Windows | 2 | `D:\farm-work` |
| Linux | 1 | `/var/lib/farm/work` |

- 每台设备独立令牌（`nodes.yaml` 中 AES-256-GCM 密文存储）；WSS + 自签证书 SHA-256 指纹钉死。
- CLI `shell` 具备管理员权限，高危命令需 `--yes` 并进审计；云端 MCP 网关**默认不开放任意 Shell**，受工作区白名单、敏感路径过滤（自动拦截 `.env` / 私钥）与 OAuth Scope 约束。
- 详见 [SECURITY.md](SECURITY.md)。

## 从源码构建

要求 Go 1.27+，纯 Go 无 CGO（SQLite 使用 `modernc.org/sqlite`），前端为原生 HTML/CSS/JS 无构建步骤：

```bash
make build          # 构建本机二进制
make test           # 运行全量单元测试 (go test ./...)
make release        # 交叉编译 linux/amd64、linux/arm64、windows/amd64 + SHA256SUMS
```

```text
cmd/farm/          统一入口（hub / agent / ui / mcp / CLI）
cmd/farm-mcp/      旧版独立 stdio MCP 入口（兼容保留）
internal/          hub、agent、mcpserver、storage、cli、ui、workspace、kit……
docs/guide/        快速开始、MCP 接入指南、Hub 部署、设备接入指南
docs/design/       架构设计与安全设计
tools/             一键安装与部署脚本
```

## 协议与状态

- **协议**：**PolyForm Noncommercial 1.0.0** — 个人、研究、教育、政府等非商业用途免费；**商业用途需要单独授权**，详见 [COMMERCIAL.md](COMMERCIAL.md)（本仓库为 source-available，非 OSI 定义开源协议）。
- **当前版本**：**`1.0.4`** — 单二进制全端远控 + 3 档零门槛 MCP 接入（原生支持 Gemini / ChatGPT / Claude / Cursor / Claude Code）。发布明细见 [CHANGELOG.md](CHANGELOG.md)。
