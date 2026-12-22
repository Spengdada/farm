package cli

import (
	"archive/zip"
	"compress/gzip"
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// Version 由 cmd/farm 注入，用来判断“本地二进制是不是更新目标”。
var Version = "dev"

//go:embed update_assets/deploy-agent.ps1
var deployPS1 []byte

//go:embed update_assets/deploy-agent.sh
var deploySH []byte

//go:embed update_assets/watchdog-agent.ps1
var watchdogPS1 []byte

//go:embed update_assets/watchdog-agent.sh
var watchdogSH []byte

// updateWatchdogSec 是独立看门狗给部署脚本的完成窗口。换二进制本身通常 <10s；
// 45s 足够覆盖 Windows 服务停止/启动，同时把失败场景的停机时间封顶。
const updateWatchdogSec = 45

// updateOneShotMax 是单次 fs put 的上限。hub→agent 的上行队列是 64 帧 × 256 KB
// ≈ 16 MB，超过就会堵住写协程、10 秒后把 agent 连接踢掉。12 MB 留足余量。
//
// 按 64 KB 一片、一片一个 job 的旧做法，13.9 MB 的二进制会变成 223 次
// 提交/排队/轮询，大部分时间耗在控制面往返，而不是带宽。
const updateOneShotMax = 12 << 20

// updateChunkMax 是退化成分片时单片的上限。片数固定封顶 4 片
// （updateChunkParts），大文件也不会再回到「一片一个 job」。
const (
	updateChunkMax   = 8 << 20
	updateChunkParts = 4
)

type updateOpts struct {
	target     string
	winBin     string
	linuxBin   string
	max        int
	drainWait  time.Duration
	updateWait time.Duration
	dryRun     bool
	watch      bool
	interval   time.Duration
	nodes      string
}

type updateResult struct {
	Node     string  `json:"node"`
	From     string  `json:"from"`
	To       string  `json:"to"`
	Status   string  `json:"status"`
	Error    string  `json:"error,omitempty"`
	Seconds  float64 `json:"seconds,omitempty"`
	Downtime float64 `json:"downtime_seconds,omitempty"`
}

// UpdateResult 是单台设备的升级结果；CLI 与面板共用同一份结构。
type UpdateResult = updateResult

// UpdateOptions 是面板发起「更新整个舰队」时的参数。
// 与 CLI 的 --target/--max/... 一一对应，但这里没有 flag，方便直接调用。
type UpdateOptions struct {
	ConfigPath string
	Target     string
	WinBin     string
	LinuxBin   string
	Max        int
	DrainWait  time.Duration
	UpdateWait time.Duration
	Nodes      []string
	DryRun     bool
	// All 为真时一轮做完继续下一轮，直到没有可更新的在线设备。
	All bool
}

// UpdateEvent 是滚动升级的一条进度：start 表示开始动某台，
// done / failed 表示这台结束。Total 是本次待更新的在线设备数。
type UpdateEvent struct {
	Phase   string  `json:"phase"`
	Node    string  `json:"node,omitempty"`
	From    string  `json:"from,omitempty"`
	To      string  `json:"to,omitempty"`
	Total   int     `json:"total,omitempty"`
	Index   int     `json:"index,omitempty"`
	Status  string  `json:"status,omitempty"`
	Error   string  `json:"error,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
}

// UpdateBinaries 返回滚动升级默认用的两份新二进制，并确认它们真的存在。
// 面板在动手前先调一次，避免每台都失败在「新二进制不可用」。
func UpdateBinaries() (string, string, error) {
	win := defaultBin("farm.exe")
	linux := defaultBin("farm-linux-amd64")
	var missing []string
	for _, p := range []string{win, linux} {
		fi, err := os.Stat(p)
		if err != nil || fi.Size() < 1<<20 {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return win, linux, fmt.Errorf("找不到可用的新二进制：%s（要和 farm.exe 放同一目录）", strings.Join(missing, "、"))
	}
	return win, linux, nil
}

// RunFleetUpdate 执行滚动升级，可被 CLI 或面板调用。
// 失败即停：一台失败就返回，绝不把整个舰队一起推下去。
func RunFleetUpdate(ctx context.Context, c *Client, opts UpdateOptions, report func(UpdateEvent)) ([]UpdateResult, error) {
	if opts.Target == "" {
		return nil, fmt.Errorf("不知道目标版本")
	}
	if opts.Max < 1 {
		opts.Max = 1
	}
	if opts.DrainWait <= 0 {
		opts.DrainWait = 3 * time.Minute
	}
	if opts.UpdateWait <= 0 {
		opts.UpdateWait = 75 * time.Second
	}
	io := updateOpts{
		target: opts.Target, winBin: opts.WinBin, linuxBin: opts.LinuxBin,
		max: opts.Max, drainWait: opts.DrainWait, updateWait: opts.UpdateWait,
		dryRun: opts.DryRun, nodes: strings.Join(opts.Nodes, ","),
	}
	g := globals{config: opts.ConfigPath}
	unlock, err := acquireUpdateLock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	var out []UpdateResult
	total := 0
	for {
		nodes, err := c.ListNodes(ctx)
		if err != nil {
			return out, fmt.Errorf("读不到节点表: %w", err)
		}
		todo := updateCandidates(nodes, io)
		if len(todo) == 0 {
			break
		}
		if total == 0 {
			total = len(todo)
		}
		batch := todo
		if len(batch) > io.max {
			batch = batch[:io.max]
		}
		for _, n := range batch {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			if report != nil {
				report(UpdateEvent{Phase: "start", Node: n.NodeID, From: n.AgentVersion, To: io.target, Total: total, Index: len(out) + 1})
			}
			r := UpdateResult{Node: n.NodeID, From: n.AgentVersion, To: io.target, Status: "skipped"}
			t0 := time.Now()
			if io.dryRun {
				r.Status = "dry-run"
				out = append(out, r)
				if report != nil {
					report(UpdateEvent{Phase: "done", Node: n.NodeID, From: r.From, To: r.To, Status: r.Status, Total: total, Index: len(out)})
				}
				continue
			}
			downtime, err := updateNode(ctx, c, g, n, io)
			r.Downtime = downtime.Seconds()
			if err != nil {
				r.Status = "failed"
				r.Error = err.Error()
				out = append(out, r)
				if report != nil {
					report(UpdateEvent{Phase: "failed", Node: n.NodeID, From: r.From, To: r.To, Status: r.Status, Error: r.Error, Total: total, Index: len(out)})
				}
				return out, nil
			}
			r.Status = "done"
			r.Seconds = time.Since(t0).Seconds()
			out = append(out, r)
			if report != nil {
				report(UpdateEvent{Phase: "done", Node: n.NodeID, From: r.From, To: r.To, Status: r.Status, Seconds: r.Seconds, Total: total, Index: len(out)})
			}
		}
		if !opts.All || len(todo) <= io.max {
			break
		}
	}
	return out, nil
}

func cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	opts := updateOpts{}
	fs.StringVar(&opts.target, "target", "", "目标 agent 版本；默认取当前 farm 版本")
	fs.StringVar(&opts.winBin, "win-bin", "", "Windows 新 agent 二进制路径")
	fs.StringVar(&opts.linuxBin, "linux-bin", "", "Linux 新 agent 二进制路径")
	fs.IntVar(&opts.max, "max", 1, "每次最多更新几台（默认 1，滚动升级）")
	fs.DurationVar(&opts.drainWait, "drain-timeout", 3*time.Minute, "单台等待存量任务跑完的上限")
	fs.DurationVar(&opts.updateWait, "update-timeout", 75*time.Second, "单台换二进制并回连的上限（看门狗 45s 后自动回滚）")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "只打印计划，不动机器")
	fs.BoolVar(&opts.watch, "watch", false, "常驻循环，按 interval 反复检查")
	fs.DurationVar(&opts.interval, "interval", 30*time.Minute, "watch 模式的检查间隔")
	fs.StringVar(&opts.nodes, "node", "", "只处理这些节点，逗号分隔")
	parseArgs(fs, args)

	if opts.target == "" {
		opts.target = Version
	}
	if opts.target == "" || opts.target == "dev" {
		return fmt.Errorf("不知道目标版本；用 --target 指定，例如 --target 1.0.0")
	}
	if opts.max < 1 {
		return fmt.Errorf("max 必须 >= 1")
	}
	if opts.winBin == "" {
		opts.winBin = defaultBin("farm.exe")
	}
	if opts.linuxBin == "" {
		opts.linuxBin = defaultBin("farm-linux-amd64")
	}

	c, err := g.client()
	if err != nil {
		return err
	}
	unlock, err := acquireUpdateLock()
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for {
		results, err := updatePass(ctx, c, g, opts)
		if err != nil {
			return err
		}
		if g.json {
			if err := emitJSON(results); err != nil {
				return err
			}
		} else if len(results) == 0 {
			fmt.Printf("%s 没有需要更新的在线节点（目标 %s）\n", time.Now().Format("15:04:05"), opts.target)
		} else {
			for _, r := range results {
				fmt.Printf("%s: %s → %s [%s]", r.Node, r.From, r.To, r.Status)
				if r.Error != "" {
					fmt.Printf(" %s", r.Error)
				}
				if r.Seconds > 0 {
					fmt.Printf(" %.1fs", r.Seconds)
				}
				if r.Downtime > 0 {
					fmt.Printf(" 断线 %.1fs", r.Downtime)
				}
				fmt.Println()
			}
		}
		for _, r := range results {
			if r.Status == "failed" {
				if opts.watch {
					continue
				}
				return &exitError{code: 1, msg: fmt.Sprintf("%s 更新失败: %s", r.Node, r.Error)}
			}
		}
		if !opts.watch {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(opts.interval):
		}
	}
}

// acquireUpdateLock 防止自动更新和手动更新同时动两台机器。锁文件在本机临时目录；
// 超过 15 分钟视为上次进程崩溃留下的陈旧锁，自动清掉。
func acquireUpdateLock() (func(), error) {
	// 锁必须放在可执行文件旁边，不能放 os.TempDir()：手动更新是当前用户，
	// 计划任务是 SYSTEM，两者的临时目录不同，放临时目录等于没锁。
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(filepath.Dir(exe), ".farm-update.lock")
	if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > 15*time.Minute {
		_ = os.Remove(path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("已有一个 farm update 在跑（锁 %s）；等它结束再试", path)
	}
	fmt.Fprintf(f, "%d\n", os.Getpid())
	_ = f.Close()
	return func() { _ = os.Remove(path) }, nil
}

func defaultBin(name string) string {
	exe, err := os.Executable()
	if err != nil {
		return name
	}
	dir := filepath.Dir(exe)
	// 不再优先用旁边的预压缩 .gz：那是手工产物，可能比同名二进制旧，
	// 选中它等于悄悄回滚版本（部署脚本会 exec 一个 gzip 文件）。
	// 压缩现在由 prepareUpdateBinary 在传之前现做，永远压的是刚构建的那份。
	cand := filepath.Join(dir, name)
	if _, err := os.Stat(cand); err == nil {
		return cand
	}
	return name
}

func updatePass(ctx context.Context, c *Client, g globals, opts updateOpts) ([]updateResult, error) {
	nodes, err := c.ListNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("读不到节点表: %w", err)
	}
	todo := updateCandidates(nodes, opts)
	if len(todo) > opts.max {
		todo = todo[:opts.max]
	}
	var out []updateResult
	for _, n := range todo {
		r := updateResult{Node: n.NodeID, From: n.AgentVersion, To: opts.target, Status: "skipped"}
		t0 := time.Now()
		if opts.dryRun {
			r.Status = "dry-run"
			out = append(out, r)
			continue
		}
		downtime, err := updateNode(ctx, c, g, n, opts)
		if err != nil {
			r.Status = "failed"
			r.Error = err.Error()
			r.Downtime = downtime.Seconds()
			out = append(out, r)
			return out, nil
		}
		r.Status = "done"
		r.Seconds = time.Since(t0).Seconds()
		r.Downtime = downtime.Seconds()
		out = append(out, r)
	}
	return out, nil
}

// updateCandidates 算出这一轮该动哪些节点：在线、未被禁用、版本比目标旧。
// updatePass 与 RunFleetUpdate 共用同一份筛选与排序，避免 CLI 和面板口径漂移。
func updateCandidates(nodes []protocol.NodeView, opts updateOpts) []protocol.NodeView {
	want := map[string]bool{}
	for _, id := range splitComma(opts.nodes) {
		want[id] = true
	}
	var todo []protocol.NodeView
	for _, n := range nodes {
		if n.ConnStatus != protocol.Online || n.AdminState == protocol.AdminDisabled {
			continue
		}
		if len(want) > 0 && !want[n.NodeID] {
			continue
		}
		if n.AgentVersion == opts.target {
			continue
		}
		// 防降级：计划任务可能还钉着旧 --target，不能让已经更新的节点被刷回去。
		if !versionNewer(opts.target, n.AgentVersion) {
			continue
		}
		todo = append(todo, n)
	}
	sort.Slice(todo, func(i, j int) bool {
		return todo[i].NodeID < todo[j].NodeID
	})
	return todo
}

// versionNewer 判断 a 是否比 b 新。点分数字比较，忽略 -dev / +meta 后缀；
// 有任一侧解析不出来就返回 true，让未知格式照常走升级流程。
func versionNewer(a, b string) bool {
	pa, oka := parseVersion(a)
	pb, okb := parseVersion(b)
	if !oka || !okb {
		return true
	}
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parseVersion(s string) ([3]int, bool) {
	var out [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func updateNode(ctx context.Context, c *Client, g globals, n protocol.NodeView, opts updateOpts) (time.Duration, error) {
	if n.OS == "windows" && opts.winBin == "" {
		return 0, fmt.Errorf("%s 是 Windows，但没有 --win-bin", n.NodeID)
	}
	if n.OS == "linux" && opts.linuxBin == "" {
		return 0, fmt.Errorf("%s 是 Linux，但没有 --linux-bin", n.NodeID)
	}
	bin := opts.winBin
	script := deployPS1
	scriptName := "deploy-agent.ps1"
	watchdog := watchdogPS1
	watchdogName := "watchdog-agent.ps1"
	agentExe := resolveAgentExe(ctx, c, n)
	if n.OS == "linux" {
		bin = opts.linuxBin
		script = deploySH
		scriptName = "deploy-agent.sh"
		watchdog = watchdogSH
		watchdogName = "watchdog-agent.sh"
	}
	dir := pickUpdateDir(n)
	if dir == "" {
		return 0, fmt.Errorf("%s 没有可写的受管目录", n.NodeID)
	}
	// 先确认本地新二进制存在且不是空文件。
	if fi, err := os.Stat(bin); err != nil || fi.Size() < 1<<20 {
		return 0, fmt.Errorf("新二进制不可用 %s: %v", bin, err)
	}
	// Linux 先本地 gzip：deploy-agent.sh 认 .gz 自己解压，第二跳能省一半时间。
	localBin, cleanupBin, err := prepareUpdateBinary(n.OS, bin)
	if err != nil {
		return 0, fmt.Errorf("准备新二进制失败: %w", err)
	}
	defer cleanupBin()

	remoteBin := remoteJoin(n.OS, dir, "farm.exe")
	remoteScript := remoteJoin(n.OS, dir, scriptName)
	remoteWatchdog := remoteJoin(n.OS, dir, watchdogName)
	if n.OS == "linux" {
		remoteName := "farm"
		if strings.HasSuffix(strings.ToLower(localBin), ".gz") {
			remoteName = "farm.gz"
		}
		remoteBin = remoteJoin(n.OS, dir, remoteName)
	} else if strings.HasSuffix(strings.ToLower(localBin), ".zip") {
		remoteBin = remoteJoin(n.OS, dir, "farm.zip")
	}
	statusFile := remoteJoin(n.OS, dir, fmt.Sprintf("deploy-status-%d.txt", time.Now().UnixNano()))

	fmt.Printf("%s: %s → %s，目录 %s\n", n.NodeID, n.AgentVersion, opts.target, dir)

	// 先把二进制和两个脚本放到受管目录；此时节点还没排水，不影响存量任务。
	gg := g
	gg.json = false
	if err := uploadBinary(ctx, c, gg, n.NodeID, n.OS, dir, localBin, remoteBin); err != nil {
		return 0, fmt.Errorf("传二进制失败: %w", err)
	}
	if err := putUpdateScript(gg, n.NodeID, script, remoteScript, 120); err != nil {
		return 0, fmt.Errorf("传部署脚本失败: %w", err)
	}
	if err := putUpdateScript(gg, n.NodeID, watchdog, remoteWatchdog, 120); err != nil {
		return 0, fmt.Errorf("传看门狗脚本失败: %w", err)
	}

	// 排水：不再接新任务，等存量跑完。超时就恢复接单，下一轮再试。
	if err := c.SetAdminState(ctx, n.NodeID, "drain"); err != nil {
		return 0, fmt.Errorf("排水失败: %w", err)
	}
	if err := waitNodeIdle(ctx, c, n.NodeID, opts.drainWait); err != nil {
		_ = c.SetAdminState(ctx, n.NodeID, "enable")
		return 0, err
	}

	// 先拉起独立看门狗，再动二进制。看门狗在 45s 内没看到 ok/rolled back
	// 就恢复备份并启动服务，把“部署脚本卡住”的停机时间封顶。
	if err := armUpdateWatchdog(ctx, c, n, remoteWatchdog, agentExe, statusFile); err != nil {
		_ = c.SetAdminState(ctx, n.NodeID, "enable")
		return 0, fmt.Errorf("看门狗拉起失败，未动二进制: %w", err)
	}

	// 拉起游离的部署进程：Windows 用计划任务，Linux 用 systemd-run。
	var launch string
	if n.OS == "windows" {
		launch = fmt.Sprintf(`schtasks.exe /create /tn farm-autoupdate /tr "powershell -NoProfile -ExecutionPolicy Bypass -File %s -Src %s -Dst %s -StatusFile %s" /sc once /st 00:00 /ru SYSTEM /rl HIGHEST /f; schtasks.exe /run /tn farm-autoupdate`,
			remoteScript, remoteBin, agentExe, statusFile)
	} else {
		unit := fmt.Sprintf("farm-autoupdate-%d", time.Now().Unix())
		launch = fmt.Sprintf("systemd-run --unit=%s --collect bash %s %s %s %s", unit, remoteScript, remoteBin, agentExe, statusFile)
	}
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode:    n.NodeID,
		Kind:          protocol.KindShell,
		Cmd:           launch,
		TimeoutSec:    60,
		Priority:      5,
		AllowDraining: true,
	})
	if err != nil {
		_ = c.SetAdminState(ctx, n.NodeID, "enable")
		return 0, fmt.Errorf("拉起部署进程失败: %w", err)
	}
	if _, err := c.WaitTerminal(ctx, resp.JobID, 90*time.Second); err != nil {
		_ = c.SetAdminState(ctx, n.NodeID, "enable")
		return 0, fmt.Errorf("部署进程没有正常启动: %w", err)
	}

	// 等新 agent 回连并上报目标版本。deploy-agent 自带失败回滚，独立看门狗兜底。
	downtime, err := waitNodeVersion(ctx, c, n.NodeID, opts.target, opts.updateWait)
	if err != nil {
		_ = c.SetAdminState(ctx, n.NodeID, "enable")
		return downtime, err
	}
	if err := c.SetAdminState(ctx, n.NodeID, "enable"); err != nil {
		return downtime, fmt.Errorf("更新成功但恢复接单失败: %w", err)
	}
	fmt.Printf("%s: 已到 %s，恢复接单\n", n.NodeID, opts.target)
	return downtime, nil
}

// prepareUpdateBinary 把二进制压一遍再推：Linux 出 .gz（deploy-agent.sh 自己 gunzip），
// Windows 出 .zip（deploy-agent.ps1 自己 Expand-Archive）。跨网上传 14–22 MB 的原始
// 二进制通常比传 6–7 MB 的压缩包慢，具体耗时取决于 hub 出口链路。
func prepareUpdateBinary(osName, local string) (string, func(), error) {
	noop := func() {}
	switch osName {
	case "windows":
		if strings.HasSuffix(strings.ToLower(local), ".zip") {
			return local, noop, nil
		}
		return packUpdateZip(local)
	case "linux":
		// 调用方可能直接给一份 .gz（--linux-bin farm.gz）。再压一遍会得到「gzip 里套 gzip」，
		// 部署脚本 gunzip 一次后拿到的仍是压缩包，systemd 报 203/EXEC。
		if strings.HasSuffix(strings.ToLower(local), ".gz") {
			return local, noop, nil
		}
		return packUpdateGz(local)
	}
	return local, noop, nil
}

func packUpdateGz(local string) (string, func(), error) {
	src, err := os.Open(local)
	if err != nil {
		return "", func() {}, err
	}
	defer src.Close()
	tmp, err := os.CreateTemp("", "farm-update-*.gz")
	if err != nil {
		return "", func() {}, err
	}
	name := tmp.Name()
	fail := func(e error) (string, func(), error) {
		tmp.Close()
		os.Remove(name)
		return "", func() {}, e
	}
	zw := gzip.NewWriter(tmp)
	if _, err := io.Copy(zw, src); err != nil {
		zw.Close()
		return fail(fmt.Errorf("压缩 %s: %w", local, err))
	}
	if err := zw.Close(); err != nil {
		return fail(fmt.Errorf("压缩收尾 %s: %w", local, err))
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return "", func() {}, err
	}
	return name, func() { os.Remove(name) }, nil
}

// packUpdateZip 打一个只含 farm.exe 的 zip，deploy-agent.ps1 解到临时目录后照常换文件。
func packUpdateZip(local string) (string, func(), error) {
	src, err := os.Open(local)
	if err != nil {
		return "", func() {}, err
	}
	defer src.Close()
	tmp, err := os.CreateTemp("", "farm-update-*.zip")
	if err != nil {
		return "", func() {}, err
	}
	name := tmp.Name()
	fail := func(e error) (string, func(), error) {
		tmp.Close()
		os.Remove(name)
		return "", func() {}, e
	}
	zw := zip.NewWriter(tmp)
	w, err := zw.Create("farm.exe")
	if err != nil {
		zw.Close()
		return fail(err)
	}
	if _, err := io.Copy(w, src); err != nil {
		zw.Close()
		return fail(fmt.Errorf("打包 %s: %w", local, err))
	}
	if err := zw.Close(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return "", func() {}, err
	}
	return name, func() { os.Remove(name) }, nil
}

func uploadBinary(ctx context.Context, c *Client, g globals, node, osName, dir, local, remote string) error {
	fi, err := os.Stat(local)
	if err != nil {
		return err
	}
	// 超时按 128 KB/s 兜底算：链路再差也不至于比这更慢，但别在 0.3 MB/s 上只给 600 秒。
	timeout := 600
	if sec := int(fi.Size()>>10)/128 + 120; sec > timeout {
		timeout = sec
	}
	if fi.Size() <= updateOneShotMax {
		return fsPut(g, node, local, remote, timeout, 0)
	}
	data, err := os.ReadFile(local)
	if err != nil {
		return err
	}
	chunkSize := (len(data) + updateChunkParts - 1) / updateChunkParts
	if chunkSize > updateChunkMax {
		chunkSize = updateChunkMax
	}
	chunkSize = (chunkSize + 4095) &^ 4095
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	var parts []string
	cleanup := func() {
		if len(parts) == 0 {
			return
		}
		var cmd string
		if osName == "windows" {
			q := make([]string, len(parts))
			for i, p := range parts {
				q[i] = `"` + p + `"`
			}
			cmd = `cmd.exe /c del /q ` + strings.Join(q, " ")
		} else {
			q := make([]string, len(parts))
			for i, p := range parts {
				q[i] = shellQuote(p)
			}
			cmd = "rm -f " + strings.Join(q, " ")
		}
		_ = runUpdateShell(ctx, c, node, cmd, 30)
	}
	for i := 0; i < len(data); i += int(chunkSize) {
		end := i + int(chunkSize)
		if end > len(data) {
			end = len(data)
		}
		tmp, err := os.CreateTemp("", "farm-update-chunk-*")
		if err != nil {
			cleanup()
			return err
		}
		name := tmp.Name()
		if _, err := tmp.Write(data[i:end]); err != nil {
			tmp.Close()
			os.Remove(name)
			cleanup()
			return err
		}
		if err := tmp.Close(); err != nil {
			os.Remove(name)
			cleanup()
			return err
		}
		part := remoteJoin(osName, dir, fmt.Sprintf("farm-%s.part.%03d", tag, i/int(chunkSize)))
		var perr error
		for try := 1; try <= 3; try++ {
			perr = fsPut(g, node, name, part, timeout, 0)
			if perr == nil {
				break
			}
			if try < 3 {
				time.Sleep(5 * time.Second)
			}
		}
		if perr != nil {
			os.Remove(name)
			cleanup()
			return fmt.Errorf("第 %d 片: %w", i/int(chunkSize)+1, perr)
		}
		os.Remove(name)
		parts = append(parts, part)
	}
	var cmd string
	if osName == "windows" {
		q := make([]string, len(parts))
		for i, p := range parts {
			q[i] = `"` + p + `"`
		}
		cmd = `cmd.exe /c copy /b ` + strings.Join(q, "+") + ` "` + remote + `"`
	} else {
		q := make([]string, len(parts))
		for i, p := range parts {
			q[i] = shellQuote(p)
		}
		cmd = "cat " + strings.Join(q, " ") + " > " + shellQuote(remote)
	}
	if err := runUpdateShell(ctx, c, node, cmd, 180); err != nil {
		return fmt.Errorf("拼接分片失败: %w", err)
	}
	cleanup()
	return nil
}

func runUpdateShell(ctx context.Context, c *Client, node, cmd string, timeout int) error {
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode:    node,
		Kind:          protocol.KindShell,
		Cmd:           cmd,
		TimeoutSec:    timeout,
		Priority:      5,
		AllowDraining: true,
	})
	if err != nil {
		return err
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(timeout+30)*time.Second)
	if err != nil {
		return err
	}
	if j.Status != protocol.Done {
		return fmt.Errorf("任务 %s 状态 %s: %s", j.JobID, j.Status, j.Summary)
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func putUpdateScript(g globals, node string, data []byte, remote string, timeout int) error {
	tmp, err := os.CreateTemp("", "farm-update-script-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fsPut(g, node, name, remote, timeout, 0)
}

func armUpdateWatchdog(ctx context.Context, c *Client, n protocol.NodeView, remoteWatchdog, agentExe, statusFile string) error {
	var launch string
	if n.OS == "windows" {
		task := "farm-update-watchdog"
		launch = fmt.Sprintf(`schtasks.exe /create /tn %s /tr "powershell -NoProfile -ExecutionPolicy Bypass -File %s -Dst %s -Bak %s -StatusFile %s -TimeoutSec %d" /sc once /st 00:00 /ru SYSTEM /rl HIGHEST /f; schtasks.exe /run /tn %s`,
			task, remoteWatchdog, agentExe, agentExe+".prev", statusFile, updateWatchdogSec, task)
	} else {
		unit := fmt.Sprintf("farm-update-watchdog-%d", time.Now().UnixNano())
		launch = fmt.Sprintf("systemd-run --unit=%s --collect bash %s %s %s %s %d",
			unit, remoteWatchdog, agentExe, agentExe+".prev", statusFile, updateWatchdogSec)
	}
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode:    n.NodeID,
		Kind:          protocol.KindShell,
		Cmd:           launch,
		TimeoutSec:    30,
		Priority:      5,
		AllowDraining: true,
	})
	if err != nil {
		return err
	}
	if _, err := c.WaitTerminal(ctx, resp.JobID, 30*time.Second); err != nil {
		return err
	}
	return nil
}

func waitNodeIdle(ctx context.Context, c *Client, id string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		nodes, err := c.ListNodes(ctx)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if n.NodeID != id {
				continue
			}
			if n.ActiveJobs == 0 && n.QueuedJobs == 0 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s 在 %s 内还有存量任务，已恢复接单，下一轮再试", id, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func waitNodeVersion(ctx context.Context, c *Client, id, want string, limit time.Duration) (time.Duration, error) {
	deadline := time.Now().Add(limit)
	var last string
	var offlineSince time.Time
	for {
		nodes, err := c.ListNodes(ctx)
		if err != nil {
			return 0, err
		}
		found := false
		for _, n := range nodes {
			if n.NodeID != id {
				continue
			}
			found = true
			last = n.AgentVersion
			if n.ConnStatus == protocol.Online && n.AgentVersion == want {
				if offlineSince.IsZero() {
					return 0, nil
				}
				return time.Since(offlineSince), nil
			}
			if n.ConnStatus != protocol.Online && offlineSince.IsZero() {
				offlineSince = time.Now()
			}
		}
		if !found && offlineSince.IsZero() {
			offlineSince = time.Now()
		}
		if time.Now().After(deadline) {
			var downtime time.Duration
			if !offlineSince.IsZero() {
				downtime = time.Since(offlineSince)
			}
			return downtime, fmt.Errorf("%s 在 %s 内没有回连到 %s（最后版本 %s，断线 %.1fs）；看门狗应在 %ds 内回滚，检查节点状态",
				id, limit, want, orDash(last), downtime.Seconds(), updateWatchdogSec)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// resolveAgentExe 返回节点上 agent 的真实二进制路径。Linux 固定 /usr/local/bin/farm；
// Windows 从服务 ImagePath 读，读不到才退回 D:\farm-work\farm.exe。
// 各机器安装位置并不统一（控制机 pc1 在 D:\software\farm\farm.exe），写死会让那台
// 部署脚本直接报 dst missing。
func resolveAgentExe(ctx context.Context, c *Client, n protocol.NodeView) string {
	if n.OS != "windows" {
		return "/usr/local/bin/farm"
	}
	const fallback = `D:\farm-work\farm.exe`
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: n.NodeID,
		Kind:       protocol.KindShell,
		Cmd:        `(Get-CimInstance Win32_Service -Filter "Name='farm-agent'").PathName`,
		TimeoutSec: 20,
		Priority:   5,
	})
	if err != nil {
		return fallback
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, 30*time.Second)
	if err != nil || j.Status != protocol.Done {
		return fallback
	}
	if exe := parseServiceExe(j.Summary); exe != "" {
		return exe
	}
	return fallback
}

// parseServiceExe 从服务 ImagePath（可能带引号和参数）里取出可执行文件路径。
func parseServiceExe(out string) string {
	line := strings.TrimSpace(out)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" {
		return ""
	}
	if strings.HasPrefix(line, `"`) {
		if i := strings.Index(line[1:], `"`); i > 0 {
			return line[1 : 1+i]
		}
		return ""
	}
	lower := strings.ToLower(line)
	if i := strings.Index(lower, ".exe"); i >= 0 {
		return strings.TrimSpace(line[:i+4])
	}
	return ""
}

func pickUpdateDir(n protocol.NodeView) string {
	if n.OS == "windows" {
		for _, d := range n.AllowedDirs {
			if strings.EqualFold(strings.TrimRight(d, `\`), `D:\farm-work`) {
				return `D:\farm-work\.farm-update`
			}
		}
		return `C:\ProgramData\farm\work\.farm-update`
	}
	for _, want := range []string{"/var/lib/farm/work", "/tmp"} {
		for _, d := range n.AllowedDirs {
			if strings.TrimRight(d, "/") == want {
				return want + "/.farm-update"
			}
		}
	}
	if len(n.AllowedDirs) > 0 {
		return strings.TrimRight(n.AllowedDirs[0], "/") + "/.farm-update"
	}
	return ""
}

func remoteJoin(osName, dir, name string) string {
	if osName == "windows" {
		return strings.TrimRight(dir, `\`) + `\` + name
	}
	return strings.TrimRight(dir, "/") + "/" + name
}

func splitComma(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
