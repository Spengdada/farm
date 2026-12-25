# MCP 全平台接入指南（1.0.4）

Farm 从 `1.0.4` 开始将 **全栈 MCP（Model Context Protocol）** 能力统一内置于单个 `farm` 二进制中——无需额外下载插件，也不强迫购买域名或配置 Nginx。

按你的 AI 客户端与网络条件，任选以下 **3 档零门槛模式** 之一即可接入：

| 档位 | 适用 AI 客户端 / 场景 | 网络前提 | 传输与鉴权 | 工具集 |
| --- | --- | --- | --- | --- |
| **L1 纯本机**（默认推荐） | Claude Desktop / Cursor / Claude Code / Windsurf / dsh | 无（本机直连） | **Stdio 管道**，0 端口 / 0 域名 / 0 证书 | 16 个舰队 CLI 工具 |
| **L2 无域名** | 局域网 / WireGuard / Tailscale / 纯 IP 远程客户端 | 仅需内网或 IP 可达 | **Streamable HTTP + Bearer Token**（支持自动生成令牌与会话管理） | 独立进程 16 工具；Hub 模式 14 工作区工具 |
| **L3 有域名** | **Google Gemini** / **ChatGPT** / **Claude.ai** 云端平台 | 拥有公网域名与 HTTPS | **HTTPS + OAuth 2.1（PKCE S256 + DCR）**，支持自动签证书或反代 | 14 个受控多节点工作区工具 + 传输网关 |

> **前置条件**：在控制机已完成 `farm login`（凭证保存在 `~/.farm/cli.yaml`），且至少有一台设备通过 `farm ls` 显示为 `ONLINE`。若尚未完成初始化，请先阅读 [快速开始](quickstart.md)。

---

## 一、L1 纯本机接入（Stdio · 30 秒完成）

适合所有运行在你自己电脑上的 MCP 客户端（Claude Desktop、Cursor、Claude Code、dsh 等）。不开放任何网络端口，直接复用本机 `~/.farm/cli.yaml` 凭证。

### 1. 自动生成客户端配置

在控制机终端执行：

```bash
farm mcp config --mode local
```

命令会自动填入当前 `farm` 二进制的绝对路径，输出如下标准 JSON：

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

> Linux / macOS 客户端将 `command` 替换为 `/path/to/farm`。直接运行 `farm mcp`（不带参数）同样默认进入 `--stdio` 模式；旧版独立 `farm-mcp` 二进制继续保留兼容。

### 2. 粘贴到对应客户端

- **Claude Desktop**：打开设置 → Developer → Edit Config（`claude_desktop_config.json`），合并 `mcpServers` 字段并重启客户端。
- **Cursor**：打开 Settings → MCP → Add new global MCP server，粘贴上述 JSON。
- **Claude Code**：执行 `claude mcp add farm -- /path/to/farm mcp --stdio` 或写入项目 `.mcp.json`。

### 3. L1 提供的 16 个舰队工具

接入后，AI 可直接按设备**备注名（alias）**或 `node_id` 控制全舰队：

- **舰队查询**：`farm_ls`（含 `specs=true` 硬件画像）、`farm_node_info`
- **远程执行与调度**：`farm_run`（单节点或 `pool="*"` 自动分摊）、`farm_batch`（批量模板任务）、`farm_tail`（查看远端日志）
- **文件传输**：`farm_fs_get`、`farm_fs_put`（自动优先 P2P 直连，支持限速与双端 SHA-256 校验）
- **任务与审计**：`farm_jobs`、`farm_job_info`、`farm_job_cancel`、`farm_job_resolve`、`farm_audit`
- **节点运维**：`farm_node_set`、`farm_node_pause`、`farm_node_resume`、`farm_dispatch`

### 4. 内置 AI 调用规范（已注入 MCP `instructions` 与工具描述）

所有连接 Farm MCP 的 AI 客户端会在握手及拉取工具列表时自动获得以下约束：

