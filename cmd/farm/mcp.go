package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spengdada/farm/internal/mcpserver"
)

// runMCP 统一「纯本机 / 无域名 / 有域名」3 档零门槛 MCP 接入入口。
func runMCP(args []string) int {
	mcpserver.LocalServerVersion = Version
	if len(args) > 0 && args[0] == "config" {
		return runMCPConfig(args[1:])
	}

	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	stdio := fs.Bool("stdio", false, "L1 纯本机：Stdio 管道直连（不监听端口，无 --listen/--domain 时默认）")
	listen := fs.String("listen", "", "L2 无域名：Streamable HTTP 监听地址（例如 127.0.0.1:8787 或 :8787）")
	authMode := fs.String("auth", "token", "HTTP 鉴权模式（默认 token）")
	token := fs.String("token", "", "Bearer Token；为空时自动生成随机令牌并打印一次")
	domain := fs.String("domain", "", "L3 有域名：域名（如 mcp.example.com），默认启用 Let's Encrypt 自动 HTTPS")
	behindProxy := fs.Bool("behind-proxy", false, "L3 反代模式：由已有 Nginx / 宝塔 / Cloudflare Tunnel 终止 TLS")
	certDir := fs.String("cert-dir", "", "L3 自动证书缓存目录（默认 ~/.farm/autocert）")
	fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// L1 纯本机：显式 --stdio，或未指定 --listen 与 --domain 时默认走 Stdio。
	if *stdio || (strings.TrimSpace(*listen) == "" && strings.TrimSpace(*domain) == "") {
		if err := mcpserver.RunLocalStdio(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "farm mcp (stdio) 退出:", err)
			return 1
		}
		return 0
	}

	if strings.ToLower(strings.TrimSpace(*authMode)) != "token" {
		fmt.Fprintf(os.Stderr, "提示：独立 CLI `farm mcp` 当前仅支持 --auth token；云端 OAuth 2.1 请在 Hub nodes.yaml 启用 mcp.enabled: true（可用 `farm mcp config --mode domain` 查看配置）\n")
	}

	err := mcpserver.RunLocalHTTP(ctx, mcpserver.LocalHTTPOptions{
		Listen:       strings.TrimSpace(*listen),
		Token:        strings.TrimSpace(*token),
		Domain:       strings.TrimSpace(*domain),
		BehindProxy:  *behindProxy,
		CertCacheDir: strings.TrimSpace(*certDir),
	}, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "farm mcp (http) 启动失败:", err)
		return 1
	}
	return 0
}

func runMCPConfig(args []string) int {
	fs := flag.NewFlagSet("mcp config", flag.ExitOnError)
	mode := fs.String("mode", "local", "接入档位：local（纯本机）/ token（无域名）/ domain（有域名）")
	client := fs.String("client", "claude", "目标客户端（local 模式）：claude / cursor / generic")
	addr := fs.String("addr", "", "L2 访问地址（如 127.0.0.1:8787）")
	token := fs.String("token", "", "Bearer Token（留空用占位符）")
	domain := fs.String("domain", "", "L3 域名或完整 URL（如 mcp.example.com）")
	check := fs.Bool("check", false, "执行在线端点与 OAuth 元数据自检")
	fs.Parse(args)

	if err := mcpserver.PrintConfig(context.Background(), mcpserver.ConfigOptions{
		Mode:   *mode,
		Client: *client,
		Addr:   *addr,
		Token:  *token,
		Domain: *domain,
		Check:  *check,
	}, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
