package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// directAutoMin 是「自动走直连」的体积门槛。小于它的文件走 hub 更快：
// 直连要多跑一个 shell 作业、多一次握手，小文件不值。
const directAutoMin = 2 << 20

// directHubFallbackMax 是直连失败后还允许回退 hub 的体积上限。
// hub 的中转区默认只有 4 GB（BlobsMaxMB），3 GB 的文件回退一次就把库撑满，
// 还会白等十几分钟，所以超过这个尺寸直接报错。
const directHubFallbackMax = 1 << 30

// cancelJobNow 用独立短超时上下文撤任务：用户 Ctrl+C 后原 ctx 已经取消，
// 拿它去调 Cancel 只会立刻失败，任务还会在 agent 上继续跑。
func cancelJobNow(c *Client, jobID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.Cancel(ctx, jobID)
}

// sortNodes 让 ls 输出稳定：在线的排前面，同状态按名字。
func sortNodes(ns []protocol.NodeView) {
	sort.Slice(ns, func(i, j int) bool {
		if ns[i].ConnStatus != ns[j].ConnStatus {
			return ns[i].ConnStatus == protocol.Online
		}
		return ns[i].NodeID < ns[j].NodeID
	})
}

// cmdFs 处理 fs get / fs put。
func cmdFs(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法：farm fs get|put --node <名字> <源> <目的>")
	}
	action, rest := args[0], args[1:]

	fs := flag.NewFlagSet("fs", flag.ExitOnError)
	var g globals
	addGlobals(fs, &g)
	node := fs.String("node", "", "目标节点")
	timeout := fs.Int("timeout", 600, "超时秒数")
	direct := fs.Bool("direct", false, "强制直连（不走 hub 中转）：本机起一次性 HTTP 端点，节点主动来传")
	noDirect := fs.Bool("no-direct", false, "禁用直连，强制走 hub 中转")
	advertise := fs.String("advertise", "", "direct 模式下节点访问本机的地址（IP 或 IP:端口），默认自动推算")
	limitStr := fs.String("limit", "", "传输限速，如 5MB / 10MB/s；不写=不限")
	parseArgs(fs, rest)

	if *node == "" || fs.NArg() < 2 {
		return fmt.Errorf("用法：farm fs get|put --node <名字> <源> <目的>")
	}
	a, b := fs.Arg(0), fs.Arg(1)
	rate, rerr := parseRateLimit(*limitStr)
	if rerr != nil {
		return rerr
	}

	switch action {
	case "get":
		// 远端 → 本地
		if fi, err := os.Stat(b); err == nil && fi.IsDir() {
			b = filepath.Join(b, filepath.Base(a))
		}
		if *direct || !*noDirect {
			c, err := g.client()
			if err != nil {
				return err
			}
			derr := fsGetDirect(g, c, *node, a, b, *advertise, *timeout, rate)
			if derr == nil {
				return nil
			}
			if *direct {
				return derr
			}
			fmt.Fprintf(os.Stderr, "%v\n回退 hub 中转。\n", derr)
		}
		return fsGet(g, *node, a, b, *timeout, rate)
	case "put":
		// 本地 → 远端
		fi, statErr := os.Stat(a)
		tryDirect := *direct || (!*noDirect && statErr == nil && !fi.IsDir() && fi.Size() >= directAutoMin)
		if tryDirect {
			c, err := g.client()
			if err != nil {
				return err
			}
			derr := fsPutDirect(g, c, *node, a, b, *advertise, *timeout, rate)
			if derr == nil {
				return nil
			}
			if *direct {
				return derr
			}
			// 超过 1 GiB 不再回退：hub 中转区默认 4 GB 配额，回退只会把库撑满。
			if statErr == nil && fi.Size() >= directHubFallbackMax {
				return fmt.Errorf("%v\n文件 %d 字节超过 hub 回退上限 %d，不回退。请改用其它直连方式或拆分文件。", derr, fi.Size(), int64(directHubFallbackMax))
			}
			fmt.Fprintf(os.Stderr, "%v\n回退 hub 中转。\n", derr)
		}
		return fsPut(g, *node, a, b, *timeout, rate)
	default:
		return fmt.Errorf("fs 只支持 get 和 put，收到 %q", action)
	}
}

