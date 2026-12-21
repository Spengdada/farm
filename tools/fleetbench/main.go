// fleetbench 把一个固定任务队列同时喂给本机进程和 farm 远端节点，测批量任务的墙钟吞吐。
//
// 本机 worker 直接启动 taskgen；远端 worker 每条任务调用一次 farm run --node/--pool
// 并等它结束。所有 worker 共用一个任务队列，所以快机器会自动多拿任务。
//
//	go run .\tools\fleetbench -label local-16 -tasks 48 -mb 1024 -local 16
//	go run .\tools\fleetbench -label local-pool -tasks 48 -mb 1024 -local 16 -pool build -pool-workers 3
//	go run .\tools\fleetbench -label mixed -tasks 48 -mb 1024 -local 16 \
//	  -pool build -pool-workers 3 -node node-a=3=linux -node node-b=1=linux
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type nodeSpec struct {
	ID    string
	Slots int
	OS    string
}

type nodeList []nodeSpec

func (n *nodeList) String() string {
	var parts []string
	for _, s := range *n {
		parts = append(parts, fmt.Sprintf("%s=%d=%s", s.ID, s.Slots, s.OS))
	}
	return strings.Join(parts, ",")
}

func (n *nodeList) Set(v string) error {
	fields := strings.Split(v, "=")
	if len(fields) != 3 {
		return fmt.Errorf("node 格式: id=slots=os")
	}
	var slots int
	if _, err := fmt.Sscanf(fields[1], "%d", &slots); err != nil || slots <= 0 {
		return fmt.Errorf("slots 必须是正整数")
	}
	osName := strings.ToLower(fields[2])
	if osName != "windows" && osName != "linux" {
		return fmt.Errorf("os 只能是 windows 或 linux")
	}
	*n = append(*n, nodeSpec{ID: fields[0], Slots: slots, OS: osName})
	return nil
}

type worker struct {
	Label string
	Kind  string // local / pool / node
	Node  string
	OS    string
}

type taskResult struct {
	Worker string  `json:"worker"`
	ID     string  `json:"id"`
	Sec    float64 `json:"sec"`
	Err    string  `json:"err,omitempty"`
}

type report struct {
	Label         string         `json:"label"`
	Tasks         int            `json:"tasks"`
	MiB           int            `json:"mb"`
	WallSeconds   float64        `json:"wall_s"`
	TasksPerSec   float64        `json:"tasks_per_sec"`
	Done          int            `json:"done"`
	Failed        int            `json:"failed"`
	LocalWorkers  int            `json:"local_workers"`
	Pool          string         `json:"pool,omitempty"`
	PoolWorkers   int            `json:"pool_workers,omitempty"`
	RemoteWorkers int            `json:"remote_workers"`
	PerWorker     map[string]int `json:"per_worker"`
	AvgTaskSec    float64        `json:"avg_task_s"`
	P50TaskSec    float64        `json:"p50_task_s"`
	MaxTaskSec    float64        `json:"max_task_s"`
}

