# 全端总控 · 桌面端

把本机控制台装成 Windows 服务，并配一个常驻托盘。安装包是单文件 exe，内嵌
`farm.exe`、托盘管理器、卸载器和图标，目标机器不需要 Go / .NET SDK / Node。

## 产物

| 文件 | 作用 |
|---|---|
| `dist\全端总控安装包.exe` | 交付用安装包（与 `FarmSetup.exe` 同一文件） |
| `dist\FarmSetup.exe` | 安装向导：选目录 / 端口，注册 `farm-ui` 服务，创建快捷方式和卸载入口 |
| `dist\FarmManager.exe` | 托盘 + 控制中心：服务状态、启动/停止/重启、开机自启、登录密码、打开控制台 |
| `dist\FarmSetup.exe` 内嵌的 `Uninstall.exe` | 卸载：停服务、删快捷方式与开机启动、可选保留配置 |

安装后：

- 控制台：`http://127.0.0.1:8787`（安装时可改端口）
- 服务名：`farm-ui`（Windows SCM）；`farm ui stop` / `farm ui start` 可停启；前台运行的 `farm ui` 也可用 `farm ui stop` 停止（实例记录 + 回环令牌，不强杀进程）
- 系统 PATH：安装目录会写进机器级 PATH，任意文件夹的新终端可直接运行 `farm`
- 配置：`C:\ProgramData\farm-console\cli.yaml`
- 日志：`C:\ProgramData\farm-console\ui.log`
- 登录密码：`C:\ProgramData\farm-console\ui-password`，也可在管理器的「登录密码」里查看/复制
- 登录状态：24 小时内免登录，服务重启 / 机器重启后仍有效；会话表在 `ui-sessions.json`（只存 token 哈希）

> 安装需要管理员权限（注册系统服务、写 Program Files）。托盘本身以普通用户运行；
> 安装器会给交互用户授予 `farm-ui` 的查询 / 启停 / 改启动类型权限，所以日常启停不弹 UAC。

## 构建

```powershell
powershell -ExecutionPolicy Bypass -File farm\windows\manager\build.ps1
```

构建脚本会用 `C:\env\go\bin\go.exe`（存在时）或 PATH 里的 `go` 重新编 `farm.exe`，
然后用 .NET Framework 4.x 的 `csc.exe` 编译三个 exe。产物在 `dist\`。

只重编 C#（不重编 Go）时加 `-SkipGo`。

## 托盘

- 左键：打开托盘面板（服务状态、打开控制台、启停/重启、开机自启、登录时启动托盘）
- 右键：原生菜单，同样的操作
- 双击：打开控制中心
- 托盘图标右下角的小点：绿色 = 服务运行中，灰色 = 已停止

托盘面板是独立绘制的；整体跟网页控制台共用一套浅色/深色、圆角和字体规则
（MiSans / 微软雅黑回退）。

## 卸载

从「设置 → 应用」或安装目录里的 `Uninstall.exe` 卸载。卸载会移除安装目录对应的系统 PATH 条目；默认保留
`C:\ProgramData\farm-console` 的配置与密码，下次安装可以直接接上原来的 hub；
取消勾选「保留配置与登录密码」会一并清理。
