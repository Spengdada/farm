package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// transferProgress 在 stderr 上显示文件传输的实时进度/速度。
// 终端里用 \r 原地刷新；不是终端时只在结束时打一行汇总，避免弄乱日志。
type transferProgress struct {
	label   string
	total   int64
	out     io.Writer
	live    bool
	start   time.Time
	last    time.Time
	bytes   int64
	printed bool
}

func newTransferProgress(label string, total int64, quiet bool) *transferProgress {
	if quiet {
		return nil
	}
	live := false
	if fi, err := os.Stderr.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		live = true
	}
	return &transferProgress{label: label, total: total, out: os.Stderr, live: live, start: time.Now()}
}

func (p *transferProgress) setTotal(total int64) {
	if p != nil && total > 0 {
		p.total = total
	}
}

func (p *transferProgress) add(n int64) {
	if p == nil || n <= 0 {
		return
	}
	p.bytes += n
	now := time.Now()
	if p.live && (p.last.IsZero() || now.Sub(p.last) >= 300*time.Millisecond) {
		p.print(now)
		p.last = now
	}
}

func (p *transferProgress) speed(now time.Time) string {
	el := now.Sub(p.start).Seconds()
	if el <= 0 {
		return "0B"
	}
	return humanBytes(int64(float64(p.bytes)/el)) + "/s"
}

func (p *transferProgress) print(now time.Time) {
	pct := ""
	if p.total > 0 {
		pct = fmt.Sprintf("%5.1f%%  ", float64(p.bytes)*100/float64(p.total))
	}
	fmt.Fprintf(p.out, "\r  传输 %s：%s%s  %s", p.label, pct, humanBytes(p.bytes), p.speed(now))
	p.printed = true
}

func (p *transferProgress) finish() {
	if p == nil || p.bytes == 0 {
		return
	}
	now := time.Now()
	if p.live && p.printed {
		p.print(now)
		fmt.Fprintln(p.out)
	}
	fmt.Fprintf(p.out, "  传输 %s：%s，用时 %s，平均 %s\n",
		p.label, humanBytes(p.bytes), now.Sub(p.start).Round(100*time.Millisecond), p.speed(now))
}

type progressReader struct {
	r io.Reader
	p *transferProgress
}

func (x *progressReader) Read(b []byte) (int, error) {
	n, err := x.r.Read(b)
	x.p.add(int64(n))
	return n, err
}

type progressWriter struct {
	w io.Writer
	p *transferProgress
}

func (x *progressWriter) Write(b []byte) (int, error) {
	n, err := x.w.Write(b)
	x.p.add(int64(n))
	return n, err
}

// parseRateLimit 接受 "5MB" / "5MB/s" / "500KB/s" / "1048576" 这类写法（1024 进制）。
func parseRateLimit(s string) (int64, error) {
	raw := strings.ToLower(strings.TrimSpace(s))
	if raw == "" {
		return 0, nil
	}
	raw = strings.TrimSuffix(raw, "/s")
	raw = strings.TrimSuffix(raw, "ps")
	mult := int64(1)
	for _, suf := range []struct {
		s string
		m int64
	}{
		{"gib", 1 << 30}, {"gb", 1 << 30}, {"g", 1 << 30},
		{"mib", 1 << 20}, {"mb", 1 << 20}, {"m", 1 << 20},
		{"kib", 1 << 10}, {"kb", 1 << 10}, {"k", 1 << 10},
		{"b", 1},
	} {
		if strings.HasSuffix(raw, suf.s) {
			raw = strings.TrimSuffix(raw, suf.s)
			mult = suf.m
			break
		}
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("--limit 格式不对 %q（例：5MB、10MB/s）", s)
	}
	n := int64(v * float64(mult))
	if n <= 0 {
		return 0, fmt.Errorf("--limit 必须大于 0")
	}
	return n, nil
}

// rateLimitedReader 是简单的字节速率限制（按累计字节应耗时休眠）。
// 每块最多读 rate/8，保证休眠粒度约 125ms，取消时最多多等一小会儿。
type rateLimitedReader struct {
	r     io.Reader
	rate  int64
	start time.Time
	total int64
}

func (r *rateLimitedReader) Read(p []byte) (int, error) {
	if r.start.IsZero() {
		r.start = time.Now()
	}
	chunk := r.rate / 8
	if chunk < 1 {
		chunk = 1
	}
	if int64(len(p)) > chunk {
		p = p[:chunk]
	}
	n, err := r.r.Read(p)
	r.total += int64(n)
	if n > 0 && r.rate > 0 {
		want := time.Duration(float64(r.total) / float64(r.rate) * float64(time.Second))
		if d := want - time.Since(r.start); d > 0 {
			time.Sleep(d)
		}
	}
	return n, err
}

func wrapProgressReader(r io.Reader, p *transferProgress) io.Reader {
	if p == nil {
		return r
	}
	return &progressReader{r: r, p: p}
}

func wrapProgressWriter(w io.Writer, p *transferProgress) io.Writer {
	if p == nil {
		return w
	}
	return &progressWriter{w: w, p: p}
}

func wrapRateLimitReader(r io.Reader, rate int64) io.Reader {
	if rate <= 0 {
		return r
	}
	return &rateLimitedReader{r: r, rate: rate}
}
