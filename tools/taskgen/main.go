// taskgen 是一个确定性的单线程 CPU 负载，用来测“批量制作任务”的吞吐。
//
// 每个任务独立完成：对 1 MiB 缓冲区做 N 轮 SHA-256，最后写一份很小的 JSON
// 回执。默认 1 个任务；给 -count/-workers 后在一个进程内跑一批，避免把
// “启动进程”的开销算进辅助机效率。
//
//	go build -ldflags "-s -w" -o bin\taskgen.exe .\tools\taskgen
//	$env:GOOS='linux'; go build -ldflags "-s -w" -o bin\taskgen-linux-amd64 .\tools\taskgen
//
// 用法：
//
//	taskgen -id job-001 -mb 1024 -out D:\farm-work\bench\job-001.json
//	taskgen -id shard -count 24 -workers 4 -mb 512 -outdir D:\farm-work\bench\out
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

const blockSize = 1 << 20

type result struct {
	ID      string  `json:"id"`
	Host    string  `json:"host"`
	OS      string  `json:"os"`
	Arch    string  `json:"arch"`
	MiB     int     `json:"mb"`
	Seconds float64 `json:"seconds"`
	MBps    float64 `json:"mbps"`
	Digest  string  `json:"digest"`
	PID     int     `json:"pid"`
}

type batchResult struct {
	ID          string  `json:"id"`
	Host        string  `json:"host"`
	OS          string  `json:"os"`
	Arch        string  `json:"arch"`
	Count       int     `json:"count"`
	Workers     int     `json:"workers"`
	MiB         int     `json:"mb"`
	Seconds     float64 `json:"seconds"`
	TasksPerSec float64 `json:"tasks_per_sec"`
	SumDigest   string  `json:"sum_digest"`
}

func main() {
	id := flag.String("id", "", "任务 id 或批次前缀")
	mib := flag.Int("mb", 1024, "每个任务哈希多少 MiB")
	out := flag.String("out", "", "单任务结果 JSON 路径（count=1 时可用）")
	outDir := flag.String("outdir", "", "批量结果目录")
	count := flag.Int("count", 1, "任务数")
	workers := flag.Int("workers", 1, "并发 worker 数")
	flag.Parse()

	if *id == "" || *mib <= 0 || *count <= 0 || *workers <= 0 {
		fmt.Fprintln(os.Stderr, "用法: taskgen -id <id> -mb <MiB> [-out <path>] | -count <n> -workers <n> [-outdir <dir>]")
		os.Exit(2)
	}

	if *count == 1 && *outDir == "" {
		r := runOne(*id, *mib)
		body, err := json.Marshal(r)
		if err != nil {
			fail(err)
		}
		if *out != "" {
			if err := writeFile(*out, append(body, '\n')); err != nil {
				fail(err)
			}
		}
		fmt.Println(string(body))
		return
	}

	start := time.Now()
	results := make([]result, *count)
	var next int64
	var wg sync.WaitGroup
	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				n := int(atomic.AddInt64(&next, 1))
				if n > *count {
					return
				}
				taskID := fmt.Sprintf("%s-%04d", *id, n)
				r := runOne(taskID, *mib)
				results[n-1] = r
				if *outDir != "" {
					body, err := json.Marshal(r)
					if err != nil {
						fail(err)
						return
					}
					if err := writeFile(filepath.Join(*outDir, taskID+".json"), append(body, '\n')); err != nil {
						fail(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	host, _ := os.Hostname()
	h := sha256.New()
	for _, r := range results {
		_, _ = h.Write([]byte(r.Digest))
	}
	br := batchResult{
		ID:          *id,
		Host:        host,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Count:       *count,
		Workers:     *workers,
		MiB:         *mib,
		Seconds:     elapsed.Seconds(),
		TasksPerSec: float64(*count) / elapsed.Seconds(),
		SumDigest:   hex.EncodeToString(h.Sum(nil)),
	}
	body, err := json.Marshal(br)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(body))
}

func runOne(id string, mib int) result {
	seed := sha256.Sum256([]byte(id))
	buf := make([]byte, blockSize)
	for i := range buf {
		buf[i] = byte(i*131 + int(seed[i%len(seed)]))
	}

	h := sha256.New()
	start := time.Now()
	for n := 0; n < mib; n++ {
		binary.LittleEndian.PutUint64(buf[:8], uint64(n))
		copy(buf[8:40], seed[:])
		_, _ = h.Write(buf)
	}
	elapsed := time.Since(start)
	sum := hex.EncodeToString(h.Sum(nil))
	host, _ := os.Hostname()
	return result{
		ID:      id,
		Host:    host,
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,
		MiB:     mib,
		Seconds: elapsed.Seconds(),
		MBps:    float64(mib) / elapsed.Seconds(),
		Digest:  sum,
		PID:     os.Getpid(),
	}
}

func writeFile(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o644)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
