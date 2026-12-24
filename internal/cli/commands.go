package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/spengdada/farm/internal/acl"
	"github.com/spengdada/farm/internal/kit"
	"github.com/spengdada/farm/internal/nodeos"
	"github.com/spengdada/farm/internal/protocol"
)

// 输出截断阈值。AI 上下文窗口很贵，超过这个量必须砍。
const (
	maxLines = 200
	headLine = 80
	tailLine = 100
)

// exitError 携带任务退出码，让 shell / Agent 能按码判断。
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// Main 是 cli 子命令的总入口，返回进程退出码。
func Main(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "ls", "nodes":
		err = cmdLs(rest)
	case "node":
		err = cmdNodeRoute(rest)
	case "run":
		err = cmdRun(rest)
	case "batch":
		err = cmdBatch(rest)
	case "update":
		err = cmdUpdate(rest)
	case "dispatch":
		err = cmdDispatch(rest)
	case "tail":
		err = cmdTail(rest)
	case "fs":
		err = cmdFs(rest)
	case "job":
		err = cmdJob(rest)
	case "cancel":
		err = cmdCancel(rest)
	case "token":
		err = cmdToken(rest)
	case "health":
		err = cmdHealth(rest)
	case "login":
		err = cmdLogin(rest)
	case "reload":
		err = cmdReload(rest)
	case "metrics":
		err = cmdMetrics(rest)
	case "audit":
		err = cmdAudit(rest)
	case "help", "-h", "--help":
		usage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n\n", cmd)
		usage()
		return 2
	}
	if err != nil {
		var ee *exitError
		if ok := asExit(err, &ee); ok {
			if ee.msg != "" {
				fmt.Fprintln(os.Stderr, ee.msg)
			}
			return ee.code
		}
		fmt.Fprintln(os.Stderr, "错误: "+err.Error())
		return 1
	}
	return 0
}