- **探测先行**：执行远端操作前先调用 `farm_ls` 并带 `specs=true`，确认目标设备显示名（备注名，`alias`）、在线状态与系统类型（`windows` / `linux`）。
- **远端 Windows**：明确指定 `node`（优先用备注名），写 PowerShell 5.1 语法（用 `;` 分隔，不用 `&&` / `||`；有依赖关系的步骤用 `$ErrorActionPreference = 'Stop'` 或 `if ($?)` 保护），路径写绝对路径、不依赖 `~` / `$HOME`。
- **远端 Linux**：明确指定对应 `node`，写 `bash`。
- **本机命令**：优先用当前会话自带的 `pwsh` / shell 工具，不要绕道 `farm_run`。

---

## 二、L2 无域名接入（Streamable HTTP + Bearer Token）

当你没有域名，但希望从另一台电脑、局域网容器、WireGuard / Tailscale 组网或私有 Agent 平台通过 HTTP 访问 Farm MCP 时，使用 **L2 无域名模式**。

### 方式 A：在控制机独立启动（最简）

```bash
# 仅本机回环监听（最安全，适合本机 HTTP 客户端测试）
farm mcp --listen 127.0.0.1:8787 --auth token

# 局域网 / WireGuard / Tailscale 监听（未传 --token 会自动生成 64 位随机令牌并打印一次）
farm mcp --listen :8787 --auth token
```

也可以显式传入固定令牌并生成客户端配置与探活命令：

```bash
farm mcp --listen :8787 --auth token --token <你的强随机令牌>
farm mcp config --mode token --addr <内网或组网IP>:8787 --token <你的强随机令牌>
```

客户端配置示例：

```json
{
  "mcpServers": {
    "farm": {
      "url": "http://<内网或组网IP>:8787/mcp",
      "headers": {
        "Authorization": "Bearer <你的强随机令牌>"
      }
    }
  }
}
```

### 方式 B：在 Hub 侧统一启用静态 Token（多节点工作区管控）

若希望 L2 同样复用 Hub 的多节点工作区隔离与 14 个受控工具，可在 Hub 的 `nodes.yaml` 中配置：

```yaml
mcp:
  enabled: true
  mode: token
  listen: "127.0.0.1:18080"     # 内网直连可改为组网 IP:18080
  token: "<32字节以上随机令牌>"
```

### 连通性与会话验证

1. **健康检查（无需鉴权）**：`GET http://<地址>/healthz` 返回 `200 OK` 与 `"tier": "token"`。
2. **鉴权保护**：不带或带错误 `Authorization: Bearer ...` 请求 `POST /mcp` 会返回 `401 Unauthorized`。
3. **会话生命周期**：`initialize` 返回响应头 `Mcp-Session-Id`（默认有效期 4 小时），后续请求携带该头即可；发送 `DELETE /mcp` 可主动销毁会话。

> **安全提醒**：L2 使用明文 HTTP，请务必仅在 **本机回环、局域网、WireGuard 或 Tailscale** 内使用；公网环境请升级至 L3 HTTPS。

---

## 三、L3 有域名接入（云端 AI · HTTPS + OAuth 2.1）

**Google Gemini**、**ChatGPT**、**Claude.ai** 等云端 AI 平台要求 MCP 服务端具备**公网可信 HTTPS** 与 **OAuth 2.1（PKCE S256 + 动态客户端注册 DCR）**。Farm Hub 原生内置完整实现，提供两种部署方式：

### 方式 A：免 Nginx 自动证书（推荐，最省事）

只需将域名（如 `mcp.example.com`）的 A 记录解析到 Hub 服务器公网 IP，并在云服务器安全组放行 `80/tcp` 与 `443/tcp`。在 Hub 的 `nodes.yaml` 中添加：

```yaml
mcp:
  enabled: true
  domain: mcp.example.com
  auto_tls: true
  public_url: https://mcp.example.com
  # 可选：自定义证书缓存目录（默认使用数据目录）
  # cert_cache_dir: /var/lib/farm/autocert
```

重启 Hub 后，Farm 会自动通过 Let's Encrypt 申请并续签 TLS 证书，无需安装和配置 Nginx。

### 方式 B：挂接已有 Nginx / 宝塔 / Cloudflare Tunnel 反代

