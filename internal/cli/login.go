package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

// cmdLogin 把 hub 地址、管理令牌和证书指纹一次性写入 ~/.farm/cli.yaml。
// 第一次连接先探测 healthz 拿指纹，确认令牌可用后才落盘。
func cmdLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	token := fs.String("token", "", "管理令牌（也可用 FARM_TOKEN）")
	fp := fs.String("fp", "", "hub 证书 SHA-256 指纹（可选；不填自动探测）")
	config := fs.String("config", "", "cli 配置文件路径（默认 ~/.farm/cli.yaml）")
	insecure := fs.Bool("insecure", false, "跳过证书校验（仅本机联调）")
	parseArgs(fs, args)

	hub := strings.TrimSpace(fs.Arg(0))
	if hub == "" {
		return fmt.Errorf("用法：farm login <https://hub:8710> --token <管理令牌>")
	}
	if !strings.HasPrefix(hub, "http://") && !strings.HasPrefix(hub, "https://") {
		hub = "https://" + hub
	}
	if *token == "" {
		*token = os.Getenv("FARM_TOKEN")
	}
	if *token == "" {
		return fmt.Errorf("缺少管理令牌：加 --token，或设置 FARM_TOKEN")
	}

	probeCfg := Config{Hub: hub, Token: *token, Insecure: true}
	c, err := NewClient(probeCfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p := c.Probe(ctx, c.Endpoints()[0])
	if !p.OK {
		msg := p.Error
		if msg == "" {
			msg = "healthz 没有响应"
		}
		return fmt.Errorf("连不上 hub：%s", msg)
	}
	if p.Error != "" {
		return fmt.Errorf("hub 可达，但登录校验失败：%s", p.Error)
	}
	if *fp != "" && normalizeFP(*fp) != normalizeFP(p.FP) {
		return fmt.Errorf("证书指纹不匹配\n  期望 %s\n  实际 %s", *fp, p.FP)
	}

	path := *config
	if path == "" {
		path = DefaultConfigPath()
	}
	cfg := Config{Hub: p.Hub, Token: *token, Fingerprint: p.FP, Insecure: *insecure}
	if err := SaveConfig(path, cfg); err != nil {
		return fmt.Errorf("保存登录配置失败: %w", err)
	}
	fmt.Printf("已登录 %s\n", p.Hub)
	fmt.Printf("配置 %s\n", path)
	fmt.Printf("证书指纹 %s\n", p.FP)
	fmt.Println("下一步：farm ls")
	return nil
}