func fsGet(g globals, node, remote, local string, timeout int, rate int64) error {
	if fi, err := os.Stat(local); err == nil && fi.IsDir() {
		local = filepath.Join(local, filepath.Base(remote))
	}

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	// 任务和 blob 必须在同一个 hub 上，先钉死再提交；全舰队不在线就当场报错，别排队。
	if _, found, scanned := c.PinTo(ctx, node); !found && scanned {
		return fmt.Errorf("节点 %s 在所有 hub 上都不在线，文件操作没提交", node)
	}

	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node,
		Kind:       protocol.KindGet,
		RemotePath: remote,
		TimeoutSec: timeout,
	})
	if err != nil {
		return err
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(timeout)*time.Second+30*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			_ = cancelJobNow(c, resp.JobID)
			return fmt.Errorf("已取消：已请求 hub 撤销任务 %s（%v）", resp.JobID, err)
		}
		return err
	}
	if j.Status != protocol.Done {
		printJob(j)
		if j.Summary != "" {
			fmt.Print(truncate(j.Summary, j.LogPath))
		}
		return &exitError{code: j.ExitCode, msg: "取文件失败"}
	}
	prog := newTransferProgress("下载", 0, g.json)
	defer prog.finish()
	n, err := c.DownloadBlob(ctx, resp.JobID, local, prog, rate)
	if err != nil {
		return err
	}
	if g.json {
		return emitJSON(map[string]any{
			"job_id": resp.JobID, "local": local, "remote": remote, "bytes": n,
		})
	}
	fmt.Printf("%s:%s → %s（%d 字节）\n", node, remote, local, n)
	return nil
}

func fsPut(g globals, node, local, remote string, timeout int, rate int64) error {
	fi, err := os.Stat(local)
	if err != nil {
		return fmt.Errorf("本地文件不可读: %w", err)
	}
	if fi.IsDir() {
		return fmt.Errorf("V1 只支持单文件，目录同步是 V2 的 farm fs sync")
	}

	c, err := g.client()
	if err != nil {
		return err
	}
	ctx, cancel := g.ctx()
	defer cancel()
	// 任务和 blob 必须在同一个 hub 上，先钉死再提交；全舰队不在线就当场报错，别排队。
	if _, found, scanned := c.PinTo(ctx, node); !found && scanned {
		return fmt.Errorf("节点 %s 在所有 hub 上都不在线，文件操作没提交", node)
	}

	// 先建任务拿到 job_id，再按 id 上传，最后等 agent 落盘。
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node,
		Kind:       protocol.KindPut,
		RemotePath: remote,
		LocalPath:  filepath.Base(local),
		TimeoutSec: timeout,
	})
	if err != nil {
		return err
	}
	prog := newTransferProgress("上传", fi.Size(), g.json)
	defer prog.finish()
	if _, err := c.UploadBlob(ctx, resp.JobID, local, prog, rate); err != nil {
		_ = cancelJobNow(c, resp.JobID)
		return fmt.Errorf("上传失败: %w", err)
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(timeout)*time.Second+30*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			_ = cancelJobNow(c, resp.JobID)
			return fmt.Errorf("已取消：已请求 hub 撤销任务 %s（%v）", resp.JobID, err)
		}
		return err
	}
	if j.Status != protocol.Done {
		printJob(j)
		if j.Summary != "" {
			fmt.Print(truncate(j.Summary, j.LogPath))
		}
		return &exitError{code: j.ExitCode, msg: "推文件失败"}
	}
	if g.json {
		return emitJSON(map[string]any{
			"job_id": resp.JobID, "local": local, "remote": remote, "bytes": fi.Size(),
		})
	}
	fmt.Printf("%s → %s:%s（%d 字节）\n", local, node, remote, fi.Size())
	return nil
}
