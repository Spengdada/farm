// farm 是单二进制入口，四个身份：
//
//	farm hub    控制面，跑在云上，7x24
//	farm agent  工位端，注册成系统服务
//	farm mcp    统一 3 档 MCP 接入（纯本机 Stdio / 无域名 Token / 有域名 HTTPS）
//	farm <verb> 本机 CLI，给 Agent / 脚本 / 桌面端调用
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/spengdada/farm/internal/agent"
	"github.com/spengdada/farm/internal/cli"
	"github.com/spengdada/farm/internal/hub"
	"github.com/spengdada/farm/internal/platform"
	"github.com/spengdada/farm/internal/storage"
	"github.com/spengdada/farm/internal/svcctl"
	"github.com/spengdada/farm/internal/ui"
)

// Version 由 -ldflags "-X main.Version=..." 注入；裸 go build 也有合理默认。
var Version = "1.0.4"

func main() { os.Exit(run()) }

func run() int {
	cli.Version = Version
	if len(os.Args) < 2 {
		return cli.Main(nil)
	}
	switch os.Args[1] {
	case "hub":
		return runHub(os.Args[2:])
	case "agent":
		return runAgent(os.Args[2:])
	case "ui":
		return runUI(os.Args[2:])
	case "mcp":
		return runMCP(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("farm %s (%s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
		return 0
	default:
		return cli.Main(os.Args[1:])
	}
}

func logger(level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lv}))
}

// supervise 要么前台跑，要么按 --service 注册/卸载后交给系统服务管理器。
func supervise(label platform.Label, serviceArgs []string, action string, log *slog.Logger, body func(ctx context.Context) error) int {
	svc, err := platform.New(label, serviceArgs, body)
	if err != nil {
		fmt.Fprintln(os.Stderr, "准备服务失败: "+err.Error())
		return 1
	}
	if action != "" {
		msg, cerr := platform.Control(svc, action)
		if cerr != nil {
			fmt.Fprintln(os.Stderr, "服务操作失败: "+cerr.Error())
			return 1
		}
		if msg != "" {
			fmt.Println(msg)
		}
		return 0
	}
	// 被 SCM / systemd 拉起：必须把控制权交给它，否则会被判定启动失败。
	if !platform.Interactive() {
		if rerr := platform.Run(svc); rerr != nil {
			log.Error("服务退出", "err", rerr)
			return 1
		}
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := body(ctx); err != nil && err != context.Canceled && !strings.Contains(err.Error(), "context canceled") {
		log.Error("退出", "err", err)
		return 1
	}
	return 0
}

func runHub(args []string) int {
	if len(args) > 0 && args[0] == "init" {
		return runHubInit(args[1:])
	}
	if len(args) > 0 && (args[0] == "check-ip" || args[0] == "check-public-ip") {
		return runHubCheckPublicIP(args[1:])
	}
	if len(args) > 0 && (args[0] == "passwd" || args[0] == "password") {
		return runHubPasswd(args[1:])
	}
	fs := flag.NewFlagSet("hub", flag.ExitOnError)
	cfgPath := fs.String("config", "nodes.yaml", "权威配置文件")
	logLevel := fs.String("log", "info", "日志级别")
	action := fs.String("service", "", "install / uninstall / start / stop")
	fs.Parse(args)

	log := logger(*logLevel)
	abs, err := filepath.Abs(*cfgPath)
	if err != nil {
		abs = *cfgPath
	}

	body := func(ctx context.Context) error {
		cfg, err := hub.Load(abs)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("找不到配置 %s；空机器先跑 `farm hub init --dir <目录>`", abs)
			}
			return fmt.Errorf("加载配置: %w", err)
		}
		st, err := storage.Open(filepath.Join(cfg.StateDir, "farm.db"))
		if err != nil {
			return fmt.Errorf("打开数据库: %w", err)
		}
		defer st.Close()

		srv, err := hub.New(cfg, st, log)
		if err != nil {
			return fmt.Errorf("启动 hub: %w", err)
		}
		log.Info("hub 已启动", "listen", cfg.Listen, "tls_fingerprint", srv.Fingerprint(),
			"db", filepath.Join(cfg.StateDir, "farm.db"))
		fmt.Printf("证书指纹 %s\n", srv.Fingerprint())

		// 每小时在线备份一次，保留 7 天。禁止直接 cp 正在写入的库。
		go st.BackupLoop(ctx, filepath.Join(cfg.StateDir, "backup"), 7)
		return srv.Run(ctx)
	}

	return supervise(
		platform.Label{Name: "farm-hub", DisplayName: "farm hub", Description: "farm 全端总控 - 控制面"},
		[]string{"hub", "--config", abs, "--log", *logLevel},
		*action, log, body,
	)
}