func asExit(err error, target **exitError) bool {
	for err != nil {
		if e, ok := err.(*exitError); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func usage() {
	fmt.Fprint(os.Stderr, `farm —— 全端总控

  farm ls [--specs] [--json]
  farm health [--json]        逐台探 hub：活的吗、多快、在册几台、证书对不对
  farm login <https://hub:8710> --token <管理令牌>   保存 hub 地址、令牌和证书指纹到 ~/.farm/cli.yaml
  farm reload [--hub <地址>]  让 hub 从磁盘重读 nodes.yaml
  farm metrics [--json]       hub 运行指标：任务分布、节点在线、库大小、磁盘余量
  farm audit [--node <id>] [--action <动作>] [--limit 50] [--before <id>] [--json]   分页读审计
  farm ui [--addr 127.0.0.1:8787] [--open=false]   本机网页控制台（完全权限）
  farm ui stop|start|restart   停止面板（含前台实例）/ 启停已安装的 farm-ui 服务
  farm ui --service install|start|stop|uninstall --config <cli.yaml>   注册为系统服务
  farm mcp [--stdio]           L1 纯本机：Stdio MCP 服务（默认，零端口零域名）
  farm mcp --listen :8787 --auth token [--token <令牌>]   L2 无域名：HTTP + Bearer Token
  farm mcp --domain <域名> [--behind-proxy]               L3 有域名：自动 HTTPS 或反代模式
  farm mcp config --mode local|token|domain [--check]     输出可直接粘贴的配置并自检
  farm node <名字> [--drain | --undrain | --disable | --enable]
  farm node add              接入向导：选 Windows / Linux → 显示名 → 可选组网地址末段 → 安装包到桌面
  farm node add --os linux --alias 名字   非交互接入（自动编号、默认派发强度、出包到桌面）
  farm node add <id> [--os windows|linux] [--pools a,b] [--max-slots 2] [--overflow] [--metered] [--dirs "p1;p2"] [--show-token] [--kit] [--out 目录] [--format dir|zip] [--assets <dir>]
  farm node set <id> [--alias 名字] [--pools a,b] [--max-slots N] [--dispatch-strength low|default|high] [--dirs "p1;p2"] [--rotate-token]
  farm node rm <id>
  farm node rename <旧> <新>
  farm node kit <id> [--os windows|linux] [--out 目录] [--format dir|zip] [--assets <dir>]
  farm run  --node <名字> [--cwd 目录] [--timeout 300] [--size small|large] [--request-id 键] [--yes] [--async] "<命令>"
  farm run  --pool <池>   [同上] "<命令>"      池派发：挑同系统且最闲的一台，不指定具体机器
  farm batch --pool <池> [--size small|large|auto] [--repeat N] [--parallel N] [--cwd 目录] [--timeout 300] "<命令，可用 {i}>"
  farm update [--target 1.0.0] [--max 1] [--dry-run] [--watch]   滚动升级 agent：逐台排水、换二进制、验证回线
  farm dispatch [on|off]      查看/开关全局任务分摊；off 会等存量池任务跑完
  farm tail --node <名字> <远端路径> [-n 100] [--grep "ERROR|Exception"]
  farm fs get --node <名字> [--limit 5MB] <远端> <本地>
  farm fs put --node <名字> [--limit 5MB] <本地> <远端>
  farm job  <job_id> [--full-log]
  farm job  ls [--node <id>] [--status <状态[,状态]>] [--limit 50] [--json]
  farm job  gc [--older-than 168h] [--status done,failed] [--dry-run] [--yes]
  farm job  inspect <job_id>
  farm job  resolve <job_id> --done|--failed|--retry [--note "..."]
  farm cancel <job_id>
  farm token rotate --node <id> | --admin

  --job Kind 可选 shell / tail / get / put；timeout 不写按类型取默认。
  shell 是完整远程权限，不是沙箱；高危命令必须加 --yes 才会执行。

全局参数（也可写进 ~/.farm/cli.yaml 或环境变量）：
  --hub <https://host:port>   FARM_HUB
  --token <管理令牌>          FARM_TOKEN
  --fp <证书指纹>             FARM_FP
  --json                      机器可读输出
`)
}

// globals 是每条命令都认的参数。
type globals struct {
	hub      string
	token    string
	fp       string
	config   string
	json     bool
	insecure bool
}

func addGlobals(fs *flag.FlagSet, g *globals) {
	fs.StringVar(&g.hub, "hub", "", "hub 地址，如 https://hub.example.com:8710")
	fs.StringVar(&g.token, "token", "", "管理令牌")
	fs.StringVar(&g.fp, "fp", "", "hub 证书 SHA-256 指纹")
	fs.StringVar(&g.config, "config", "", "cli 配置文件路径")
	fs.BoolVar(&g.json, "json", false, "输出 JSON")
	fs.BoolVar(&g.insecure, "insecure", false, "跳过证书校验（仅本机联调）")
}

func (g *globals) client() (*Client, error) {
	path := g.config
	if path == "" {
		path = DefaultConfigPath()
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		// 文件不存在是正常的，只要 flag / 环境变量给全了就行
		if g.hub == "" || g.token == "" {
			return nil, err
		}
	}
	if g.hub != "" {
		cfg.Hub = g.hub
	}
	if g.token != "" {
		cfg.Token = g.token
	}
	if g.fp != "" {
		cfg.Fingerprint = g.fp
	}
	if g.insecure {
		cfg.Insecure = true
	}
	return NewClient(cfg)
}

func (g *globals) ctx() (context.Context, context.CancelFunc) {
	// Ctrl+C 不直接杀进程：先把 ctx 取消，让等待方有机会请求 hub 撤销任务。
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

// ---------------------------------------------------------------------------
// health
// ---------------------------------------------------------------------------
// cmdHealth 逐台探 hub：活着吗、多快、在册几台、证书对不对。
// 多 hub 之后「CLI 现在连的是谁」必须能一眼看到，否则切换能力等于没有。
func cmdMetrics(args []string) error {
	fs := flag.NewFlagSet("metrics", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	parseArgs(fs, args)
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	m, err := c.Metrics(ctx)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(m)
	}
	job := func(k string) int64 { return m.Jobs[k] }
	fmt.Printf("%-32s %10s %9s %11s %8s %10s\n", "hub", "运行时长", "节点在线", "任务 q/r/d/f/u", "审计行", "库大小")
	fmt.Printf("%-32s %10s %9s %11s %8d %10s\n", m.Hub,
		time.Duration(m.UptimeSec)*time.Second,
		fmt.Sprintf("%d/%d", m.NodesOnline, m.NodesTotal),
		fmt.Sprintf("%d/%d/%d/%d/%d", job("queued"), job("running"), job("done"), job("failed"), job("unknown")),
		m.AuditRows, humanBytes(m.DBSizeBytes))
	return nil
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

func cmdAudit(args []string) error {
	fs := flag.NewFlagSet("audit", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	node := fs.String("node", "", "只看某个节点")
	action := fs.String("action", "", "只看某个动作，如 submit / job_gc / danger_blocked")
	limit := fs.Int("limit", 50, "本页条数")
	before := fs.Int64("before", 0, "游标：上一页最后一条 id")
	parseArgs(fs, args)
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	rows, next, err := c.Audit(ctx, *node, *action, *limit, *before)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(map[string]any{"rows": rows, "next_before": next})
	}
	fmt.Printf("%-23s %-8s %-10s %-18s %-10s %s\n", "时间", "来源", "节点", "动作", "状态", "对象")
	for _, r := range rows {
		target := r.Target
		if len(target) > 60 {
			target = target[:60] + "…"
		}
		fmt.Printf("%-23s %-8s %-10s %-18s %-10s %s\n", r.At.Format("2006-01-02 15:04:05"), r.Caller, r.NodeID, r.Action, r.Status, target)
	}
	if len(rows) == *limit && next > 0 {
		fmt.Printf("\n下一页：farm audit --limit %d --before %d\n", *limit, next)
	}
	return nil
}

func cmdHealth(args []string) error {
	fs := flag.NewFlagSet("health", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	parseArgs(fs, args)

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()

	eps := c.Endpoints()
	res := make([]HubProbe, len(eps))
	var wg sync.WaitGroup
	for i := range eps {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res[i] = c.Probe(ctx, eps[i])
		}(i)
	}
	wg.Wait()

	if g.json {
		return emitJSON(res)
	}
	fmt.Printf("%-32s %-6s %7s %10s %6s\n", "hub", "状态", "延迟", "在线/在册", "证书")
	for _, r := range res {
		state, lat, cnt, fp := "挂", "-", "-", "-"
		if r.OK {
			state = "OK"
			lat = fmt.Sprintf("%dms", r.LatencyMS)
			cnt = fmt.Sprintf("%d/%d", r.Online, r.Nodes)
			fp = "不符"
			if r.FPMatch {
				fp = "匹配"
			}
		}
		fmt.Printf("%-32s %-6s %7s %10s %6s\n", r.Hub, state, lat, cnt, fp)
	}
	fmt.Printf("\n当前主用: %s\n", c.Active())
	for _, r := range res {
		if r.OK && r.Stale > 0 {
			fmt.Printf("  %s → 另有 %d 行是假在线（心跳过期，派不下去）\n", r.Hub, r.Stale)
		}
		if !r.OK && r.Error != "" {
			fmt.Printf("  %s → %s\n", r.Hub, r.Error)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// ls
// ---------------------------------------------------------------------------

func cmdLs(args []string) error {
	fs := flag.NewFlagSet("ls", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	specs := fs.Bool("specs", false, "附带硬件画像")
	parseArgs(fs, args)

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	// 显式 --hub 表示「我就要看那一台的视角」；不指定就合并所有 hub，
	// 否则节点漂到备 hub 之后 ls 里会凭空少一半在线。
	var nodes []protocol.NodeView
	if g.hub != "" {
		nodes, err = c.ListNodes(ctx)
	} else {
		nodes, err = c.ListAllNodes(ctx)
	}
	if err != nil {
		return err
	}
	sortNodes(nodes)

	if g.json {
		return emitJSON(nodes)
	}
	if len(nodes) == 0 {
		fmt.Println("没有节点。先在一台机器上装 agent。")
		return nil
	}
	fmt.Printf("%-16s %-14s %-16s %-9s %-6s %4s %6s %10s %10s  %s\n",
		"名字", "ID", "状态", "管理", "调度", "槽位", "CPU%", "可用内存", "可用磁盘", "主机")
	for _, n := range nodes {
		elig := "否"
		if n.Eligible {
			elig = "是"
		}
		name := n.Alias
		if name == "" {
			name = n.NodeID
		}
		admin := string(n.AdminState.OrDefault())

		// 离线或心跳过期时，库里的 CPU/内存是上次心跳的残影，不能当现状展示。
		state := string(n.ConnStatus)
		metricsOK := n.ConnStatus == protocol.Online && !n.Stale
		if !n.PendingSince.IsZero() {
			// 登记了但一次都没连过：装机包还没落地。超过 TTL 会被 hub 自动回收。
			state = "待接入 " + humanAgo(n.PendingSince)
		} else if n.ConnStatus == protocol.Offline {
			if !n.LastSeenAt.IsZero() {
				state = "OFFLINE " + humanAgo(n.LastSeenAt)
			}
		} else if n.Stale {
			state = "STALE " + humanAgo(n.LastSeenAt)
		}
		cpu, mem, disk := "-", "-", "-"
		if metricsOK {
			cpu = fmt.Sprintf("%.1f", n.CPUPct)
			mem = fmt.Sprintf("%d MB", n.RAMAvailM)
			disk = fmt.Sprintf("%d MB", n.DiskAvailM)
		}
		fmt.Printf("%-16s %-14s %-16s %-9s %-6s %4d %6s %10s %10s  %s\n",
			name, n.NodeID, state, admin, elig, n.ActiveJobs, cpu, mem, disk, n.Hostname)
		if *specs {
			fmt.Printf("    %s / %s / %d 核 / %d MB", n.OS, n.Arch, n.CPUCores, n.RAMTotalM)
			if n.CPUModel != "" {
				fmt.Printf(" / %s", n.CPUModel)
			}
			if len(n.Runtimes) > 0 {
				fmt.Printf(" / 运行时 %s", joinKV(n.Runtimes))
			}
			if n.DispatchStrength != "" {
				label := map[string]string{"low": "低", "default": "默认", "high": "高"}[n.DispatchStrength]
				if label == "" {
					label = n.DispatchStrength
				}
				if n.DispatchStrength == "default" && n.EffectiveWeight > 0 {
					fmt.Printf(" / 派发强度 %s(%d)", label, n.EffectiveWeight)
				} else {
					fmt.Printf(" / 派发强度 %s", label)
				}
			} else if n.Weight > 0 {
				fmt.Printf(" / 权重 %d", n.Weight)
			}
			if n.Metered {
				fmt.Print(" / 计费节点")
			}
			if n.AgentVersion != "" {
				fmt.Printf(" / agent %s (proto %d)", n.AgentVersion, n.ProtoVersion)
			}
			if !n.LastSeenAt.IsZero() {
				fmt.Printf(" / 最后心跳 %s", humanAgo(n.LastSeenAt))
			}
			fmt.Println()
		}
	}
	return nil
}

// humanAgo 把时间差说成人话，用于离线节点的「多久没见了」。
func humanAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒前", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	default:
		return fmt.Sprintf("%d 天前", int(d.Hours()/24))
	}
}

// ---------------------------------------------------------------------------
// node
// ---------------------------------------------------------------------------

func cmdNode(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法：farm node <名字> [--drain | --undrain | --disable | --enable]")
	}
	id := args[0]
	fs := flag.NewFlagSet("node", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	drain := fs.Bool("drain", false, "不接新活，正在跑的不动")
	undrain := fs.Bool("undrain", false, "恢复派发")
	disable := fs.Bool("disable", false, "停用：连定点派发都拒，用于维修中的机器")
	enable := fs.Bool("enable", false, "解除停用")
	parseArgs(fs, args[1:])

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()

	actions := 0
	action := ""
	for _, pair := range []struct {
		on bool
		v  string
	}{{*drain, "drain"}, {*undrain, "undrain"}, {*disable, "disable"}, {*enable, "enable"}} {
		if pair.on {
			actions++
			action = pair.v
		}
	}
	if actions > 1 {
		return fmt.Errorf("--drain / --undrain / --disable / --enable 一次只能给一个")
	}

	if actions == 0 {
		nodes, err := c.ListNodes(ctx)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if n.NodeID != id {
				continue
			}
			if g.json {
				return emitJSON(n)
			}
			state := string(n.ConnStatus)
			if n.Stale {
				state += "（心跳过期）"
			}
			fmt.Printf("%s  %s  管理 %s  槽位 %d  CPU %.1f%%  可用内存 %d MB  最后心跳 %s\n",
				n.NodeID, state, n.AdminState.OrDefault(), n.ActiveJobs, n.CPUPct, n.RAMAvailM,
				n.LastSeenAt.Local().Format("01-02 15:04:05"))
			return nil
		}
		return fmt.Errorf("没有这个节点: %s", id)
	}

	if err := c.SetAdminState(ctx, id, action); err != nil {
		return err
	}
	switch action {
	case "drain":
		fmt.Printf("%s 已停止派发（正在跑的不会中断）\n", id)
	case "undrain", "enable":
		fmt.Printf("%s 已恢复派发\n", id)
	case "disable":
		fmt.Printf("%s 已停用（连定点派发都拒绝）\n", id)
	}
	return nil
}

// ---------------------------------------------------------------------------
// run
// ---------------------------------------------------------------------------

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	node := fs.String("node", "", "目标节点")
	pool := fs.String("pool", "", "目标池：不给 --node 时按池派发（挑同系统且最闲的一台）")
	size := fs.String("size", "auto", "任务体量：small 只挑高权重快节点 / large 允许全池分摊 / auto")
	timeout := fs.Int("timeout", 0, "超时秒数，不写按类型取默认（shell 300）")
	priority := fs.Int("priority", 3, "任务优先级 1-5，越高越先执行（3=普通）")
	async := fs.Bool("async", false, "只提交不等待")
	cwd := fs.String("cwd", "", "远端工作目录，必须在受管目录内")
	requestID := fs.String("request-id", "", "幂等键：同一个键重复提交不会重复执行")
	confirm := fs.Bool("yes", false, "确认执行高危命令")
	parseArgs(fs, args)

	cmdline := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if (*node == "") == (*pool == "") || cmdline == "" {
		return fmt.Errorf("用法：farm run --node <名字> | --pool <池>（只派同系统节点） [--cwd 目录] [--timeout 300] [--priority 1-5] [--request-id 键] [--yes] \"<命令>\"")
	}
	if *priority < 1 || *priority > 5 {
		return fmt.Errorf("priority 必须在 1..5（3=普通）")
	}
	clientOS := ""
	if *pool != "" {
		clientOS = runtime.GOOS
	}
	sizeValue := strings.ToLower(strings.TrimSpace(*size))
	switch sizeValue {
	case "small", "large":
	case "auto":
		// 单条 run 保持旧行为：池派发按 large 处理；要省跨机开销就显式 --size small。
		if *pool != "" {
			sizeValue = "large"
		} else {
			sizeValue = "small"
		}
	default:
		return fmt.Errorf("size 只能是 small / large / auto")
	}
	// 定点任务不参与池调度，size 不发；large 也是旧 hub 的默认行为，同样不发，
	// 这样 0.2.9 CLI 仍能对 0.2.8 及更早 hub 做普通 run。
	submitSize := sizeValue
	if *node != "" || submitSize == "large" {
		submitSize = ""
	}
	priorityValue := *priority
	if priorityValue == 3 {
		// 3 是普通优先级，省略字段让旧 hub 也能接收；新 hub 会自动补 3。
		priorityValue = 0
	}
	req := protocol.SubmitRequest{
		TargetNode:    *node,
		Pool:          *pool,
		Size:          submitSize,
		ClientOS:      clientOS,
		Kind:          protocol.KindShell,
		Cmd:           cmdline,
		TimeoutSec:    *timeout,
		Priority:      priorityValue,
		Cwd:           *cwd,
		RequestID:     *requestID,
		ConfirmDanger: *confirm,
	}
	wait := time.Duration(*timeout) * time.Second
	if *timeout <= 0 {
		wait = 330 * time.Second
	}
	return submitAndMaybeWait(g, req, *async, wait+30*time.Second, true)
}

// ---------------------------------------------------------------------------
// tail
// ---------------------------------------------------------------------------

func cmdTail(args []string) error {
	fs := flag.NewFlagSet("tail", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	node := fs.String("node", "", "目标节点")
	lines := fs.Int("n", 100, "读最后多少行")
	grep := fs.String("grep", "", "本地过滤正则，只有匹配行才会传回来")
	parseArgs(fs, args)

	path := fs.Arg(0)
	if *node == "" || path == "" {
		return fmt.Errorf("用法：farm tail --node <名字> <远端路径> [-n 100] [--grep RE]")
	}
	return submitAndMaybeWait(g, protocol.SubmitRequest{
		TargetNode: *node,
		Kind:       protocol.KindTail,
		RemotePath: path,
		Lines:      *lines,
		Grep:       *grep,
		TimeoutSec: 120,
	}, false, 3*time.Minute, true)
}

// ---------------------------------------------------------------------------
// job / cancel
// ---------------------------------------------------------------------------

func cmdJob(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "ls":
			return cmdJobLs(args[1:])
		case "gc":
			return cmdJobGc(args[1:])
		case "inspect":
			return cmdJobInspect(args[1:])
		case "resolve":
			return cmdJobResolve(args[1:])
		}
	}
	fs := flag.NewFlagSet("job", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	full := fs.Bool("full-log", false, "打印完整日志，不做头尾截断")
	parseArgs(fs, args)
	id := fs.Arg(0)
	if id == "" {
		return fmt.Errorf("用法：farm job <job_id>；或 farm job ls / gc")
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	j, err := c.GetJobAnywhere(ctx, id)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(j)
	}
	printJob(j)
	if j.Summary != "" {
		fmt.Println()
		if *full {
			fmt.Print(j.Summary)
		} else {
			fmt.Print(truncate(j.Summary, j.LogPath))
		}
	}
	return nil
}

func cmdJobLs(args []string) error {
	fs := flag.NewFlagSet("job ls", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	node := fs.String("node", "", "只看某节点")
	status := fs.String("status", "", "queued / running / done / failed / unknown；可用逗号分隔多个")
	limit := fs.Int("limit", 50, "最多返回条数，上限 500")
	offset := fs.Int("offset", 0, "跳过前 N 条，用于翻页")
	parseArgs(fs, args)
	for _, part := range strings.Split(*status, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if part != "queued" && part != "running" && part != "done" && part != "failed" && part != "unknown" {
			return fmt.Errorf("--status 只能是 queued / running / done / failed / unknown，可用逗号分隔多个")
		}
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	jobs, total, err := c.ListJobsPageOffset(ctx, *node, *status, *limit, *offset)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(jobs)
	}
	fmt.Printf("%-26s %-8s %-8s %-12s %s\n", "JOB", "NODE", "STATUS", "CREATED", "SUMMARY")
	for _, j := range jobs {
		summary := strings.TrimSpace(strings.SplitN(j.Summary, "\n", 2)[0])
		if len([]rune(summary)) > 48 {
			summary = string([]rune(summary)[:48]) + "…"
		}
		fmt.Printf("%-26s %-8s %-8s %-12s %s\n", j.JobID, j.TargetNode, j.Status,
			j.CreatedAt.Local().Format("01-02 15:04"), summary)
	}
	if end := *offset + len(jobs); end < total {
		fmt.Printf("\n还有 %d 条：farm job ls --limit %d --offset %d\n", total-end, *limit, end)
	}
	return nil
}

func cmdJobGc(args []string) error {
	fs := flag.NewFlagSet("job gc", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	older := fs.Duration("older-than", 168*time.Hour, "只清 finished_at 早于该时长的任务")
	dryRun := fs.Bool("dry-run", true, "只显示命中数，不删除")
	yes := fs.Bool("yes", false, "实际删除；必须显式给出")
	statuses := fs.String("status", "done,failed", "要清理的状态，只允许 done,failed")
	parseArgs(fs, args)
	if *older <= 0 {
		return fmt.Errorf("--older-than 必须大于 0")
	}
	if !*dryRun && !*yes {
		return fmt.Errorf("实际删除必须同时加 --yes")
	}
	parts := strings.Split(*statuses, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
		if parts[i] != "done" && parts[i] != "failed" {
			return fmt.Errorf("--status 只允许 done,failed；unknown 必须人工 resolve")
		}
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	res, err := c.GCJobs(ctx, protocol.JobGCRequest{
		OlderThanMinutes: int(older.Minutes()), Statuses: parts, DryRun: *dryRun, Confirm: *yes,
	})
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(res)
	}
	fmt.Printf("命中 %d 条，删除 %d 条（dry-run=%v）\n", res.Candidates, res.Deleted, res.DryRun)
	return nil
}

func cmdCancel(args []string) error {
	fs := flag.NewFlagSet("cancel", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	parseArgs(fs, args)
	id := fs.Arg(0)
	if id == "" {
		return fmt.Errorf("用法：farm cancel <job_id>")
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	if err := c.Cancel(ctx, id); err != nil {
		return err
	}
	fmt.Println("已请求撤销 " + id)
	return nil
}

// cmdJobInspect 打印任务全貌，专门给卡在 unknown 的任务用。
func cmdJobInspect(args []string) error {
	fs := flag.NewFlagSet("job inspect", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	parseArgs(fs, args)
	id := fs.Arg(0)
	if id == "" {
		return fmt.Errorf("用法：farm job inspect <job_id>")
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	out, err := c.InspectJob(ctx, id)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(out)
	}
	raw, _ := json.Marshal(out["job"])
	var j protocol.JobView
	_ = json.Unmarshal(raw, &j)
	printJob(j)
	fmt.Printf("attempt %d  lease %v  request_id %v\n", j.Attempt, out["lease_prefix"], out["request_id"])
	if j.Cmd != "" {
		fmt.Printf("命令 %s\n", j.Cmd)
	}
	if tail, ok := out["output_tail"].(string); ok && tail != "" {
		fmt.Println()
		fmt.Print(truncate(tail, j.LogPath))
	}
	return nil
}

// cmdJobResolve 人工处置 unknown。绝不自动跑，必须由人给定论。
func cmdJobResolve(args []string) error {
	fs := flag.NewFlagSet("job resolve", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	done := fs.Bool("done", false, "判定为已完成")
	failed := fs.Bool("failed", false, "判定为失败")
	retry := fs.Bool("retry", false, "重新入队再跑一次")
	note := fs.String("note", "", "一句话说明")
	parseArgs(fs, args)
	id := fs.Arg(0)
	if id == "" {
		return fmt.Errorf("用法：farm job resolve <job_id> --done|--failed|--retry [--note \"...\"]")
	}
	n := 0
	action := ""
	for _, p := range []struct {
		on bool
		v  string
	}{{*done, "done"}, {*failed, "failed"}, {*retry, "retry"}} {
		if p.on {
			n++
			action = p.v
		}
	}
	if n != 1 {
		return fmt.Errorf("--done / --failed / --retry 必须且只能给一个")
	}

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	out, err := c.ResolveJob(ctx, id, action, *note)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(out)
	}
	fmt.Printf("%s 已处置为 %s\n", id, action)
	return nil
}

// cmdToken 轮换令牌。节点令牌走 PATCH，管理令牌走专用端点并写回 cli.yaml。
func cmdToken(args []string) error {
	if len(args) == 0 || args[0] != "rotate" {
		return fmt.Errorf("用法：farm token rotate --node <id> | --admin")
	}
	fs := flag.NewFlagSet("token rotate", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	node := fs.String("node", "", "轮换某个节点的令牌")
	admin := fs.Bool("admin", false, "轮换管理令牌（会写回 cli.yaml）")
	parseArgs(fs, args[1:])

	if (*node == "") == !*admin {
		return fmt.Errorf("--node <id> 与 --admin 必须且只能给一个")
	}

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()

	if *admin {
		tok, err := c.RotateAdmin(ctx)
		if err != nil {
			return err
		}
		if err := saveCLIToken(tok); err != nil {
			fmt.Printf("新管理令牌 %s\n（写回 cli.yaml 失败：%v，请手动填）\n", tok, err)
			return nil
		}
		fmt.Println("管理令牌已轮换，旧令牌立即失效，已写回 cli.yaml")
		return nil
	}

	p := NodePatch{RotateToken: true}
	res, err := c.PatchNode(ctx, *node, p)
	if err != nil {
		return err
	}
	tok, _ := res["token"].(string)
	fmt.Printf("%s 的令牌已轮换\n新令牌 %s\n那台机器要重装 agent 才生效\n", *node, tok)
	return nil
}

// ---------------------------------------------------------------------------
// 公共流程
// ---------------------------------------------------------------------------

func submitAndMaybeWait(g globals, req protocol.SubmitRequest, async bool, wait time.Duration, showExit bool) error {
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()

	// 指定了节点就先找到「谁在管它」。不指定是池派发，由 hub 自己挑，走主 hub。
	// 全舰队都不在线时当场报错——否则 hub 会老老实实排队到客户端超时（600 秒白等）。
	if req.TargetNode != "" {
		if _, found, scanned := c.PinTo(ctx, req.TargetNode); !found && scanned {
			return fmt.Errorf("节点 %s 在所有 hub 上都不在线（断开或心跳过期），任务没提交；先 farm ls 看一眼",
				req.TargetNode)
		}
	}

	resp, err := c.Submit(ctx, req)
	if err != nil {
		return err
	}
	if async || g.json {
		if g.json {
			return emitJSON(resp)
		}
		fmt.Printf("已提交 %s → %s\n", resp.JobID, resp.NodeID)
		return nil
	}

	j, err := c.WaitTerminal(ctx, resp.JobID, wait)
	if err != nil {
		if ctx.Err() != nil {
			_ = cancelJobNow(c, resp.JobID)
			return fmt.Errorf("已取消：已请求 hub 撤销任务 %s（%v）", resp.JobID, err)
		}
		return fmt.Errorf("%w（job %s）", err, resp.JobID)
	}
	if j.TargetNode == "" {
		j.TargetNode = resp.NodeID
	}
	printJob(j)
	// V1 把运行输出流式写进 hub 上的日志文件，summary 只放一句话结论。
	// 所以这里以日志为准，summary 只是兜底。
	body := j.Summary
	if lg, lerr := c.FetchLog(ctx, resp.JobID); lerr == nil && lg != "" {
		body = lg
	}
	if body != "" {
		fmt.Println()
		fmt.Print(truncate(body, j.LogPath))
	}
	if showExit && j.Status != protocol.Done {
		return &exitError{code: j.ExitCode, msg: ""}
	}
	return nil
}

// printJob 打印一条任务。耗时按「结束时刻」算：unknown 被人工处置后 updated_at 会往后走，
// 拿它减创建时间会把 16ms 的任务显示成 3 分钟。
func printJob(j protocol.JobView) {
	reason := string(j.TermReason)
	if reason == "" {
		reason = "-"
	}
	spent := "进行中 " + time.Since(j.CreatedAt).Round(time.Second).String()
	if !j.FinishedAt.IsZero() {
		spent = j.FinishedAt.Sub(j.CreatedAt).Round(time.Millisecond).String()
	}
	fmt.Printf("任务 %s\n状态 %s  exit=%d  原因 %s  节点 %s  耗时 %s\n",
		j.JobID, j.Status, j.ExitCode, reason, j.TargetNode, spent)
	if j.Attempt > 0 {
		fmt.Printf("attempt %d  timeout %ds\n", j.Attempt, j.TimeoutSec)
	}
}

// truncate 实现「头 80 + 尾 100」的截断，并提示完整日志位置。
func truncate(s, logPath string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n") + "\n"
	}
	var b strings.Builder
	b.WriteString(strings.Join(lines[:headLine], "\n"))
	fmt.Fprintf(&b, "\n\n…… 省略 %d 行 ……\n\n", len(lines)-headLine-tailLine)
	b.WriteString(strings.Join(lines[len(lines)-tailLine:], "\n"))
	b.WriteString("\n")
	if logPath != "" {
		fmt.Fprintf(&b, "\n[完整日志] %s\n", logPath)
	}
	return b.String()
}

// emitJSON 输出机器可读的结果，非 ASCII 一律转成 \uXXXX。
//
// 为什么不是直接吐 UTF-8：`--json` 的消费者不一定是 UTF-8 环境。Windows 的
// PowerShell 5.1 在中文控制台（代码页 936）里按 GBK 解码子进程 stdout，UTF-8 的中文
// 会被按两字节一组拆开，碰上「末字节当 lead byte」的组合就把紧随其后的引号吞进一个
// 双字节字符里，于是 ConvertFrom-Json 报 `':' or '}' expected` —— 报错位置正好在一
// 个别名中间。同一份输出在 pwsh 7（默认 UTF-8）下完全正常，所以这类 bug 只会在别人
// 的机器上出现一次，然后就再也没法复现。ASCII 化以后任何代码页读出来的字节都一样。
func emitJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(asciiJSON(b)))
	return nil
}

// asciiJSON 把 UTF-8 里的非 ASCII 码点写成 \uXXXX（BMP 外拆成代理对）。
// 输入的 b 必须是合法 UTF-8（json.Marshal 保证），已有的 \u 转义都是 ASCII，不会被二次转义。
func asciiJSON(b []byte) []byte {
	var sb strings.Builder
	sb.Grow(len(b) + len(b)/4)
	for _, r := range string(b) {
		switch {
		case r < utf8.RuneSelf:
			sb.WriteRune(r)
		case r <= 0xFFFF:
			fmt.Fprintf(&sb, `\u%04x`, r)
		default:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&sb, `\u%04x\u%04x`, r1, r2)
		}
	}
	return []byte(sb.String())
}

func joinKV(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for k, v := range m {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, ",")
}

// parseArgs 允许 flag 与位置参数混写。
// 标准库 flag 遇到第一个非 flag 就停，而 `farm tail --node X /var/app.log -n 50`
// 这种写法对使用者最自然，所以这里先按已知 flag 表把参数重排成「先 flag 后位置」。
func parseArgs(fs *flag.FlagSet, args []string) error {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			name := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flags = append(flags, a)
				continue
			}
			f := fs.Lookup(name)
			flags = append(flags, a)
			if f == nil {
				continue // 未知 flag，交给 fs.Parse 报错
			}
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
				continue
			}
			if i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return fs.Parse(append(flags, pos...))
}

// cmdNodeRoute 把 node 子命令分派到具体处理器。
//
//	node add <id>      登记新设备，返回令牌和安装命令
//	node rm <id>       移除设备
//	node set <id>      改别名/池/槽位/计费，不用重装
//	node rename <旧> <新>  改硬 id，需要重装 agent
//	node <id>          查看单台（默认行为，兼容旧写法）
func cmdNodeRoute(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法：farm node <id> | add | rm | set | rename")
	}
	switch args[0] {
	case "add":
		return cmdNodeAdd(args[1:])
	case "rm", "remove":
		return cmdNodeRm(args[1:])
	case "set":
		return cmdNodeSet(args[1:])
	case "rename":
		return cmdNodeRename(args[1:])
	case "kit":
		return cmdNodeKit(args[1:])
	default:
		return cmdNode(args)
	}
}

func cmdNodeAdd(args []string) error {
	fs := flag.NewFlagSet("node add", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	pools := fs.String("pools", "", "池，逗号分隔，如 win-build,build")
	maxSlots := fs.Int("max-slots", 1, "同时最多跑几个任务")
	overflow := fs.Bool("overflow", false, "允许接池里的冗余任务")
	metered := fs.Bool("metered", false, "计费网络（4G），不参与自动抢单")
	dirs := fs.String("dirs", "", "文件读写白名单，分号分隔")
	note := fs.String("note", "", "一句话备注")
	alias := fs.String("alias", "", "显示名，默认用 id")
	vip := fs.Int("vip", 0, "mesh 地址最后一段（10.144.0.N），0 = 自动分配")
	withKit := fs.Bool("kit", false, "登记后立刻下载安装包")
	osFlag := fs.String("os", "windows", "目标系统：windows | linux")
	outDir := fs.String("out", defaultKitOutputDir(), "安装包输出目录（默认当前用户桌面）")
	kitFormat := fs.String("format", "dir", "出包形态：dir（文件夹）| zip（Linux 上是 tar.gz）")
	kitAssets := fs.String("assets", "", "本机 kit-assets 目录；不写就按环境变量/程序目录/当前目录找")
	showToken := fs.Bool("show-token", false, "在终端打印令牌明文（默认只写文件）")
	parseArgs(fs, args)

	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	id := fs.Arg(0)
	autoID := id == ""

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()

	spec, ok := nodeos.Lookup(*osFlag)
	if !ok {
		return fmt.Errorf("--os 只能是 windows 或 linux")
	}
	if autoID {
		// --os + --alias 都给了就是非交互：不必再为可选的 VIP 停在输入里。
		if !(setFlags["os"] && setFlags["alias"]) {
			promptedOS, promptedAlias, promptedVIP, err := promptNodeOnboard(os.Stdin, os.Stdout,
				!setFlags["os"], !setFlags["alias"], !setFlags["vip"])
			if err != nil {
				return err
			}
			if !setFlags["os"] {
				spec, ok = nodeos.Lookup(promptedOS)
				if !ok {
					return fmt.Errorf("未知系统 %q", promptedOS)
				}
				*osFlag = spec.OS
			}
			if !setFlags["alias"] {
				*alias = promptedAlias
			}
			if !setFlags["vip"] {
				*vip = promptedVIP
			}
		}
		nodes, err := c.ListAllNodes(ctx)
		if err != nil {
			return fmt.Errorf("读取设备表失败: %w", err)
		}
		ids := make([]string, 0, len(nodes))
		for _, n := range nodes {
			ids = append(ids, n.NodeID)
		}
		id = nodeos.NextID(spec, ids)
	}
	if !setFlags["max-slots"] {
		*maxSlots = spec.Slots
	}
	if !setFlags["dirs"] {
		*dirs = spec.Dir
	}
	if *alias == "" {
		*alias = nodeos.DefaultAlias(spec, id)
	}
	if autoID && !setFlags["kit"] {
		*withKit = true
	}
	fmt.Printf("接入 %s · ID %s · 显示名 %s\n", spec.Label, id, *alias)

	body := map[string]any{
		"id":             id,
		"pools":          splitList(*pools),
		"max_slots":      *maxSlots,
		"allow_overflow": *overflow,
		"metered":        *metered,
		"allowed_dirs":   splitList(*dirs),
		"note":           *note,
		// CLI 接入保持简单：任务派发强度始终用默认（按设备性能自动），
		// 之后要到设备设置里调整时再改。
		"dispatch_strength": "default",
	}
	if *alias != "" {
		body["alias"] = *alias
	}
	if *vip > 0 {
		body["vip"] = *vip
	}

	res, err := c.AddNode(ctx, body)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(res)
	}

	tok := str(res["token"])
	tokPath, terr := writeTokenFile(g.config, id, tok)
	win := str(res["install_windows"])
	lin := str(res["install_linux"])
	if *showToken {
		win = strings.ReplaceAll(win, "<TOKEN>", tok)
		lin = strings.ReplaceAll(lin, "<TOKEN>", tok)
	}

	fmt.Printf("已登记 %s\n\n", id)
	fmt.Println("在那台机器上执行（二选一）：")
	fmt.Println()
	fmt.Println("  " + win)
	fmt.Println()
	fmt.Println("  " + lin)
	fmt.Println()
	if *showToken {
		fmt.Printf("令牌 %s —— 只显示这一次，丢了就 farm token rotate --node %s\n", tok, id)
	} else if terr == nil {
		fmt.Printf("令牌已写入 %s（权限已收紧）。要在这里看明文加 --show-token。\n", tokPath)
	} else {
		fmt.Printf("令牌写入失败（%v），用 farm node set %s --rotate-token 重新取一个\n", terr, id)
	}
	if *withKit {
		path, elapsed, kerr := makeKit(ctx, c, id, *osFlag, *outDir, *kitFormat, *kitAssets)
		if kerr != nil {
			return kerr
		}
		fmt.Printf("\n安装包已生成：%s\n", path)
		fmt.Printf("出包耗时 %.1fs\n", elapsed.Seconds())
		fmt.Println("拷到新机器，解压后按包内指引安装。")
	}
	return nil
}

// makeKit 出一份安装包，返回最终路径与耗时。
//
// 本机有 kit-assets：向 hub 要身份（bare），用本地资产拼，默认直接给目录；
// 没有（或旧 hub 不支持 bare）：回落旧的全量包下载，慢但能用。
func makeKit(ctx context.Context, c *Client, id, osName, outDir, format, assetsFlag string) (string, time.Duration, error) {
	start := time.Now()
	if osName != "windows" && osName != "linux" {
		return "", 0, fmt.Errorf("--os 只能是 windows 或 linux")
	}
	writeFormat, err := kitWriteFormat(format, osName)
	if err != nil {
		return "", 0, err
	}
	if outDir == "" {
		outDir = defaultKitOutputDir()
	}
	assets, err := resolveKitAssets(assetsFlag)
	if err != nil {
		return "", 0, err
	}

	if assets == "" {
		fmt.Fprintln(os.Stderr, "本机没有 kit-assets，改走 hub 下载（慢）")
	} else {
		spec, serr := c.KitSpec(ctx, id, osName)
		if serr == nil {
			p, perr := (&kit.Builder{AssetsDir: assets}).Prepare(*spec)
			if perr != nil {
				return "", 0, perr
			}
			path, werr := p.WriteTo(outDir, writeFormat)
			if werr != nil {
				return "", 0, werr
			}
			return path, time.Since(start), nil
		}
		// hub 还是老版本时 bare 会回一个 zip 包，JSON 解析必然失败。
		// 这里不把用户堵死：提示一句后回落旧下载，只是拿不到目录形态。
		fmt.Fprintf(os.Stderr, "本机拼包失败，回落 hub 下载（慢）：%v\n", serr)
		if writeFormat == "dir" {
			fmt.Fprintln(os.Stderr, "注意：hub 下载只有归档包，本次 --format dir 未生效")
		}
	}

	path, err := downloadKitTo(ctx, c, id, osName, outDir)
	if err != nil {
		return "", 0, err
	}
	return path, time.Since(start), nil
}

// kitWriteFormat 把 CLI 的 --format 翻成 kit.Payload.WriteTo 认的格式。
// 对 Linux 目标，用户写 zip 即 tar.gz——Linux 装机包一直是 tar.gz，不另造 zip。
func kitWriteFormat(format, osName string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "dir":
		return "dir", nil
	case "zip":
		if osName == "linux" {
			return "tar.gz", nil
		}
		return "zip", nil
	default:
		return "", fmt.Errorf("--format 只能是 dir 或 zip")
	}
}

// resolveKitAssets 按约定顺序找本机资产目录：
// --assets 显式 → FARM_KIT_ASSETS → 程序同目录 kit-assets → 当前目录 kit-assets。
// 显式给的路径不存在要报错，不能让用户以为用了本地拼包。
func resolveKitAssets(explicit string) (string, error) {
	if explicit != "" {
		if !isDir(explicit) {
			return "", fmt.Errorf("--assets 指向的目录不存在: %s", explicit)
		}
		return explicit, nil
	}
	if env := strings.TrimSpace(os.Getenv("FARM_KIT_ASSETS")); env != "" {
		if !isDir(env) {
			return "", fmt.Errorf("FARM_KIT_ASSETS 指向的目录不存在: %s", env)
		}
		return env, nil
	}
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "kit-assets"))
	}
	candidates = append(candidates, "kit-assets")
	for _, dir := range candidates {
		if isDir(dir) {
			return dir, nil
		}
	}
	return "", nil
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// downloadKitTo 让 hub 现生成安装包写到本地，返回绝对路径。
func downloadKitTo(ctx context.Context, c *Client, id, osName, outDir string) (string, error) {
	if osName != "windows" && osName != "linux" {
		return "", fmt.Errorf("--os 只能是 windows 或 linux")
	}
	ext := ".zip"
	if osName == "linux" {
		ext = ".tar.gz"
	}
	if outDir == "" {
		outDir = defaultKitOutputDir()
	}
	p := filepath.Join(outDir, "farm-kit-"+id+ext)
	if _, err := c.DownloadKit(ctx, id, osName, p); err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

// cmdNodeKit 给已经登记的机器重新生成安装包（换机、重装、丢包都用它）。
//
// 本机有 kit-assets 时走「取身份 + 本地拼包」，出的是目录（默认）或归档；
// 没有就回落 hub 的旧全量包下载。
func cmdNodeKit(args []string) error {
	fs := flag.NewFlagSet("node kit", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	osName := fs.String("os", "windows", "目标系统：windows | linux")
	outDir := fs.String("out", defaultKitOutputDir(), "输出目录（默认当前用户桌面）")
	format := fs.String("format", "dir", "出包形态：dir（文件夹）| zip（Linux 上是 tar.gz）")
	assets := fs.String("assets", "", "本机 kit-assets 目录；不写就按环境变量/程序目录/当前目录找")
	parseArgs(fs, args)
	id := fs.Arg(0)
	if id == "" {
		return fmt.Errorf("用法：farm node kit <id> [--os windows|linux] [--out 目录] [--format dir|zip] [--assets <dir>]")
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	path, elapsed, err := makeKit(ctx, c, id, *osName, *outDir, *format, *assets)
	if err != nil {
		return err
	}
	fmt.Println(path)
	fmt.Printf("出包耗时 %.1fs\n", elapsed.Seconds())
	return nil
}

// writeTokenFile 把节点令牌写到 cli 配置同目录的 tokens/<id>.token，避免它被贴进对话记录。
// 显式 --config 时跟随配置目录，别把临时 hub 的令牌写进默认 ~/.farm/tokens 覆盖真设备。
func writeTokenFile(configPath, id, tok string) (string, error) {
	base := DefaultConfigPath()
	if strings.TrimSpace(configPath) != "" {
		base = configPath
	}
	dir := filepath.Join(filepath.Dir(base), "tokens")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, id+".token")
	if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	_ = acl.Harden(p)
	return p, nil
}

// saveCLIToken 把轮换后的管理令牌写回 cli.yaml，保留 hub 与指纹。
func saveCLIToken(tok string) error {
	path := DefaultConfigPath()
	var cfg Config
	if b, err := os.ReadFile(path); err == nil {
		_ = yaml.Unmarshal(b, &cfg)
	}
	cfg.Token = tok
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	return acl.Harden(path)
}

func cmdNodeRm(args []string) error {
	fs := flag.NewFlagSet("node rm", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	parseArgs(fs, args)
	id := fs.Arg(0)
	if id == "" {
		return fmt.Errorf("用法：farm node rm <id>")
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	if err := c.DeleteNode(ctx, id); err != nil {
		return err
	}
	fmt.Printf("%s 已从配置移除（那台机器上的 agent 服务需要自己 farm agent --service uninstall）\n", id)
	return nil
}

func cmdNodeSet(args []string) error {
	fs := flag.NewFlagSet("node set", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	alias := fs.String("alias", "", "显示名")
	pools := fs.String("pools", "", "池，逗号分隔")
	maxSlots := fs.Int("max-slots", 0, "同时最多跑几个任务")
	weight := fs.Int("weight", 0, "旧调度权重 1-10（派发强度存在时以强度为准）")
	dispatchStrength := fs.String("dispatch-strength", "", "任务派发强度：low | default | high（default 按设备性能自动）")
	overflow := fs.String("overflow", "", "true/false：是否接池里的冗余任务")
	metered := fs.String("metered", "", "true/false：是否计费网络")
	dirs := fs.String("dirs", "", "文件读写白名单，分号分隔")
	note := fs.String("note", "", "一句话备注")
	vip := fs.Int("vip", 0, "mesh 地址最后一段（10.144.0.N）")
	rotate := fs.Bool("rotate-token", false, "换一个令牌（原令牌立刻失效）")
	parseArgs(fs, args)

	id := fs.Arg(0)
	if id == "" {
		return fmt.Errorf("用法：farm node set <id> [--alias 名] [--pools a,b] [--max-slots N] [--dispatch-strength low|default|high] [--overflow true|false] [--metered true|false] [--dirs \"p1;p2\"]")
	}
	var p NodePatch
	if *alias != "" {
		v := *alias
		p.Alias = &v
	}
	if *pools == "-" {
		// "-" clears the pool list: a node that should never take pooled work
		// (the hub host, for instance) has to be able to leave the pool for good.
		v := []string{}
		p.Pools = &v
	} else if *pools != "" {
		v := splitList(*pools)
		p.Pools = &v
	}
	if *maxSlots > 0 {
		v := *maxSlots
		p.MaxSlots = &v
	}
	if *weight > 0 {
		if *weight > 10 {
			return fmt.Errorf("weight 必须在 1..10")
		}
		v := *weight
		p.Weight = &v
	}
	if *dispatchStrength != "" {
		v := strings.ToLower(strings.TrimSpace(*dispatchStrength))
		switch v {
		case "low", "default", "high":
		default:
			return fmt.Errorf("--dispatch-strength 只能是 low / default / high")
		}
		p.DispatchStrength = &v
	}
	if *overflow != "" {
		b, err := parseBool(*overflow)
		if err != nil {
			return err
		}
		p.AllowOverflow = &b
	}
	if *metered != "" {
		b, err := parseBool(*metered)
		if err != nil {
			return err
		}
		p.Metered = &b
	}
	if *dirs != "" {
		v := splitList(*dirs)
		p.Dirs = &v
	}
	if *note != "" {
		v := *note
		p.Note = &v
	}
	if *vip > 0 {
		v := *vip
		p.VIP = &v
	}
	if *rotate {
		p.RotateToken = true
	}

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	res, err := c.PatchNode(ctx, id, p)
	if err != nil {
		return err
	}
	fmt.Printf("%s 已更新，hub 立即生效，不用重启也不用重装 agent\n", id)
	if tk, ok := res["token"].(string); ok && tk != "" {
		fmt.Printf("新令牌 %s —— 那台机器要重装 agent\n", tk)
	}
	return nil
}

func cmdNodeRename(args []string) error {
	fs := flag.NewFlagSet("node rename", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	fs.Parse(args)
	oldID, newID := fs.Arg(0), fs.Arg(1)
	if oldID == "" || newID == "" {
		return fmt.Errorf("用法：farm node rename <旧id> <新id>\n只想改显示名用 farm node set <id> --alias <名>")
	}
	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	res, err := c.RenameNode(ctx, oldID, newID)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(res)
	}
	fmt.Printf("%s → %s\n%s\n", oldID, newID, str(res["reminder"]))
	return nil
}

func splitList(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	sep := func(r rune) bool { return r == ',' || r == ';' }
	var out []string
	for _, p := range strings.FieldsFunc(s, sep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseBool(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "y", "on":
		return true, nil
	case "0", "false", "no", "n", "off":
		return false, nil
	}
	return false, fmt.Errorf("要 true 或 false，收到 %q", s)
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func deref(v any, key string) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	return str(m[key])
}

// ---------------------------------------------------------------------------
// reload
// ---------------------------------------------------------------------------

// cmdReload 让 hub 从磁盘重读 nodes.yaml。
//
// nodes.yaml 的权威副本在 hub 本机：`farm node add/set` 写的是本机那份。
// 改完让 hub 重读——直接重启 hub 会把这台 hub 上的 agent 全踢掉重连。
func cmdReload(args []string) error {
	fs := flag.NewFlagSet("reload", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	parseArgs(fs, args)

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	res, err := c.Reload(ctx)
	if err != nil {
		return err
	}
	if g.json {
		res["hub"] = c.Active()
		return emitJSON(res)
	}
	fmt.Printf("%s 已重读配置：%s\n", c.Active(), deref(res, "nodes")+" 台在册")
	return nil
}