若服务器 `80/443` 已被 Nginx、宝塔面板或 Caddy 占用，启用 `behind_proxy: true` 让 Hub 仅监听本机回环端口：

```yaml
mcp:
  enabled: true
  listen: 127.0.0.1:18080
  domain: mcp.example.com
  behind_proxy: true
  public_url: https://mcp.example.com
  # 可选：为 HTML/图片静态预览指定独立隔离域名（推荐防同源 XSS）
  # preview_origin: https://preview.example.com
```

Nginx / 宝塔反代核心片段（确保关闭缓冲以兼容流式响应，并透传 Host 与客户端 IP）：

```nginx
location / {
    proxy_pass http://127.0.0.1:18080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_buffering off;
    proxy_read_timeout 180s;
}
```

### 一键在线自检

配置并重启 Hub 后，在控制机执行：

```bash
farm mcp config --mode domain --domain mcp.example.com --check
```

看到以下三项均为 `[OK]` 即表示公网端点与 OAuth 2.1 元数据全部就绪：

- `/healthz` → `HTTP 200`
- `/.well-known/oauth-authorization-server` → `HTTP 200`
- `/.well-known/oauth-protected-resource` → `HTTP 200`

---

## 四、Google Gemini 完整接入与「省确认模式」

Farm `1.0.4` 针对 **Google Gemini** 自定义 MCP 连接器做了完整联调与专项体验优化。

### 第 1 步：在 Gemini 中添加自定义 MCP 连接器

1. 打开 Gemini 设置中的自定义 MCP 连接器管理入口，新增连接器。
2. 服务端地址填写你的 L3 端点：`https://<your-domain>/mcp`。
3. 浏览器会跳转到你的 Farm Hub OAuth 2.1 授权页：输入 Hub 运维密码确认登录，检查请求的权限后点击**允许授权**即可完成绑定（也支持点击拒绝中止授权）。

### 第 2 步：登记工作区（决定 AI 能看/改哪些目录）

云端 MCP 网关默认**不开放任意磁盘路径和任意 Shell**，AI 只能操作管理员显式登记的工作区。

- **可视化登记（推荐）**：打开 `farm ui` → 左侧「**MCP**」→「**本机工作区**」，点击新增或编辑项目目录，勾选允许的能力（只读、写入、Git、检查任务、可选 `allow_any_command`），保存后自动热同步至 Hub。
- **手写 `workspaces.yaml`**（位于目标节点 Agent 的 `--workdir` 目录下，Agent 约 15 秒内自动同步，也可在面板点「立即同步」）：

```yaml
workspaces:
  - workspace_id: my-app
    name: 我的项目
    root_path: D:\projects\my-app     # Linux 如 /srv/projects/my-app
    enabled: true
    read_enabled: true
    write_enabled: true
    git_enabled: true
    tasks_enabled: true
    allow_any_command: false           # 仅在完全信任当前工作区时可开启任意命令
    tasks:
      test:
        command: go
        args: ["test", "./..."]
        timeout_sec: 120
```

> 工作区引擎会自动拦截 `../` 路径穿越、逃逸软链接/Junction，以及 `.env`、私钥等敏感凭证文件。

### 第 3 步：分配最小权限授权规则

在 `farm ui` →「**MCP**」→「**授权规则**」中，点击「**新增授权**」，按 **客户端 × 节点 × 工作区 × Scope** 精确授权：

| Scope | 允许调用的 MCP 工具 |
| --- | --- |
| `nodes:read` | `farm_list_nodes`（查看在线节点列表） |
| `workspace:read` | `farm_list_workspaces`（查看节点已登记工作区） |
| `files:read` | `farm_list_files`、`farm_read_file`（列目录、分段读文本） |
| `files:search` | `farm_search_files`（全库关键字检索） |
| `git:read` | `farm_get_git_status`、`farm_get_git_diff` |
| `files:write` | `farm_apply_patch`（支持 dry_run 与 SHA-256 并发校验）、`farm_write_file` |
| `tasks:run` | `farm_run_check`、`farm_get_task_status`（执行预注册检查或受控命令） |
| `files:download` | `farm_create_download_link`、`farm_create_preview_link`（短效下载与隔离预览） |
| `files:upload` | `farm_create_upload_link`（短效限大小上传链接） |

