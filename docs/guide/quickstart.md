# 快速开始

最短路：**起 hub → 登录 → 接一台机器**。下面在本机 2 分钟跑通，不需要组网、不需要公网。
命令按 Linux 书写；Windows 把 `./farm` 换成 `.\farm.exe`，`--os` 用 `windows`，`--dirs` 和 `--workdir` 用同一个绝对路径（例如 `D:\farm-work`）。本项目目前只支持 Windows / Linux，不支持 macOS。
安装与运行使用预编译二进制，**不需要 Go**（Go 1.27+ 仅源码构建时需要）。

## 1. 起 hub

下载对应平台的 `farm` 单文件（Releases 页），或者源码目录 `make build`（需要 Go，产物在 `bin/farm`）。

```bash
./farm hub init --dir ./farm-data --listen 127.0.0.1:8710
./farm hub --config ./farm-data/nodes.yaml
```

`hub init` 会打印**管理员令牌**（只显示一次）和**证书指纹**。

## 2. 登录

另开一个终端：

```bash
./farm login https://127.0.0.1:8710 --token <管理员令牌>
```

`login` 会自动探测证书指纹并写入 `~/.farm/cli.yaml`；之后所有命令不用再带 `--hub` / `--token` / `--fp`。

## 3. 接第一台机器

```bash
./farm node add demo --os linux --alias 演示机 --vip 2 --dirs "$PWD/farm-data/agent" --show-token

./farm agent --hub https://127.0.0.1:8710 --node demo \
  --token <节点令牌> --fp <证书指纹> --workdir "$PWD/farm-data/agent"
```

另开一个终端执行 `./farm ls`，看到 `demo ONLINE` 就成了。浏览器面板用 `./farm ui` 打开。

## 4. 接入 AI（MCP，可选）

同一个 `farm` 单二进制内置 3 档零门槛 MCP 接入，登录完成后即可按需启用：

- **L1 纯本机（Claude Desktop / Cursor / Claude Code）**：无需端口和域名，运行 `./farm mcp config --mode local` 复制生成的 JSON 即可。
- **L2 无域名（局域网 / WireGuard / 纯 IP）**：运行 `./farm mcp --listen :8787 --auth token`，自动生成 Bearer Token；用 `./farm mcp config --mode token --addr <IP>:8787 --token <TOKEN>` 生成客户端配置。
- **L3 有域名（Gemini / ChatGPT / Claude.ai）**：在 Hub `nodes.yaml` 启用 `mcp.enabled: true` + `domain` + `auto_tls: true`（或 `behind_proxy: true` 接 Nginx），重启 Hub 后运行 `./farm mcp config --mode domain --domain <你的域名> --check` 自检，并在 `farm ui` →「MCP」页面分配最小权限授权（接入 Gemini 时还可按需开启「Gemini 省确认模式」）。

> 完整的 3 档配置、Gemini 连接器联调、Nginx 反代模板、工作区权限与排错指南见 **[mcp.md](mcp.md)**。

## 接真机

在常开的 Linux 机器上装 hub（从 GitHub Release 下载，不需要 git 或源码）：

```bash
curl -fsSL https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh | sudo bash
```

Windows 主机用管理员 PowerShell：

```powershell
irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex
```

脚本使用预编译二进制，不需要 Go；会先检查环境（Linux：root、架构、systemd，缺少的基础工具自动安装；
Windows：管理员、x64、PowerShell 5.1+），再做固定公网 IP 自检：云厂商元数据或网卡静态公网地址确认不了就说明原因并停下，
确认地址不会变可设 `FARM_ALLOW_DYNAMIC_IP=1` 再装。详见 [deploy-hub.md](deploy-hub.md)。
装完会打印管理员令牌（只显示一次）。

你自己的电脑也要有同一个 `farm` 单文件：从 Releases 下载 `farm-windows-amd64.exe`（改名 `farm.exe`）
或 `farm-linux-amd64`（改名 `farm`）。然后：

```bash
farm login https://<hub>:8710 --token <管理员令牌>
```

`farm ui` 只读 `~/.farm/cli.yaml`，第一次接入必须先在命令行 `farm login`（面板里没有首次接入页）。

接第一台设备，按 hub 能不能被直连分两条路：

- **能直连 hub 的 8710**（公网 hub 最常见）：Windows 设备 `farm node add win-demo --os windows --alias 名字 --show-token`；
  Linux 设备 `farm node add linux-demo --os linux --alias 名字 --show-token`。
  把打印出来的 `farm agent --hub https://<hub>:8710 ... --service install` 命令拷到目标机器执行。
  （显式写设备 id 就不会出安装包；不带 id 的向导会默认出包。）
- **跨 NAT / 组网接入**：装 hub 时带上 `FARM_MESH_SECRET=<密钥>` 与 `FARM_PEER=tcp://<中转>:443`，
  并把各平台二进制放进 hub 的 `kit-assets` 目录；之后 `farm node add` 生成的安装包拷到新机器，
  Windows 解压运行 `安装.cmd`（管理员）、Linux `sudo bash install.sh`。
  没配这两样时 `farm node add` 会报「hub 配置缺少 mesh.network_secret」或「hub 没有配置 kit_assets」。
  如果 hub 的公网地址不能自动探测，再加 `FARM_PUBLIC_URL=https://<可达地址>:8710`。

也可以 `farm ui` →「设备 → 添加设备」：设置页直接改系统（切换按钮）、任务位、任务池和任务派发强度；不了解派发强度就选默认（按设备性能自动调整），CLI 添加始终用默认。面板向导同样要 hub 配好 `mesh.network_secret` 与 `kit-assets`。

- MCP 全平台与 Gemini 详细接入教程：[mcp.md](mcp.md)
- hub 的详细部署和升级：[deploy-hub.md](deploy-hub.md)
- 安装包资产与手工接设备：[onboard-device.md](onboard-device.md)
- 安全模型：[../design/security.md](../design/security.md)
