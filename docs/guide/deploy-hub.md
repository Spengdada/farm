# 部署 hub

hub 是控制面：持有节点令牌、任务库、审计。只跑一台，放在一个固定地址上（云主机或常开机）。

## 最快：一条命令

在一台空的 Linux 主机上（从 GitHub Release 下载，不需要 git，也不需要源码）：

```bash
curl -fsSL https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh | sudo bash
```

脚本下载当前架构的 `farm` 并用同目录 `SHA256SUMS` 校验，装到 `/usr/local/bin/farm`，
做固定公网 IP 自检，初始化 `/var/lib/farm`，并注册、启动 `farm-hub` systemd 服务。
结束会打印管理员令牌（只显示一次）。
脚本使用预编译二进制，**不需要 Go**；启动时会检查 root、架构和 systemd，缺少的基础工具（如 `curl`）会尝试用系统包管理器自动安装。

Windows（管理员 PowerShell）同样一条命令：

```powershell
irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex
```

可选环境变量：

| 变量 | 默认 | 说明 |
|---|---|---|
| `FARM_DIR` | `/var/lib/farm` | state 目录 |
| `FARM_LISTEN` | `0.0.0.0:8710` | 监听地址 |
| `FARM_PUBLIC_URL` | 自动 | 下发给设备的 hub 地址（如 `https://<公网IP或域名>:8710`）；固定公网 IP 自检通过时自动写入 |
| `FARM_ALLOW_DYNAMIC_IP` | 空 | `1` = 固定公网 IP 自检不通过也继续（确认地址不会变时） |
| `FARM_MESH_SECRET` | 空 | 组网网络密钥；要生成安装包就填（Linux / Windows 安装脚本都支持） |
| `FARM_MESH_NAME` | `farm` | 组网网络名（Linux / Windows 安装脚本都支持） |
| `FARM_PEER` | 空 | 组网 peer，多个用分号分隔（Linux / Windows 安装脚本都支持） |

安装完，在**你自己的电脑**上：

```bash
farm login https://<hub>:8710 --token <管理员令牌>
farm ui
```

面板的 Hub 页集中显示当前连接与运行指标；「更换 Hub」会按 Linux / Windows 生成对应安装命令（含
`install-hub.sh` / `install-hub.ps1` 下载链接），但不在面板内切换。`farm ui` 只读本机 `cli.yaml`。
要更换 hub，先在新机器按本文安装并启动 `farm-hub`，再在控制机
重新运行 `farm login https://<新hub>:8710 --token <管理员令牌>`，重启 `farm ui` 后生效。
新 hub 的 `nodes.yaml` 与 `farm.db` 不会自动从旧 hub 同步；要保留节点表和任务库，请先停旧 hub 并把
state 目录完整迁过去，否则需要重新登记设备。

## 固定公网 IP 自检

hub 地址会写进每台设备的配置，必须是一个不会变的地址。`farm hub init`（Linux 和 Windows 走同一条 Go 代码）
在写配置前检查本机有没有**固定公网 IPv4**：

- 网卡上静态配置的全局 IPv4（ifcfg / netplan / networkd / NetworkManager / Windows Manual）→ 通过；
- 云厂商实例元数据能确认绑在这台实例上的公网 IPv4（腾讯云 `public-ipv4`、阿里云 `eipv4` 等）→ 通过；
- 只有 NAT 出口或代理出口（外网回显的 IP 不是这台机器的）、只有私网地址、或查不到 → 不通过。

不通过时默认不初始化。确认地址不会变（例如云厂商的固定公网 IP 可以保留）时，
`farm hub init --allow-dynamic-ip`，或装脚本时设 `FARM_ALLOW_DYNAMIC_IP=1`。
单独查：`farm hub check-public-ip`（`--json` 给脚本用），通过时退出码 0；旧名 `check-ip` 仍兼容。

`hub init` 会把设备应连接的 hub 地址写进 `nodes.yaml` 的 `public_url`：固定公网 IP 自检通过时自动取
`https://<公网IP>:<监听端口>`。使用云主机 EIP、端口映射、域名或反向代理时，如果自动探测不适用，
显式加 `--public-url https://<可达地址>:8710`，或装脚本时设 `FARM_PUBLIC_URL`。`farm node add` 打印的接入命令
和安装包里的 `hub.txt` 都使用这个地址；已有 hub 可以在 `nodes.yaml` 里补一行 `public_url` 后 `farm reload`。

`--listen` 是回环地址（`127.0.0.1` / `localhost`）时跳过自检——那是本机试跑，不是给别的机器连的地址。

## 手工步骤（等价）

