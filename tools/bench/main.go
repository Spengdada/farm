// bench 是舰队基准测试：同一个静态二进制跑到每台机器上，量四件事——
// 单核整数、单核浮点、SHA-256 吞吐、内存分配吞吐，外加多核扩展比。
//
// 为什么不用现成工具：Windows 上是 PowerShell、Linux 上是 bash，跑同一件事的实现都不一样，
// 出来的数没法横向比。交叉编译成两个平台的静态二进制，每台机器跑的是同一份机器码，
// 差异才只剩硬件本身。
//
//	go build -ldflags "-s -w" -o bin\bench.exe .\tools\bench
//	$env:GOOS='linux'; go build -ldflags "-s -w" -o bin\bench-linux-amd64 .\tools\bench
//
// 用法：bench            输出一行 JSON
//
//	bench -v        同时把每项的人话版打到 stderr
package main

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
)

const (
	intIters  = 200_000_000 // 单核 xorshift 次数，老 CVM 上约 1 s
	fmaIters  = 100_000_000
	shaBytes  = 128 << 20 // 128 MB
	allocByte = 256 << 20
	chunk     = 1 << 20
)

var (
	sinkInt   uint64
	sinkFloat float64
	sinkHash  [32]byte
	sinkAlloc int
)

//go:noinline
func xorshift(n int) uint64 {
	x := uint64(0x9E3779B97F4A7C15)
	for i := 0; i < n; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		x += uint64(i)
	}
	return x
}

//go:noinline
func fma(n int) float64 {
	s, a := 0.0, 1.0000001
	for i := 0; i < n; i++ {
		s = s*a + float64(i&1023)*0.5
	}
	return s
}

type result struct {
	Host string `json:"host"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
	Go   string `json:"go"`
	// Cores 是 runtime.NumCPU()，即真正能被 Go 用满的核数（含超线程）。
	Cores int `json:"cores"`

	IntMops   float64 `json:"int_mops"`    // 单核整数，百万次/秒
	FmaMflops float64 `json:"fma_mflops"`  // 单核浮点，百万次/秒
	ShaMbps   float64 `json:"sha_mbps"`    // SHA-256 吞吐
	AllocMbps float64 `json:"alloc_mbps"`  // 分配 + GC 吞吐
	ParWall   float64 `json:"par_wall_s"`  // 全核各跑 4000 万次的墙钟
	ParSpeed  float64 `json:"par_speedup"` // 相对单核的扩展比（理想 = cores）
	Wall      float64 `json:"wall_s"`      // 整个程序耗时

	Checksum map[string]string `json:"checksum"`
}

func main() {
	verbose := flag.Bool("v", false, "把每项结果打到 stderr")
	flag.Parse()

	t0 := time.Now()
	var r result

	r.Host, _ = os.Hostname()
	r.OS, r.Arch, r.Go = runtime.GOOS, runtime.GOARCH, runtime.Version()
	r.Cores = runtime.NumCPU()

	// 1) 单核整数：分支可预测、无内存访问，纯 ALU 吞吐。
	st := time.Now()
	sinkInt = xorshift(intIters)
	singleWall := time.Since(st).Seconds()
	r.IntMops = float64(intIters) / singleWall / 1e6

	// 2) 单核浮点：一条乘法 + 一条加法串行依赖，测的是单核主频与 FMA 延迟。
	st = time.Now()
	sinkFloat = fma(fmaIters)
	fmaWall := time.Since(st).Seconds()
	r.FmaMflops = float64(fmaIters) / fmaWall / 1e6

	// 3) SHA-256：有 SHA-NI 的新 CPU 会快一个数量级，最能看出机器新旧。
	buf := make([]byte, chunk)
	for i := range buf {
		buf[i] = byte(i)
	}
	h := sha256.New()
	st = time.Now()
	for off := 0; off < shaBytes; off += chunk {
		buf[0] = byte(off)
		h.Write(buf)
	}
	shaWall := time.Since(st).Seconds()
	copy(sinkHash[:], h.Sum(nil))
	r.ShaMbps = float64(shaBytes) / shaWall / (1 << 20)

	// 4) 分配吞吐：256 MB 一块一块要来再放掉，顺带把 GC 带上量。
	st = time.Now()
	kept := make([][]byte, 0, allocByte/chunk)
	for done := 0; done < allocByte; done += chunk {
		b := make([]byte, chunk)
		// 每页摸一下：只 make 不写，拿到的是「借页」速度（几十 GB/s），不是真写。
		for i := 0; i < chunk; i += 4096 {
			b[i] = byte(i)
		}
		b[chunk-1] = 2
		kept = append(kept, b)
	}
	sinkAlloc = len(kept)
	sinkAlloc += int(kept[0][0]) + int(kept[len(kept)-1][chunk-1])
	allocWall := time.Since(st).Seconds()
	r.AllocMbps = float64(allocByte) / allocWall / (1 << 20)
	kept = nil
	runtime.GC()

	// 5) 多核扩展：每个 P 各跑一份和单核相同的活，理想情况下墙钟不变。
	st = time.Now()
	var wg sync.WaitGroup
	results := make([]uint64, r.Cores)
	for i := 0; i < r.Cores; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = xorshift(intIters)
		}(i)
	}
	wg.Wait()
	r.ParWall = time.Since(st).Seconds()
	var acc uint64
	for _, v := range results {
		acc ^= v
	}
	sinkInt ^= acc
	r.ParSpeed = float64(r.Cores) * singleWall / r.ParWall

	r.Wall = time.Since(t0).Seconds()
	r.Checksum = map[string]string{
		"int":   fmt.Sprintf("%x", sinkInt),
		"float": fmt.Sprintf("%.6f", sinkFloat),
		"sha":   fmt.Sprintf("%x", sinkHash[:6]),
		"alloc": fmt.Sprintf("%d", sinkAlloc),
	}

	if *verbose {
		fmt.Fprintf(os.Stderr, "%s %s/%s cores=%d go=%s\n", r.Host, r.OS, r.Arch, r.Cores, r.Go)
		fmt.Fprintf(os.Stderr, "  整数  %.0f Mops/s\n", r.IntMops)
		fmt.Fprintf(os.Stderr, "  浮点  %.0f Mflops/s\n", r.FmaMflops)
		fmt.Fprintf(os.Stderr, "  SHA   %.0f MB/s\n", r.ShaMbps)
		fmt.Fprintf(os.Stderr, "  分配  %.0f MB/s\n", r.AllocMbps)
		fmt.Fprintf(os.Stderr, "  多核  %.2fx（%d 核，墙钟 %.2fs）\n", r.ParSpeed, r.Cores, r.ParWall)
	}

	enc := json.NewEncoder(os.Stdout)
	if err := enc.Encode(r); err != nil {
		os.Exit(1)
	}
}