// runHubPasswd 在 hub 本机直接改 nodes.yaml 里的运维密码哈希。
// 它不需要管理令牌，前提是你能读写 0600 的 nodes.yaml（也就是 root）。
func runHubPasswd(args []string) int {
	fs := flag.NewFlagSet("hub passwd", flag.ExitOnError)
	cfgPath := fs.String("config", "nodes.yaml", "权威配置文件")
	set := fs.String("set", "", "设置新密码；不填则提示用法")
	fs.Parse(args)

	if *set == "" {
		fmt.Fprintf(os.Stderr, "用法：farm hub passwd --config <nodes.yaml> --set <至少 %d 位>\n", hub.MinOperatorPasswordLen)
		return 2
	}
	abs, err := filepath.Abs(*cfgPath)
	if err != nil {
		abs = *cfgPath
	}
	cfg, err := hub.Load(abs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "加载配置失败: "+err.Error())
		return 1
	}
	hash, err := hub.HashOperatorPassword(*set)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	cfg.OperatorPasswordHash = hash
	if err := cfg.Save(); err != nil {
		fmt.Fprintln(os.Stderr, "保存配置失败: "+err.Error())
		return 1
	}
	fmt.Printf("运维密码已更新（只接受 10.144.0.0/24 或本机来源；运行中的 hub 请执行 farm reload）\n")
	return 0
}

func runAgent(args []string) int {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	hubURL := fs.String("hub", "", "hub 地址，多个用逗号分隔，主 hub 在前")
	nodeID := fs.String("node", "", "本节点 id，必须与 nodes.yaml 一致")
	token := fs.String("token", "", "本节点专属令牌")
	fp := fs.String("fp", "", "hub 证书指纹；多个 hub 共用同一张证书时只写一个")
	workDir := fs.String("workdir", "", "工作目录")
	insecure := fs.Bool("insecure", false, "跳过证书校验，仅联调")
	logLevel := fs.String("log", "info", "日志级别")
	action := fs.String("service", "", "install / uninstall / start / stop")
	fs.Parse(args)

	if *insecure {
		fmt.Fprintln(os.Stderr, "警告：已启用 --insecure，跳过 hub 证书指纹校验，仅限本机联调；生产环境必须配置 --fp")
	}

	// 卸载/停止只认服务名，不需要连接参数；只有真正要跑起来才校验。
	if *action == "" || *action == "install" || *action == "start" {
		if *hubURL == "" || *nodeID == "" || *token == "" {
			fmt.Fprintln(os.Stderr, "用法：farm agent --hub <url[,url...]> --node <id> --token <token> --fp <指纹> [--service install]")
			return 2
		}
		if !*insecure && strings.TrimSpace(*fp) == "" {
			fmt.Fprintln(os.Stderr, "缺少 --fp：正常模式必须配置 hub 证书指纹；仅本机联调可显式加 --insecure")
			return 2
		}
	}
	if *workDir == "" {
		if runtime.GOOS == "windows" {
			*workDir = filepath.Join(os.Getenv("ProgramData"), "farm")
		} else {
			*workDir = "/var/lib/farm"
		}
	}
	abs, err := filepath.Abs(*workDir)
	if err != nil {
		abs = *workDir
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		fmt.Fprintln(os.Stderr, "建工作目录失败: "+err.Error())
		return 1
	}

	log := logger(*logLevel)
	opts := agent.Options{
		Hub:         *hubURL,
		NodeID:      *nodeID,
		Token:       *token,
		Fingerprint: *fp,
		WorkDir:     abs,
		Insecure:    *insecure,
		Version:     Version,
	}

	body := func(ctx context.Context) error {
		a, err := agent.New(opts, log)
		if err != nil {
			return fmt.Errorf("初始化 agent: %w", err)
		}
		return a.Run(ctx)
	}

	serviceArgs := []string{"agent", "--hub", *hubURL, "--node", *nodeID,
		"--token", *token, "--workdir", abs, "--log", *logLevel}
	if *fp != "" {
		serviceArgs = append(serviceArgs, "--fp", *fp)
	}
	if *insecure {
		serviceArgs = append(serviceArgs, "--insecure")
	}

	return supervise(
		platform.Label{Name: "farm-agent", DisplayName: "farm agent", Description: "farm 全端总控 - 工位端"},
		serviceArgs, *action, log, body,
	)
}

