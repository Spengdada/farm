# 接入一台设备

前提：hub 已启动，本机已执行过 `farm login`。

## 命令行向导（推荐）

```bash
farm node add
```

三步：

1. 选系统：`1 Windows` / `2 Linux`
2. 填显示名（用户备注名；直接回车就用自动编号的设备 id，如 `pc3`、`work9`）
3. 组网地址末段可选（就是 VIP：`10.144.0.x` 的最后一段），直接回车自动分配

默认任务位按系统带好（Windows 2 个、Linux 1 个），之后可在设备设置里改。
CLI 添加始终使用**默认任务派发强度**（加入后按设备性能自动调整），不再多问一项。
安装包默认生成在**桌面**：

```text
~/Desktop/装机包-<显示名>/          # Windows 也是用户的 Desktop
```

要单文件压缩包：`farm node add --format zip`（Windows 是 .zip，Linux 是 .tar.gz）。
不想交互：`farm node add --os linux --alias 我的服务器`，同样自动编号并出包到桌面。
自动 id 按系统用 `pc*` / `work*`；要 `srv` 前缀就显式写 `farm node add srv5 --os linux --alias 我的服务器 --kit`。

显示名就是这台设备的用户备注名。`farm ls`、`farm ui` 和 MCP 都会优先用它称呼设备；
设备 id（`srv*` / `pc*` / `work*`）是硬身份，不随显示名变化。

拷到新机器：

- Windows：解压，运行 `安装.cmd`（管理员）
- Linux：`tar -xzf 装机包-*.tar.gz && sudo bash install.sh`

回面板刷新，节点从「待接入」变为 ONLINE。

## 面板向导

```bash
farm ui
```

「设备 → 添加设备」打开就是设置页：系统用切换按钮选 Windows / Linux；显示名、任务位、
任务池、任务派发强度（低 / 默认 / 高）都能当场改。**不了解派发强度就选默认**：
它会在设备加入后按 CPU 核数和内存自动增减派发权重；高表示机器性能好，会多派任务；低表示少派。
「生成文件夹」会展开到本机桌面，或者「压缩包下载」。

安装包依赖 hub 的 `kit-assets`（`<state_dir>/kit-assets`），目录结构见
[deploy-hub.md](deploy-hub.md#安装包资产可选)。没有资产时会提示，可走下面的手工安装。

## 已经登记过的设备重装

```bash
farm node kit linux-demo --os linux
```

同样默认落在桌面。`--out` 可以换目录；`--format zip` 出归档。

## 包里有什么

| 文件 | 作用 |
|---|---|
| `farm.exe`（Windows）/ `farm-linux-amd64`（Linux） | agent 二进制 |
| `install.ps1` / `安装.cmd`（Windows）、`install.sh`（Linux） | 幂等安装脚本 |
| `farm.toml` | 组网配置（mesh 地址与密钥） |
| `token.txt` / `node.txt` / `hub.txt` | 节点身份与 hub 地址 |
| `easytier/` | 组网组件与驱动 |
| `guide-win.txt` / `guide-linux.txt` | 本机操作指引（生成时已填好设备信息） |

装好就把包删掉（里面有节点令牌）。

## 手工安装

目标机已经能访问 hub 时：

```bash
farm agent --hub https://<hub>:8710 --node linux-demo \
  --token <节点令牌> --fp <证书指纹> --workdir /var/lib/farm/work --service install
```

把 `<hub>` 换成 hub 的直连地址。Windows 把 workdir 换成 `D:\farm-work`、命令换成 `farm.exe`。走组网时，先用安装包里的 `farm.toml` 配好并启动 EasyTier；本机试跑不需要组网（直接用 `127.0.0.1:8710`）。

## 常见问题

- **面板说「hub 没有配置 kit_assets」**：按 deploy-hub.md 放好资产目录后重启 hub。
- **包生成了但连不上**：先测端口（`nc -vz <hub> 8710` / `Test-NetConnection <hub> -Port 8710`）；
  组网层会本地代答 ICMP，ping 通不代表 mesh 通。
- **换 hub 证书**：所有 `hub.txt` 里的指纹都失效，重新出包或改 `hub.txt` 后重装。
- **换令牌**：面板设备详情 →「轮换令牌」，或 `farm node set <id> --rotate-token`；那台机器必须重装 agent。
- **VIP 是什么**：不是会员等级，而是组网地址 `10.144.0.0/24` 的最后一段（`10.144.0.x`）；页面里叫「组网地址末段」。
