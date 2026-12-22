package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spengdada/farm/internal/acl"
	"github.com/spengdada/farm/internal/hub"
	"github.com/spengdada/farm/internal/netcheck"
)

// runHubInit 是「空机器 → 能启动的 hub」的唯一入口。
//
// 它只做四件事：建目录、生成管理员令牌、生成/复用自签证书、写 nodes.yaml。
// 所有值都走安全默认：目录 0700、配置 0600、TLS 必开、节点表可以为空
// （空表也能启动，补节点不用改文件）。
func runHubInit(args []string) int {
	fs := flag.NewFlagSet("hub init", flag.ExitOnError)
	dir := fs.String("dir", defaultHubDir(), "state 目录（配置、证书、数据库都放这里）")
	listen := fs.String("listen", "0.0.0.0:8710", "hub 监听地址")
	publicURL := fs.String("public-url", "", "下发给设备的 hub 地址，如 https://1.2.3.4:8710；默认按固定公网 IP 自检结果生成")
	force := fs.Bool("force", false, "覆盖已有配置（会换掉管理员令牌）")
	asJSON := fs.Bool("json", false, "输出 JSON（供脚本消费，仍然含一次性的管理员令牌）")
	allowDynamicIP := fs.Bool("allow-dynamic-ip", false, "跳过固定公网 IP 自检（确认地址不会变时用）")
	adminTokenFile := fs.String("admin-token-file", "", "从文件读取管理员令牌（给自动化安装用；读完请删除该文件）")
	meshName := fs.String("mesh-name", "farm", "EasyTier 网络名")
	meshSecret := fs.String("mesh-secret", "", "EasyTier 网络密钥（要生成安装包就填）")
	var peers stringList
	fs.Var(&peers, "peer", "EasyTier peer 地址，可重复，如 tcp://relay:11010")
	fs.Parse(args)

	abs, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "目录不合法: "+err.Error())
		return 1
	}
	cfgPath := filepath.Join(abs, "nodes.yaml")
	if _, err := os.Stat(cfgPath); err == nil && !*force {
		fmt.Fprintf(os.Stderr, "已存在配置：%s\n要重新初始化请加 --force（会换掉管理员令牌，已接入的节点保留不了）\n", cfgPath)
		return 1
	}
	gateOut := io.Writer(os.Stdout)
	if *asJSON {
		gateOut = os.Stderr
	}
	gateOK, detectedIP := hubPublicIPGate(*listen, *allowDynamicIP, gateOut)
	if !gateOK {
		return 1
	}
	if p := strings.TrimSpace(*publicURL); p != "" {
		u, uerr := url.Parse(p)
		if uerr != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			fmt.Fprintln(os.Stderr, "--public-url 必须是 http(s)://host[:port] 形式的完整地址")
			return 1
		}
		*publicURL = strings.TrimRight(p, "/")
	} else if detectedIP != "" {
		_, port, perr := net.SplitHostPort(*listen)
		if perr != nil || port == "" {
			port = "8710"
		}
		*publicURL = "https://" + net.JoinHostPort(detectedIP, port)
	}

	if err := os.MkdirAll(abs, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "建目录失败: "+err.Error())
		return 1
	}
	_ = os.Chmod(abs, 0o700)
	// 先把安装包资产目录建出来，面板里点下载时才不会因为目录不存在而报错。
	_ = os.MkdirAll(filepath.Join(abs, "kit-assets"), 0o755)

	tok := ""
	if *adminTokenFile != "" {
		b, rerr := os.ReadFile(*adminTokenFile)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "读取管理员令牌文件失败: "+rerr.Error())
			return 1
		}
		tok = strings.TrimSpace(string(b))
		if len(tok) < 16 {
			fmt.Fprintln(os.Stderr, "管理员令牌至少 16 个字符")
			return 1
		}
	} else {
		var gerr error
		tok, gerr = randomHex(32)
		if gerr != nil {
			fmt.Fprintln(os.Stderr, "生成管理员令牌失败: "+gerr.Error())
			return 1
		}
	}

	certPath := filepath.Join(abs, "hub.crt")
	keyPath := filepath.Join(abs, "hub.key")
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	if h, _, err := net.SplitHostPort(*listen); err == nil && h != "" && h != "0.0.0.0" && h != "::" {
		hosts = append(hosts, h)
	}
	_, fp, err := hub.EnsureCert(certPath, keyPath, hosts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成证书失败: "+err.Error())
		return 1
	}

	tokenKeyPath := filepath.Join(abs, "token.key")
	if _, err := hub.LoadOrCreateTokenKey(tokenKeyPath); err != nil {
		fmt.Fprintln(os.Stderr, "生成令牌密钥失败: "+err.Error())
		return 1
	}
	_ = acl.AllowCurrentUser(tokenKeyPath)

	cfg := &hub.Config{
		Listen:     *listen,
		PublicURL:  *publicURL,
		StateDir:   abs,
		TLS:        hub.TLSConfig{Cert: certPath, Key: keyPath},
		AdminToken: tok,
		SourcePath: cfgPath,
		KitAssets:  filepath.Join(abs, "kit-assets"),
		TokenKey:   tokenKeyPath,
		Nodes:      []hub.NodeConfig{},
	}
	if *meshSecret != "" {
		cfg.Mesh = hub.MeshConfig{
			NetworkName: *meshName, NetworkSecret: *meshSecret,
			Peers: peers, MTU: 1200, RelayWhitelist: "__none__",
		}
	}
	if err := cfg.EnableTokenEncryption(); err != nil {
		fmt.Fprintln(os.Stderr, "加载令牌密钥失败: "+err.Error())
		return 1
	}
	if err := cfg.Save(); err != nil {
		fmt.Fprintln(os.Stderr, "写配置失败: "+err.Error())
		return 1
	}
	// 交互式初始化（非服务）时，Harden 会把当前用户也挡在外面；补回来。
	_ = acl.AllowCurrentUser(cfgPath)

	if *asJSON {
		out := map[string]any{
			"config": cfgPath, "state_dir": abs, "listen": *listen,
			"fingerprint": fp, "public_url": *publicURL,
		}
		// 令牌来自文件时调用方本来就知道它，不再回显，避免进任务日志。
		if *adminTokenFile == "" {
			out["admin_token"] = tok
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
		return 0
	}

	fmt.Println()
	fmt.Println("hub 初始化完成")
	fmt.Println("  配置      " + cfgPath)
	fmt.Println("  state     " + abs)
	fmt.Println("  监听      " + *listen)
	if *publicURL != "" {
		fmt.Println("  对外地址  " + *publicURL)
	}
	fmt.Println("  证书指纹  " + fp)
	fmt.Println()
	fmt.Println("管理员令牌（只显示这一次，请立刻存进 ~/.farm/cli.yaml 或密码管理器）：")
	fmt.Println("  " + tok)
	fmt.Println()
	fmt.Println("下一步：")
	loginURL := hubLoginURL(*listen)
	if *publicURL != "" {
		loginURL = *publicURL
	}
	fmt.Printf("  登录 CLI：farm login %s --token %s --fp %s\n", loginURL, tok, fp)
	fmt.Printf("  farm hub --config %q\n", cfgPath)
	fmt.Println("  浏览器打开面板：farm ui（在 hub 机器上跑，默认只监听 127.0.0.1）")
	fmt.Println()
	fmt.Println("要生成安装包，还需在 nodes.yaml 填 mesh.network_secret 与 mesh.peers，")
	fmt.Println("并把各平台二进制放进 kit_assets 目录（见 docs/guide/deploy-hub.md）。")
	fmt.Println()
	return 0
}