func runUI(args []string) int {
	if len(args) > 0 && (args[0] == "password" || args[0] == "passwd") {
		return runUIPassword(args[1:])
	}
	args = normalizeUIAction(stripLegacyUIArgs(args))

	fs := flag.NewFlagSet("ui", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8787", "监听地址，默认只有本机能连")
	open := fs.Bool("open", true, "启动后自动打开浏览器")
	token := fs.String("token", "", "API 访问令牌；为空则每次启动随机生成（非回环地址必填）")
	password := fs.String("password", "", "登录密码；为空则读取密码文件，没有就生成")
	cfgPath := fs.String("config", "", "cli 配置路径，默认 ~/.farm/cli.yaml")
	logFile := fs.String("log-file", "", "服务模式日志文件；交互模式留空即可")
	action := fs.String("service", "", "install / uninstall / start / stop；也可直接 farm ui start|stop")
	var allowHosts stringList
	fs.Var(&allowHosts, "allow-host", "额外允许的 Host，可重复；非回环部署时必填")
	fs.Parse(args)

	cfg := strings.TrimSpace(*cfgPath)
	if *action == "install" && cfg == "" {
		fmt.Fprintln(os.Stderr, "服务模式必须显式指定 --config，例如 C:\\ProgramData\\farm-console\\cli.yaml")
		return 2
	}
	if *logFile != "" {
		if err := os.MkdirAll(filepath.Dir(*logFile), 0o750); err != nil {
			fmt.Fprintln(os.Stderr, "建日志目录失败: "+err.Error())
			return 1
		}
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			fmt.Fprintln(os.Stderr, "打开日志文件失败: "+err.Error())
			return 1
		}
		defer f.Close()
		log.SetOutput(f)
	}

	// 已经有一个面板在跑就直接开浏览器：一个端口只能有一个监听者，
	// 第二次 `farm ui` 再起只会拿到 bind 错误。
	if *action == "" {
		if running, ok := ui.RunningAddr(cfg, *addr); ok {
			url := "http://" + running
			fmt.Printf("控制台已在 %s 运行，直接打开浏览器（要重启先 farm ui stop）\n", url)
			if *open {
				ui.OpenBrowser(url + "/login")
			}
			return 0
		}
	}

	// 没装成服务（或服务没在跑）时 `farm ui stop` 停前台实例：读实例记录，
	// 请求它自己优雅退出。服务正在跑就继续走下面的 SCM / systemd 控制。
	if *action == "stop" {
		st := svcctl.Query(svcctl.Name)
		if !st.Running {
			pid, err := ui.StopInstance(ui.InstancePath(cfg))
			if err == nil {
				fmt.Printf("控制台已停止（PID %d）\n", pid)
				return 0
			}
			if !errors.Is(err, ui.ErrNotRunning) {
				fmt.Fprintln(os.Stderr, "停止控制台失败: "+err.Error())
				return 1
			}
		}
		if !st.Installed {
			fmt.Println("farm ui 未在运行")
			return 0
		}
	}

	ui.Version = Version
	start := func(ctx context.Context) error {
		stop := make(chan struct{})
		go func() {
			<-ctx.Done()
			close(stop)
		}()
		return ui.Run(ui.Options{
			Addr: *addr, Open: *open && *action == "",
			Token: *token, Password: *password,
			ConfigPath: cfg, AllowedHosts: allowHosts, Stop: stop,
			ServiceMode: !platform.Interactive(),
		})
	}

	serviceArgs := []string{"ui", "--addr", *addr, "--open=false", "--log-file", *logFile}
	if cfg != "" {
		serviceArgs = append(serviceArgs, "--config", cfg)
	}
	return supervise(
		platform.Label{Name: "farm-ui", DisplayName: "全端总控 控制台", Description: "farm 全端总控 - 本机控制台"},
		serviceArgs, *action, logger("info"), start,
	)
}

