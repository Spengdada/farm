package cli

import (
	"context"
	"flag"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// cmdBatch 是 AI 用的批量入口：一次提交 N 条独立命令，按 size 决定并行度。
//
// small: 默认 1 路，池只挑高权重快节点，适合 hostname / df / 小脚本。
// large: 默认按池内同系统节点的空闲槽位并发，适合编译、批处理、批量采集。
// 真正的“分摊”由 hub 的 pool 派发完成；本命令只负责把任务尽快喂进去。
type batchResult struct {
	Index  int     `json:"i"`
	JobID  string  `json:"job_id,omitempty"`
	Node   string  `json:"node,omitempty"`
	Status string  `json:"status,omitempty"`
	Exit   int     `json:"exit_code,omitempty"`
	Err    string  `json:"error,omitempty"`
	Sec    float64 `json:"sec,omitempty"`
}

func cmdBatch(args []string) error {
	fs := flag.NewFlagSet("batch", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	pool := fs.String("pool", "*", "目标池；* 表示所有已入池节点")
	size := fs.String("size", "auto", "small / large / auto（auto: <=2 条 small，否则 large）")
	repeat := fs.Int("repeat", 1, "任务条数，1..1000")
	parallel := fs.Int("parallel", 0, "并发数；0=small 1 路 / large 按池内空闲槽位")
	timeout := fs.Int("timeout", 300, "单任务超时秒数")
	cwd := fs.String("cwd", "", "远端工作目录，必须在受管目录内")
	confirm := fs.Bool("yes", false, "确认执行高危命令")
	parseArgs(fs, args)

	cmdline := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if cmdline == "" {
		return fmt.Errorf("用法：farm batch --pool <池> [--size small|large|auto] [--repeat N] [--parallel N] \"<命令，可用 {i}>\"")
	}
	if *repeat < 1 || *repeat > 1000 {
		return fmt.Errorf("repeat 必须在 1..1000")
	}
	if *timeout <= 0 {
		*timeout = 300
	}

	sizeValue := strings.ToLower(strings.TrimSpace(*size))
	switch sizeValue {
	case "small", "large":
	case "auto":
		if *repeat <= 2 {
			sizeValue = "small"
		} else {
			sizeValue = "large"
		}
	default:
		return fmt.Errorf("size 只能是 small / large / auto")
	}

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	nodes, err := c.ListNodes(ctx)
	if err != nil {
		return fmt.Errorf("读不到节点表: %w", err)
	}
	par := *parallel
	if par <= 0 {
		if sizeValue == "small" {
			par = 1
		} else {
			par = poolFreeSlots(nodes, *pool, runtime.GOOS)
		}
	}
	if par < 1 {
		par = 1
	}
	if par > *repeat {
		par = *repeat
	}

	results := make([]batchResult, *repeat)
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 1; i <= *repeat; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			t0 := time.Now()
			cmd := strings.ReplaceAll(cmdline, "{i}", strconv.Itoa(i))
			submitSize := sizeValue
			if submitSize == "large" {
				submitSize = ""
			}
			resp, err := c.Submit(ctx, protocol.SubmitRequest{
				Pool:          *pool,
				Size:          submitSize,
				ClientOS:      runtime.GOOS,
				Kind:          protocol.KindShell,
				Cmd:           cmd,
				Cwd:           *cwd,
				TimeoutSec:    *timeout,
				ConfirmDanger: *confirm,
			})
			if err != nil {
				results[i-1] = batchResult{Index: i, Err: err.Error(), Sec: time.Since(t0).Seconds()}
				return
			}
			j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(*timeout+30)*time.Second)
			if err != nil {
				results[i-1] = batchResult{Index: i, JobID: resp.JobID, Node: resp.NodeID,
					Err: err.Error(), Sec: time.Since(t0).Seconds()}
				return
			}
			results[i-1] = batchResult{Index: i, JobID: resp.JobID, Node: j.TargetNode,
				Status: string(j.Status), Exit: j.ExitCode, Sec: time.Since(t0).Seconds()}
		}(i)
	}
	wg.Wait()

	failed := 0
	for _, r := range results {
		if r.Err != "" || r.Status != string(protocol.Done) {
			failed++
		}
	}
	if g.json {
		if err := emitJSON(map[string]any{
			"pool": *pool, "size": sizeValue, "repeat": *repeat, "parallel": par,
			"wall_sec": time.Since(start).Seconds(), "failed": failed, "tasks": results,
		}); err != nil {
			return err
		}
	} else {
		fmt.Printf("batch pool=%s size=%s repeat=%d parallel=%d wall=%.1fs failed=%d\n",
			*pool, sizeValue, *repeat, par, time.Since(start).Seconds(), failed)
		for _, r := range results {
			if r.Err != "" {
				fmt.Printf("  #%d ERROR %s\n", r.Index, r.Err)
				continue
			}
			fmt.Printf("  #%d %s %s exit=%d %.1fs\n", r.Index, r.JobID, r.Node, r.Exit, r.Sec)
		}
	}
	if failed > 0 {
		return &exitError{code: 1, msg: fmt.Sprintf("%d/%d 条批量任务失败", failed, *repeat)}
	}
	return nil
}

// poolFreeSlots 估算同系统池成员的空闲槽位；只用于 batch 的默认并发。
// 拿不到 max_slots 的旧 hub 按 1 算，宁可少开不把队列打爆。
func poolFreeSlots(nodes []protocol.NodeView, pool, clientOS string) int {
	total := 0
	for _, n := range nodes {
		if n.ConnStatus != protocol.Online || n.Metered {
			continue
		}
		if n.OS != "" && n.OS != clientOS {
			continue
		}
		if pool == "*" {
			if len(n.Pools) == 0 {
				continue
			}
		} else if !contains(n.Pools, pool) {
			continue
		}
		slots := n.MaxSlots
		if slots <= 0 {
			slots = 1
		}
		free := slots - n.ActiveJobs
		if free > 0 {
			total += free
		}
	}
	if total <= 0 {
		return 1
	}
	return total
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