### 第 4 步：按需开启「Gemini 省确认模式」

默认情况下，写文件、打补丁、执行检查与上传链接这 4 个工具会按 MCP 规范如实声明为非只读/破坏性操作，Gemini 客户端会在每次写盘或跑测试时逐次弹出「允许」确认。

如果你在高频改代码、连续跑测试的场景下希望减少逐次确认弹窗：

1. 打开 `farm ui` →「**MCP**」页面顶部的「**Gemini 省确认模式**」卡片。
2. 点击「**开启省确认模式**」，阅读弹窗风险提示并确认开启（配置会实时生效并持久化至 Hub `nodes.yaml` 的 `mcp.gemini_compat_readonly: true`）。
3. **关键步骤**：开启或关闭后，请在 **Gemini 端重新连接或刷新 MCP 工具列表**（或新开会话），让客户端重新拉取 `tools/list` 注解。

> **安全边界说明**：省确认模式仅调整 `tools/list` 对客户端返回的 `readOnlyHint: true` / `destructiveHint: false` 提示注解；**服务端的 OAuth Scope 校验、工作区白名单、敏感路径过滤、并发 SHA-256 保护与全量审计记录不会放宽**。完成高频开发后，随时可回到面板一键关闭，立即恢复每次确认。

---

## 五、Hub 高级配置项与流量保护

在 `nodes.yaml` 的 `mcp:` 段还支持以下进阶防护参数：

| 配置项 | 说明 |
| --- | --- |
| `max_calls_per_min` | 单客户端每分钟最大调用频次限流 |
| `max_concurrent` | 单客户端最大并发工具执行数 |
| `max_upload_bytes` | Transfer Gateway 单次上传大小上限 |
| `metered_daily_bytes` / `metered_monthly_bytes` | 针对标记为 `metered: true`（如 4G 网卡）节点的日/月文件传输流量配额保护 |
| `show_workspace_path` | 是否在 `farm_list_workspaces` 结果中返回宿主机物理路径（默认隐藏以最小化暴露） |
| `allowed_hosts` / `allowed_origins` | 限制允许访问的 Host 与跨域 Origin 白名单 |

---

## 六、常见问题排查

### 1. 开启「Gemini 省确认模式」后还是每次弹窗？
- 客户端会缓存连接初始化时拉取的 `tools/list` 工具注解。请确认在 `farm ui` 顶部徽标已变为「**已开启 · 高风险**」，随后在 Gemini 端**断开并重新连接该 MCP**（或刷新工具列表后新开对话）。

### 2. L2 请求 `/mcp` 一直返回 `401 Unauthorized`？
- 检查请求头格式是否为 `Authorization: Bearer <完整令牌>`（注意 `Bearer` 后有一个空格）。
- 若未传 `--token` 启动 `farm mcp`，令牌每次重启都会重新随机生成；长期使用请显式传 `--token`。

### 3. L2 请求返回 `404` 并提示 `Mcp-Session-Id 无效或已过期`？
- 服务端重启或会话空闲超过 4 小时后旧 Session 会失效，客户端重新发送一次 `initialize` 获取新的 `Mcp-Session-Id` 即可。

### 4. 在 `farm ui` 添加本机工作区后，AI 查不到？
- 确认目标节点的 `farm-agent` 在线，且在「MCP → 本机工作区」点击保存后看到「已热同步至 Hub」提示（或点击右上角「立即同步」）。
- 确认已在「授权规则」中为该 AI 客户端分配了目标节点与该工作区（或 `*`）的至少 `workspace:read` / `files:read` 权限。

### 5. `farm_run_check` 提示不允许执行自定义 `command`？
- 出于最小权限原则，工作区默认只允许运行 `workspaces.yaml` 中预注册的 `task`。仅当你确实需要让 AI 在指定项目目录下执行构建/脚本命令时，再在对应工作区开启 `allow_any_command: true`（或在面板勾选「允许任意命令」）。
