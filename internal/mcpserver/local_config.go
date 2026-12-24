package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ConfigOptions 控制 `farm mcp config` 输出与连通性自检。
type ConfigOptions struct {
	Mode   string // local | token | domain
	Client string // claude | cursor | generic
	Addr   string // L2 访问地址（主机:端口 或完整 URL）
	Token  string // L2/L3 Bearer Token（留空用占位符）
	Domain string // L3 域名或完整 URL
	Check  bool   // 是否执行在线端点自检
}

// PrintConfig 输出对应档位的可直接粘贴客户端配置或 Hub nodes.yaml 配置片段。
func PrintConfig(ctx context.Context, opt ConfigOptions, out io.Writer) error {
	mode := strings.ToLower(strings.TrimSpace(opt.Mode))
	if mode == "" {
		mode = "local"
	}
	binPath := FarmBinPath()

	switch mode {
	case "local", "l1", "stdio":
		client := strings.ToLower(strings.TrimSpace(opt.Client))
		if client == "" {
			client = "claude"
		}
		cfg := map[string]any{
			"mcpServers": map[string]any{
				"farm": map[string]any{
					"command": binPath,
					"args":    []string{"mcp", "--stdio"},
				},
			},
		}
		raw, _ := json.MarshalIndent(cfg, "", "  ")
		fmt.Fprintf(out, "# L1 纯本机接入（0 域名 / 0 端口 / Stdio）— 目标客户端: %s\n", client)
		fmt.Fprintf(out, "# 将下方 JSON 粘贴到客户端 MCP 配置文件中即可使用：\n\n%s\n", string(raw))
		return nil

	case "token", "l2", "http", "ip":
		addr := strings.TrimRight(strings.TrimSpace(opt.Addr), "/")
		if addr == "" {
			addr = "127.0.0.1:8787"
		}
		if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
			addr = "http" + "://" + addr
		}
		endpoint := addr
		if !strings.HasSuffix(endpoint, "/mcp") {
			endpoint += "/mcp"
		}
		tok := strings.TrimSpace(opt.Token)
		if tok == "" {
			tok = "<YOUR_BEARER_TOKEN>"
		}
		cfg := map[string]any{
			"mcpServers": map[string]any{
				"farm": map[string]any{
					"url": endpoint,
					"headers": map[string]string{
						"Authorization": "Bearer " + tok,
					},
				},
			},
		}
		raw, _ := json.MarshalIndent(cfg, "", "  ")
		fmt.Fprintf(out, "# L2 无域名接入（IP / 局域网 / WireGuard · Streamable HTTP + Bearer Token）\n")
		fmt.Fprintf(out, "# 1) 服务端启动命令：\n")
		fmt.Fprintf(out, "     %s mcp --listen :8787 --auth token\n\n", binPath)
		fmt.Fprintf(out, "# 2) 客户端配置：\n%s\n\n", string(raw))
		fmt.Fprintf(out, "# 3) 连通性测试：\n")
		fmt.Fprintf(out, "     curl -fsS -H \"Authorization: Bearer %s\" -H \"Content-Type: application/json\" \\\n", tok)
		fmt.Fprintf(out, "       -d '{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"protocolVersion\":\"%s\"}}' \\\n", MCPProtoVersion)
		fmt.Fprintf(out, "       %s\n", endpoint)
		if opt.Check {
			return runEndpointCheck(ctx, strings.TrimSuffix(endpoint, "/mcp"), false, out)
		}
		return nil

	case "domain", "l3", "oauth", "https":
		dom := strings.TrimSpace(opt.Domain)
		base := ""
		if dom == "" {
			dom = "mcp.example.com"
			base = "https" + "://" + dom
		} else if strings.HasPrefix(dom, "https://") || strings.HasPrefix(dom, "http://") {
			base = strings.TrimRight(dom, "/")
			base = strings.TrimSuffix(base, "/mcp")
			dom = strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://")
		} else {
			base = "https" + "://" + strings.TrimRight(dom, "/")
		}
		fmt.Fprintf(out, "# L3 有域名接入（云端 AI 平台 · HTTPS + OAuth 2.1）\n")
		fmt.Fprintf(out, "# 平台填写的 MCP 端点地址：\n")
		fmt.Fprintf(out, "    %s/mcp\n\n", base)
		fmt.Fprintf(out, "# 方式 A（免 Nginx · 内置 Let's Encrypt 自动证书）— 在 Hub nodes.yaml 添加：\n")
		fmt.Fprintf(out, "mcp:\n  enabled: true\n  domain: %s\n  auto_tls: true\n  public_url: %s\n\n", dom, base)
		fmt.Fprintf(out, "# 方式 B（已有 Nginx / 宝塔 / Cloudflare Tunnel 反代）— 在 Hub nodes.yaml 添加：\n")
		fmt.Fprintf(out, "mcp:\n  enabled: true\n  listen: 127.0.0.1:18080\n  domain: %s\n  behind_proxy: true\n  public_url: %s\n", dom, base)
		if opt.Check {
			return runEndpointCheck(ctx, base, true, out)
		}
		return nil

	default:
		return fmt.Errorf("未知 --mode %q（可选 local / token / domain）", opt.Mode)
	}
}

func runEndpointCheck(ctx context.Context, baseURL string, checkOAuth bool, out io.Writer) error {
	fmt.Fprintf(out, "\n# 自检探测: %s\n", baseURL)
	cli := &http.Client{Timeout: 8 * time.Second}
	check := func(path string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
		if err != nil {
			return err
		}
		resp, err := cli.Do(req)
		if err != nil {
			fmt.Fprintf(out, "  [FAIL] %s -> %v\n", path, err)
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			fmt.Fprintf(out, "  [OK]   %s -> HTTP %d\n", path, resp.StatusCode)
			return nil
		}
		fmt.Fprintf(out, "  [WARN] %s -> HTTP %d\n", path, resp.StatusCode)
		return fmt.Errorf("%s returned HTTP %d", path, resp.StatusCode)
	}

	var firstErr error
	if err := check("/healthz"); err != nil && firstErr == nil {
		firstErr = err
	}
	if checkOAuth {
		if err := check("/.well-known/oauth-authorization-server"); err != nil && firstErr == nil {
			firstErr = err
		}
		if err := check("/.well-known/oauth-protected-resource"); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