// hubLoginURL 把 --listen 的端口一起带进「下一步」的提示。
// 只拼 host 会把 127.0.0.1:8710 打成 https://127.0.0.1（443），照抄就连不上。
func hubLoginURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		host, port = "127.0.0.1", "8710"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "https://" + net.JoinHostPort(host, port)
}

// hubPublicIPGate 是 hub 安装前的固定公网 IP 自检：hub 地址会被写进每台设备的配置，
// 没有固定公网 IP 时其它设备访问不到或地址会变。监听回环地址时跳过（本机试跑）。
func hubPublicIPGate(listen string, allowDynamic bool, out io.Writer) (bool, string) {
	if host, _, err := net.SplitHostPort(listen); err == nil && netcheck.IsLoopbackHost(host) {
		fmt.Fprintln(out, "固定公网 IP 自检：监听回环地址，跳过（仅本机试跑）")
		return true, ""
	}
	rep := netcheck.CheckFixedPublicIPv4()
	fmt.Fprintln(out, rep.Summary)
	if rep.OK {
		return true, rep.IPv4
	}
	if allowDynamic {
		fmt.Fprintln(out, "已指定 --allow-dynamic-ip：跳过固定公网 IP 自检，继续初始化。")
		return true, ""
	}
	fmt.Fprintln(os.Stderr, "hub 需要一个固定公网 IP：请在云主机绑定公网 IP / 弹性公网 IP，或换一台有固定公网地址的机器。")
	fmt.Fprintln(os.Stderr, "确认地址不会变、或只是在组网内使用：加 --allow-dynamic-ip 再跑一次。")
	return false, ""
}

// defaultHubDir 按平台给一个符合系统习惯的 state 目录。
func defaultHubDir() string {
	if runtime.GOOS == "windows" {
		if pd := os.Getenv("ProgramData"); pd != "" {
			return filepath.Join(pd, "farm")
		}
		return `C:\ProgramData\farm`
	}
	return "/var/lib/farm"
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
