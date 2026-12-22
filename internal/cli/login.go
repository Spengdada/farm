package cli

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

// cmdLogin 把 hub 地址、管理令牌和证书指纹一次性写入 ~/.farm/cli.yaml。
//
// 首次登录严格分成两个阶段，确保管理员令牌不会在证书身份确认前离开本机：
//  1. 匿名 TLS 握手读取证书指纹，与 --fp（或交互确认）比对；
//  2. 指纹可信后才创建钉死该指纹的客户端，带令牌验证 healthz / 节点表并落盘。
func cmdLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	token := fs.String("token", "", "管理令牌（也可用 FARM_TOKEN）")
	fp := fs.String("fp", "", "hub 证书 SHA-256 指纹（可信渠道获得；不填则交互确认）")
	config := fs.String("config", "", "cli 配置文件路径（默认 ~/.farm/cli.yaml）")
	parseArgs(fs, args)

	hub := strings.TrimSpace(fs.Arg(0))
	if hub == "" {
		return fmt.Errorf("用法：farm login <https://hub:8710> --token <管理令牌> --fp <证书指纹>")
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
	endpoint := Config{Hub: hub}.Endpoints()[0]
	if strings.HasPrefix(endpoint, "http://") {
		return fmt.Errorf("登录必须使用 https:// 地址（http 明文会把管理令牌暴露在链路上）")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 阶段 A：匿名探测证书指纹。此阶段没有任何 HTTP 请求，更不带令牌。
	probedFP, err := ProbeFingerprint(ctx, endpoint)
	if err != nil {
		return fmt.Errorf("连不上 hub：%w", err)
	}

	switch {
	case strings.TrimSpace(*fp) != "":
		if normalizeFP(*fp) != normalizeFP(probedFP) {
			return fmt.Errorf("证书指纹不匹配，已中止，未发送管理令牌\n  期望 %s\n  实际 %s", *fp, probedFP)
		}
	default:
		if !confirmFingerprint(probedFP) {
			return fmt.Errorf("未确认证书指纹，已中止，未发送管理令牌\n  实际指纹 %s\n  下次可加 --fp %s", probedFP, probedFP)
		}
	}

	// 阶段 B：指纹已可信，创建钉死该指纹的客户端，此时才允许携带 Bearer 令牌。
	cfg := Config{Hub: endpoint, Token: *token, Fingerprint: probedFP}
	c, err := NewClient(cfg)
	if err != nil {
		return err
	}
	p := c.Probe(ctx, endpoint)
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
	if p.FP != "" && normalizeFP(p.FP) != normalizeFP(probedFP) {
		return fmt.Errorf("hub 自报的证书指纹与 TLS 握手证书不一致，已中止\n  TLS  %s\n  自报 %s", probedFP, p.FP)
	}

	path := *config
	if path == "" {
		path = DefaultConfigPath()
	}
	saveHub := p.Hub
	if saveHub == "" {
		saveHub = endpoint
	}
	if err := SaveConfig(path, Config{Hub: saveHub, Token: *token, Fingerprint: probedFP}); err != nil {
		return fmt.Errorf("保存登录配置失败: %w", err)
	}
	fmt.Printf("已登录 %s\n", saveHub)
	fmt.Printf("配置 %s\n", path)
	fmt.Printf("证书指纹 %s\n", probedFP)
	fmt.Println("下一步：farm ls")
	return nil
}

// confirmFingerprint 只在交互终端里让用户明确确认指纹；非交互环境（管道、CI）
// 直接拒绝，要求通过可信渠道拿到指纹后显式传 --fp。
func confirmFingerprint(fp string) bool {
	fi, err := os.Stdin.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		fmt.Fprintf(os.Stderr, "未提供 --fp，且当前不是交互终端，无法确认 hub 证书指纹。\n  hub 证书指纹 %s\n  核对无误后重试：farm login <hub> --token <令牌> --fp %s\n", fp, fp)
		return false
	}
	fmt.Fprintf(os.Stderr, "hub 证书指纹（SHA-256）：\n  %s\n", fp)
	fmt.Fprint(os.Stderr, "请与 hub 端显示的指纹核对。确认信任并继续？输入 yes 确认：")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "yes" || line == "y"
}