// stripLegacyUIArgs 兼容旧脚本里的 --allow-exec；面板现在始终是完全权限，
// 这个参数不再有任何作用，直接吞掉，避免旧快捷方式启动失败。
func stripLegacyUIArgs(args []string) []string {
	out := args[:0]
	for _, a := range args {
		if a == "--allow-exec" || a == "-allow-exec" ||
			strings.HasPrefix(a, "--allow-exec=") || strings.HasPrefix(a, "-allow-exec=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// normalizeUIAction 让 farm ui start/stop/restart 等价于
// farm ui --service start/stop/restart，省掉一个不直观的参数。
func normalizeUIAction(args []string) []string {
	if len(args) == 0 {
		return args
	}
	switch args[0] {
	case "start", "stop", "restart":
		return append([]string{"--service", args[0]}, args[1:]...)
	}
	return args
}

// runUIPassword 查看或重置面板登录密码。面板没在运行时也能用。
func runUIPassword(args []string) int {
	fs := flag.NewFlagSet("ui password", flag.ExitOnError)
	cfgPath := fs.String("config", "", "cli 配置路径，默认 ~/.farm/cli.yaml")
	set := fs.String("set", "", "设置新密码；不填则只查看当前密码")
	fs.Parse(args)

	path := ui.PasswordPath(*cfgPath)
	if *set != "" {
		if len(*set) < ui.MinPasswordLen {
			fmt.Fprintf(os.Stderr, "密码至少 %d 个字符\n", ui.MinPasswordLen)
			return 1
		}
		if err := ui.WritePassword(path, *set); err != nil {
			fmt.Fprintln(os.Stderr, "保存密码失败: "+err.Error())
			return 1
		}
		fmt.Printf("登录密码已更新：%s\n", path)
		fmt.Println("正在运行的面板需要重启，或在「设置 → 修改密码」里修改才会立即生效。")
		return 0
	}

	pw, ok, err := ui.ReadPassword(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取密码失败: "+err.Error())
		return 1
	}
	if !ok {
		pw, err = ui.GeneratePassword()
		if err != nil {
			fmt.Fprintln(os.Stderr, "生成密码失败: "+err.Error())
			return 1
		}
		if err := ui.WritePassword(path, pw); err != nil {
			fmt.Fprintln(os.Stderr, "保存密码失败: "+err.Error())
			return 1
		}
		fmt.Println("还没有设置登录密码，已生成：")
	}
	fmt.Printf("登录密码：%s\n", pw)
	fmt.Printf("密码文件：%s\n", path)
	return 0
}

// stringList 是 flag.Var 用的可重复参数。
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}