```bash
install -m 0755 farm /usr/local/bin/farm
farm hub init --dir /var/lib/farm --listen 0.0.0.0:8710
farm hub --config /var/lib/farm/nodes.yaml --service install
farm hub --config /var/lib/farm/nodes.yaml --service start
systemctl status farm-hub
```

## Windows 主机（有公网 IP）

可以。`farm.exe` 自带 hub，Windows 上不需要另装组件。用**管理员 PowerShell**：

```powershell
irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex
```

它把 `farm.exe` 放到 `%ProgramFiles%\farm\farm.exe`，初始化 `C:\ProgramData\farm`，
放行防火墙 8710/tcp，注册并启动 `farm-hub`。脚本使用预编译二进制，不需要 Go；
启动时检查管理员权限、x64 与 PowerShell 5.1+；和 Linux 一样会先做固定公网 IP 自检，
`FARM_ALLOW_DYNAMIC_IP=1` 可放行。

手工步骤（等价）：

```powershell
farm.exe hub init --dir C:\ProgramData\farm --listen 0.0.0.0:8710
New-NetFirewallRule -DisplayName "Farm Hub 8710" -Direction Inbound -Action Allow -Protocol TCP -LocalPort 8710
farm.exe hub --config C:\ProgramData\farm\nodes.yaml --service install
```

只想前台试跑，把最后一行换成 `farm.exe hub --config C:\ProgramData\farm\nodes.yaml`。
云主机还要在云安全组放行 `8710/tcp`；家宽则做 **8710/tcp 端口映射**，或启用组网把 hub 放进网格。

然后在控制机登录（`farm login` 会先匿名读取自签证书的 SHA-256 指纹并让你核对确认，确认前不会发送管理员令牌；也可用 `--fp` 传入 `hub init` 打印的指纹，不需要域名或 CA 证书）：

```powershell
farm login https://<公网IP>:8710 --token <管理员令牌>
farm ls
```

注意：只对外开放 `8710/tcp`；`farm ui` 只监听本机 `127.0.0.1:8787`，不要把它映射到公网。
不组网时可以直接 `farm agent --hub https://<公网IP>:8710 --node <id> --token <节点令牌> --fp <指纹> --workdir <工作目录> --service install` 接节点；
如果用 `farm node add` 的安装包（包里含组网组件），仍要在 `nodes.yaml` 的 `mesh` 里配好 `network_secret` 和 peers。

## 目录与权限

```
/var/lib/farm/
├── nodes.yaml     0600  权威配置：管理员令牌、节点表、mesh 参数
├── token.key      0600  节点令牌的 AES-256-GCM 密钥
├── hub.crt/.key   0600  自签证书
├── farm.db              任务与审计（SQLite WAL）
├── blobs/               文件中转
└── kit-assets/          安装包资产（可选，见下）
```

`nodes.yaml` 里的节点令牌是密文（`token_enc`）。**`token.key` 和 `nodes.yaml` 要分开备份**：
只有配置文件、没有密钥，等于所有节点都得重装。

## 安装包资产（可选）

要让面板「添加设备 → 下载安装包」可用，把各平台二进制放进 `kit-assets`：

```
/var/lib/farm/kit-assets/
├── win/
│   ├── farm.exe
│   └── easytier/   easytier-core.exe easytier-cli.exe wintun.dll Packet.dll WinDivert64.sys
└── linux/
    ├── farm-linux-amd64
    └── easytier/   easytier-core easytier-cli
```

没有资产也能用：面板会提示先配置，`farm node add --kit` 会返回明确错误；
可以按 [onboard-device.md](onboard-device.md) 手工接入。

## 升级

下面把 `hub-node` 换成 hub 在控制面登记的节点 id：

```bash
farm fs put --node hub-node --local tools/deploy-hub.sh --remote /var/lib/farm/work/deploy-hub.sh
farm fs put --node hub-node --local bin/farm-linux-amd64 --remote /var/lib/farm/work/farm.new
farm run --node hub-node -- 'systemd-run --unit=farm-deploy --collect --property=Type=oneshot \
  bash /var/lib/farm/work/deploy-hub.sh /var/lib/farm/work/farm.new'
```

`deploy-hub.sh` 会先停 hub，把 `nodes.yaml` / `token.key` / `farm.db` 备份到
`/var/lib/farm/upgrade-<时间>/`，再换二进制、起服务、探健康；20 次探测不过就**整套**还原。
结果写在 `/var/lib/farm/work/deploy-hub-status.txt`。

## 备份

- `farm.db` 每小时自动在线备份到 `state_dir/backup`，保留 7 天。
- **不要直接 cp 正在写入的库**；用备份目录里的文件。
- `nodes.yaml` + `token.key` 单独存一份到密码管理器/离线介质。