func main() {
	farmExe := flag.String("farm", `bin\farm.exe`, "farm CLI")
	taskgen := flag.String("taskgen", `D:\farm-work\bench\taskgen.exe`, "本机 taskgen")
	winTaskgen := flag.String("win-taskgen", `D:\farm-work\bench\taskgen.exe`, "Windows 远端 taskgen")
	linuxTaskgen := flag.String("linux-taskgen", `/var/lib/farm/work/bench/taskgen`, "Linux 远端 taskgen")
	winOut := flag.String("win-out", `D:\farm-work\bench\out`, "Windows 远端输出目录")
	linuxOut := flag.String("linux-out", `/var/lib/farm/work/bench/out`, "Linux 远端输出目录")
	localOut := flag.String("local-out", `D:\farm-work\bench\out`, "本机输出目录")
	tasks := flag.Int("tasks", 48, "任务数")
	mib := flag.Int("mb", 1024, "每个任务哈希 MiB")
	localWorkers := flag.Int("local", 16, "本机并发 worker 数")
	pool := flag.String("pool", "", "池名；空表示不派池")
	poolWorkers := flag.Int("pool-workers", 0, "池 worker 数")
	label := flag.String("label", "run", "报告标签")
	timeout := flag.Duration("task-timeout", 120*time.Second, "单任务超时")
	var nodes nodeList
	flag.Var(&nodes, "node", "远端节点：id=slots=os，可重复")
	flag.Parse()

	if *tasks <= 0 || *mib <= 0 || *localWorkers < 0 || *poolWorkers < 0 {
		fmt.Fprintln(os.Stderr, "tasks/mb 必须为正，local/pool-workers 不能为负")
		os.Exit(2)
	}
	if *poolWorkers > 0 && *pool == "" {
		fmt.Fprintln(os.Stderr, "-pool-workers 需要同时给 -pool")
		os.Exit(2)
	}

	workers := make([]worker, 0, *localWorkers+*poolWorkers+16)
	for i := 1; i <= *localWorkers; i++ {
		workers = append(workers, worker{Label: fmt.Sprintf("local#%02d", i), Kind: "local"})
	}
	for i := 1; i <= *poolWorkers; i++ {
		workers = append(workers, worker{Label: fmt.Sprintf("pool/%s#%02d", *pool, i), Kind: "pool", OS: "windows"})
	}
	for _, n := range nodes {
		for i := 1; i <= n.Slots; i++ {
			workers = append(workers, worker{Label: fmt.Sprintf("%s#%02d", n.ID, i), Kind: "node", Node: n.ID, OS: n.OS})
		}
	}
	if len(workers) == 0 {
		fmt.Fprintln(os.Stderr, "没有 worker")
		os.Exit(2)
	}

	runID := time.Now().Format("0102-150405")
	taskCh := make(chan string)
	results := make(chan taskResult, *tasks)
	var wg sync.WaitGroup

	start := time.Now()
	for _, w := range workers {
		wg.Add(1)
		go func(w worker) {
			defer wg.Done()
			for id := range taskCh {
				t0 := time.Now()
				var err error
				switch w.Kind {
				case "local":
					err = runLocal(*taskgen, *localOut, id, *mib, *timeout)
				case "pool":
					cmd := fmt.Sprintf(`%s -id %s -mb %d -out %s\%s.json`, *winTaskgen, id, *mib, *winOut, id)
					err = runFarm(*farmExe, *pool, "", cmd, *timeout)
				case "node":
					tg, out := *linuxTaskgen, *linuxOut
					sep := "/"
					if w.OS == "windows" {
						tg, out, sep = *winTaskgen, *winOut, `\`
					}
					cmd := fmt.Sprintf("%s -id %s -mb %d -out %s%s%s.json", tg, id, *mib, out, sep, id)
					err = runFarm(*farmExe, "", w.Node, cmd, *timeout)
				}
				r := taskResult{Worker: w.Label, ID: id, Sec: time.Since(t0).Seconds()}
				if err != nil {
					r.Err = err.Error()
				}
				results <- r
			}
		}(w)
	}

	for i := 0; i < *tasks; i++ {
		taskCh <- fmt.Sprintf("%s-%s-%03d", sanitize(*label), runID, i+1)
	}
	close(taskCh)
	wg.Wait()
	wall := time.Since(start)
	close(results)

	rep := report{
		Label:         *label,
		Tasks:         *tasks,
		MiB:           *mib,
		WallSeconds:   wall.Seconds(),
		LocalWorkers:  *localWorkers,
		Pool:          *pool,
		PoolWorkers:   *poolWorkers,
		RemoteWorkers: len(nodes),
		PerWorker:     map[string]int{},
	}
	var secs []float64
	var errs []string
	for r := range results {
		rep.PerWorker[r.Worker]++
		if r.Err != "" {
			rep.Failed++
			errs = append(errs, fmt.Sprintf("%s %s: %s", r.Worker, r.ID, r.Err))
			continue
		}
		rep.Done++
		secs = append(secs, r.Sec)
	}
	if wall > 0 {
		rep.TasksPerSec = float64(rep.Done) / wall.Seconds()
	}
	if len(secs) > 0 {
		sort.Float64s(secs)
		var sum float64
		for _, s := range secs {
			sum += s
		}
		rep.AvgTaskSec = sum / float64(len(secs))
		rep.P50TaskSec = secs[len(secs)/2]
		rep.MaxTaskSec = secs[len(secs)-1]
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if rep.Failed > 0 {
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, e)
		}
		os.Exit(1)
	}
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "run"
	}
	return b.String()
}

func runLocal(exe, outDir, id string, mib int, timeout time.Duration) error {
	out := filepath.Join(outDir, id+".json")
	cmd := exec.Command(exe, "-id", id, "-mb", fmt.Sprint(mib), "-out", out)
	done := make(chan error, 1)
	go func() {
		body, err := cmd.CombinedOutput()
		if err != nil {
			done <- fmt.Errorf("%w: %s", err, tail(string(body), 500))
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		return fmt.Errorf("本机任务超时")
	}
}

func runFarm(farmExe, pool, node, remoteCmd string, timeout time.Duration) error {
	args := []string{"run"}
	if pool != "" {
		args = append(args, "--pool", pool)
	} else {
		args = append(args, "--node", node)
	}
	args = append(args, "--timeout", fmt.Sprint(int(timeout.Seconds())), "--", remoteCmd)
	cmd := exec.Command(farmExe, args...)
	done := make(chan error, 1)
	go func() {
		body, err := cmd.CombinedOutput()
		if err != nil {
			done <- fmt.Errorf("%w: %s", err, tail(string(body), 500))
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout + 30*time.Second):
		_ = cmd.Process.Kill()
		return fmt.Errorf("farm 任务超时")
	}
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
