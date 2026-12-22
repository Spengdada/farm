package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/safepath"
)

// 输出摘要策略：头 80 行 + 尾 100 行，保护 CLI 侧 AI 的上下文窗口。
const (
	summaryHead = 80
	summaryTail = 100
	chunkPeriod = 400 * time.Millisecond
)

// pending 分片缓存的上限。hub 的 JobSpec 与分片走同一条 WS，
// agent 建 sink 有个几毫秒窗口，分片会抢跑；窗口之外不该无限攒。
const (
	maxPendingJobs       = 64
	maxPendingChunks     = 16
	maxPendingBytes      = 2 << 20
	pendingQueueTTL      = 2 * time.Minute
	maxChunkFailuresNote = "分片缓存超限，任务失败"
)

// runHandle 允许从外部取消一个正在跑的任务。
type runHandle struct {
	jobID  string
	cancel func()
}

func (h *runHandle) Cancel() {
	if h.cancel != nil {
		h.cancel()
	}
}

// execJob 是任务执行的唯一入口。
func (a *Agent) execJob(parent context.Context, spec protocol.JobSpec) {
	timeout := time.Duration(spec.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	// 关键：这里必须脱钩父 ctx。hub 断线不能让正在跑的任务中断。
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// 先把 cancel 装进句柄再登记：句柄带着 nil cancel 被别人拿到时，
	// 一次撤销就是 nil 调用 panic，而 agent 是常驻服务，panic 等于整台机器失联。
	h := &runHandle{jobID: spec.JobID, cancel: cancel}
	if _, loaded := a.running.LoadOrStore(spec.JobID, h); loaded {
		a.log.Warn("重复派发，忽略", "job", spec.JobID)
		return
	}
	defer a.running.Delete(spec.JobID)

	a.log.Info("开始执行", "job", spec.JobID, "kind", spec.Kind, "attempt", spec.Attempt,
		"timeout", timeout, "cwd", spec.Cwd)
	started := time.Now()

	res := protocol.JobResult{
		JobID:      spec.JobID,
		Attempt:    spec.Attempt,
		LeaseToken: spec.LeaseToken,
		StartedAt:  started,
	}

	// 显式列出支持的 kind。未知类型绝不降级成 shell 执行——
	// 那是「把同步计划当命令跑」这类事故的来源。
	switch spec.Kind {
	case protocol.KindShell:
		res = a.runShell(ctx, spec, res)
	case protocol.KindTail:
		res = a.runTail(ctx, spec, res)
	case protocol.KindGet:
		res = a.runGet(ctx, spec, res)
	case protocol.KindPut:
		res = a.runPut(ctx, spec, res)
	case protocol.KindDirect:
		res = a.runDirect(ctx, spec, res)
	default:
		res.Status = protocol.Failed
		res.TermReason = protocol.TermUnsupportedKind
		res.Err = fmt.Sprintf("不支持的任务类型 %q", spec.Kind)
	}

	res.FinishedAt = time.Now()

	// 失败原因必须进 summary，否则 CLI 只看到一个光秃秃的 failed，
	// 排查还得去翻 agent 本地日志。
	if res.Err != "" {
		if res.Summary != "" {
			res.Summary = "错误: " + res.Err + "\n" + res.Summary
		} else {
			res.Summary = "错误: " + res.Err
		}
	}

	// 先尝试直传，失败则落盘等重连补交。
	// 注意顺序：summary 必须在发出去之前补好，否则 hub 落库的是一份没有原因的失败。
	if !a.send(protocol.TypeResult, res) {
		a.log.Warn("hub 不可达，结果落盘待补交", "job", res.JobID, "status", res.Status)
		a.spoolResult(res)
	}
	a.log.Info("执行结束", "job", res.JobID, "status", res.Status, "exit", res.ExitCode,
		"reason", res.TermReason, "耗时", res.FinishedAt.Sub(res.StartedAt).Round(time.Millisecond))
}

// checkPath 在 agent 本机做真实路径校验（仅用于 cwd 这类目录）。
// 空白名单明确表示禁止文件操作，不再因为「老 hub 没下发目录」而放行。
func (a *Agent) checkPath(spec protocol.JobSpec, p string) (string, error) {
	if len(spec.AllowedDirs) == 0 {
		return "", fmt.Errorf("节点未配置受管目录（allowed_dirs），禁止路径操作: %s", p)
	}
	clean, err := safepath.Resolve(spec.AllowedDirs, p)
	if err != nil {
		return "", fmt.Errorf("路径校验失败: %w", err)
	}
	return clean, nil
}

// fileOp 是文件操作的类型，统一路径授权按操作类型做不同检查。
type fileOp string

const (
	fileOpStat  fileOp = "stat"
	fileOpRead  fileOp = "read"
	fileOpWrite fileOp = "write"
)

// validateFileOperation 是 Agent 端文件操作的统一授权入口：
// 校验操作类型、白名单（空 = 禁止）、规范化路径、真实路径、symlink/Junction、
// 文件类型与大小。CLI 与 hub 的检查只是前置拒绝，这里是最终执行端校验。
func (a *Agent) validateFileOperation(spec protocol.JobSpec, op fileOp, p string) (string, error) {
	if len(spec.AllowedDirs) == 0 {
		return "", fmt.Errorf("节点未配置受管目录（allowed_dirs），禁止文件操作")
	}
	clean, err := safepath.Resolve(spec.AllowedDirs, p)
	if err != nil {
		return "", fmt.Errorf("路径校验失败: %w", err)
	}
	fi, err := os.Lstat(clean)
	switch op {
	case fileOpStat, fileOpRead:
		if err != nil {
			return "", fmt.Errorf("文件不存在或不可读: %w", err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", safepath.ErrLink
		}
		if !fi.Mode().IsRegular() {
			return "", fmt.Errorf("只支持普通文件: %s", p)
		}
	case fileOpWrite:
		switch {
		case err == nil:
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", safepath.ErrLink
			}
			if fi.IsDir() {
				return "", fmt.Errorf("目标是目录，不能覆盖: %s", p)
			}
			if !fi.Mode().IsRegular() {
				return "", fmt.Errorf("目标不是普通文件: %s", p)
			}
		case errors.Is(err, os.ErrNotExist):
			// 新建文件：父目录真实路径已在 safepath.Resolve 里校验过。
		default:
			return "", fmt.Errorf("检查目标失败: %w", err)
		}
	default:
		return "", fmt.Errorf("未知文件操作 %q", op)
	}
	return clean, nil
}

// runShell 执行一条本地命令，输出实时回传并落盘。
func (a *Agent) runShell(ctx context.Context, spec protocol.JobSpec, res protocol.JobResult) protocol.JobResult {
	logPath := filepath.Join(a.opt.WorkDir, "logs", spec.JobID+".log")
	res.LogPath = logPath
	f, err := os.Create(logPath)
	if err != nil {
		res.Status = protocol.Failed
		res.Err = "创建日志失败: " + err.Error()
		return res
	}
	defer f.Close()

	if spec.Cwd != "" {
		if _, err := a.checkPath(spec, spec.Cwd); err != nil {
			res.Status = protocol.Failed
			res.Err = err.Error()
			return res
		}
		fi, err := os.Stat(spec.Cwd)
		if err != nil || !fi.IsDir() {
			res.Status = protocol.Failed
			res.Err = "工作目录不存在: " + spec.Cwd
			return res
		}
	}

	cmd := buildShell(ctx, spec.Cmd)
	cmd.Dir = spec.Cwd
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.Env = append(os.Environ(), "FARM_JOB_ID="+spec.JobID)
	// ctx 到期或撤销时杀掉整棵进程树，而不是只杀直接子进程。
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 5 * time.Second

	stop := a.streamLog(logPath, spec.JobID)
	runErr := cmd.Start()
	if runErr == nil {
		runErr = cmd.Wait()
	}
	stop()

	res.ExitCode = 0
	res.Status = protocol.Done
	if runErr != nil {
		res.ExitCode = exitCode(runErr)
		res.Status = protocol.Failed
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			res.TermReason = protocol.TermTimeout
			res.Err = fmt.Sprintf("超时 %ds，已终止进程树", spec.TimeoutSec)
		case errors.Is(ctx.Err(), context.Canceled):
			res.TermReason = protocol.TermCancelled
			res.Err = "任务被撤销，已终止进程树"
		case res.ExitCode == 0:
			res.TermReason = protocol.TermExitNonzero
			res.Err = runErr.Error()
		default:
			res.TermReason = protocol.TermExitNonzero
		}
	}
	res.Summary = summarizeFile(logPath)
	return res
}

// buildShell 按平台选壳。Windows 强制 UTF-8 输出，避免中文乱码。
func buildShell(ctx context.Context, line string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		prefix := `$OutputEncoding=[Console]::OutputEncoding=[Text.Encoding]::UTF8; ` +
			`$ProgressPreference='SilentlyContinue'; `
		c := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive",
			"-ExecutionPolicy", "Bypass", "-Command", prefix+line)
		hideWindow(c)
		return c
	}
	sh := "/bin/sh"
	if _, err := os.Stat("/bin/bash"); err == nil {
		sh = "/bin/bash"
	}
	c := exec.CommandContext(ctx, sh, "-c", "export LANG=C.UTF-8; "+line)
	hideWindow(c)
	return c
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// streamLog 边跑边把日志增量推给 hub。断线时静默丢弃，日志仍在本地。
func (a *Agent) streamLog(path, jobID string) func() {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		tk := time.NewTicker(chunkPeriod)
		defer tk.Stop()
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		r := bufio.NewReaderSize(f, 64<<10)
		var seq int64
		buf := make([]byte, 32<<10)
		for {
			select {
			case <-done:
				// 收尾时把剩余内容推完
				for {
					n, err := r.Read(buf)
					if n > 0 {
						seq++
						a.send(protocol.TypeOutput, protocol.OutputChunk{
							JobID: jobID, Seq: seq, Stream: "stdout", Data: string(buf[:n]),
						})
					}
					if err != nil {
						return
					}
				}
			case <-tk.C:
				for {
					n, err := r.Read(buf)
					if n > 0 {
						seq++
						a.send(protocol.TypeOutput, protocol.OutputChunk{
							JobID: jobID, Seq: seq, Stream: "stdout", Data: string(buf[:n]),
						})
					}
					if err != nil || n == 0 {
						break
					}
				}
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// summarizeFile 生成「头 80 + 尾 100」摘要。
func summarizeFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var head []string
	var tail []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	total := 0
	for sc.Scan() {
		line := sc.Text()
		total++
		if len(head) < summaryHead {
			head = append(head, line)
			continue
		}
		tail = append(tail, line)
		if len(tail) > summaryTail {
			tail = tail[1:]
		}
	}
	if total <= summaryHead {
		return strings.Join(head, "\n")
	}
	var b strings.Builder
	b.WriteString(strings.Join(head, "\n"))
	fmt.Fprintf(&b, "\n... [中间省略 %d 行，完整日志见 agent 端 logs/%s] ...\n", total-summaryHead-len(tail), filepath.Base(path))
	b.WriteString(strings.Join(tail, "\n"))
	return b.String()
}

// runTail 在 agent 侧读日志并过滤，只把命中行送回去——4G 节点不要拉整份文件。
func (a *Agent) runTail(ctx context.Context, spec protocol.JobSpec, res protocol.JobResult) protocol.JobResult {
	path, perr := a.validateFileOperation(spec, fileOpRead, spec.RemotePath)
	if perr != nil {
		res.Status = protocol.Failed
		res.Err = perr.Error()
		return res
	}
	f, err := os.Open(path)
	if err != nil {
		res.Status = protocol.Failed
		res.Err = "打开失败: " + err.Error()
		return res
	}
	defer f.Close()
	_ = ctx

	var re *regexp.Regexp
	if spec.Grep != "" {
		re, err = regexp.Compile(spec.Grep)
		if err != nil {
			res.Status = protocol.Failed
			res.Err = "grep 正则非法: " + err.Error()
			return res
		}
	}
	n := spec.Lines
	if n <= 0 {
		n = 100
	}

	// 从尾部倒读，避免整份文件进内存。
	lines, err := tailLines(f, n, re)
	if err != nil {
		res.Status = protocol.Failed
		res.Err = err.Error()
		return res
	}
	res.Status = protocol.Done
	res.Summary = strings.Join(lines, "\n")
	return res
}

// tailLines 用 Seek 从文件末尾往前扫，最多保留 n 行。
func tailLines(f *os.File, n int, re *regexp.Regexp) ([]string, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	const block = 64 << 10
	var buf []byte
	pos := size
	ring := make([]string, 0, n)
	for pos > 0 && len(ring) < n {
		readSize := int64(block)
		if pos < readSize {
			readSize = pos
		}
		pos -= readSize
		chunk := make([]byte, readSize)
		if _, err := f.ReadAt(chunk, pos); err != nil && err != io.EOF {
			return nil, err
		}
		buf = append(chunk, buf...)
		for len(ring) < n {
			i := lastIndexByte(buf, '\n')
			if i < 0 {
				break
			}
			line := string(buf[i+1:])
			buf = buf[:i]
			if line == "" && pos == 0 {
				continue
			}
			if re != nil && !re.MatchString(line) {
				continue
			}
			ring = append(ring, line)
		}
	}
	// ring 是倒序的，翻回来
	for i, j := 0, len(ring)-1; i < j; i, j = i+1, j-1 {
		ring[i], ring[j] = ring[j], ring[i]
	}
	return ring, nil
}

func lastIndexByte(b []byte, c byte) int {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == c {
			return i
		}
	}
	return -1
}

// ---------------------------------------------------------------------------
// 结构化直连文件传输（KindDirect）
// ---------------------------------------------------------------------------

// directHTTPClient 返回钉死临时端点证书指纹的 HTTPS 客户端。
// 自签临时证书不做 CA 链校验，但必须与 hub 通过可信控制链路下发的指纹完全一致。
func directHTTPClient(tlsFP string) (*http.Client, error) {
	want, ok := canonicalFP(tlsFP)
	if !ok {
		return nil, errors.New("direct 传输缺少合法的 TLS 证书指纹，拒绝连接")
	}
	tr := &http.Transport{
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, // 只跳过链校验，身份由指纹钉死
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				if len(rawCerts) == 0 {
					return errors.New("direct 端点未提供证书")
				}
				got, err := certSHA256(rawCerts[0])
				if err != nil {
					return err
				}
				if got != want {
					return fmt.Errorf("direct 端点证书指纹不符\n  期望 %s\n  实际 %s", want, got)
				}
				return nil
			},
		},
	}
	return &http.Client{Transport: tr}, nil
}

func directEndpointURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("direct 传输只接受 https:// 临时端点")
	}
	return nil
}

// openCheckedRegular 打开文件后再用 Lstat + SameFile 核对一次，防止校验与打开之间
// 文件被换成符号链接 / Junction / 别的文件（TOCTOU）。
func openCheckedRegular(path string) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("打开失败: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("读取文件信息失败: %w", err)
	}
	lfi, lerr := os.Lstat(path)
	if lerr != nil || lfi.Mode()&os.ModeSymlink != 0 || !os.SameFile(fi, lfi) {
		_ = f.Close()
		return nil, nil, errors.New("文件在校验后被替换，已拒绝")
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("只支持普通文件")
	}
	return f, fi, nil
}

// runDirect 是结构化直连文件操作的唯一入口。远端路径只来自 spec.RemotePath，
// 不拼接进任何 shell 命令；所有路径都先过 validateFileOperation 终审。
func (a *Agent) runDirect(ctx context.Context, spec protocol.JobSpec, res protocol.JobResult) protocol.JobResult {
	res.Status = protocol.Failed
	d := spec.Direct
	if d == nil {
		res.Err = "direct 任务缺少 direct 参数"
		return res
	}
	switch d.Op {
	case protocol.DirectStat:
		path, err := a.validateFileOperation(spec, fileOpStat, spec.RemotePath)
		if err != nil {
			res.Err = err.Error()
			return res
		}
		fi, err := os.Stat(path)
		if err != nil {
			res.Err = "读取文件大小失败: " + err.Error()
			return res
		}
		res.Status = protocol.Done
		res.Summary = strconv.FormatInt(fi.Size(), 10)
		return res
	case protocol.DirectFetch:
		return a.directFetch(ctx, spec, d, res)
	case protocol.DirectSend:
		return a.directSend(ctx, spec, d, res)
	default:
		res.Err = fmt.Sprintf("不支持的 direct 操作 %q", d.Op)
		return res
	}
}

// directFetch 从临时 HTTPS 端点拉文件，写到白名单内的 RemotePath。
func (a *Agent) directFetch(ctx context.Context, spec protocol.JobSpec, d *protocol.DirectSpec, res protocol.JobResult) protocol.JobResult {
	res.Status = protocol.Failed
	if err := directEndpointURL(d.URL); err != nil {
		res.Err = err.Error()
		return res
	}
	if d.Size < 0 {
		res.Err = "direct size 非法"
		return res
	}
	if d.Size > protocol.DirectMaxBytes {
		res.Err = fmt.Sprintf("direct 文件超过大小上限 %d 字节", protocol.DirectMaxBytes)
		return res
	}
	limit := d.Size
	if limit <= 0 {
		limit = protocol.DirectMaxBytes
	}
	target, err := a.validateFileOperation(spec, fileOpWrite, spec.RemotePath)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	dir := filepath.Dir(target)
	if fi, derr := os.Stat(dir); derr != nil || !fi.IsDir() {
		res.Err = "目标目录不存在: " + dir
		return res
	}
	client, err := directHTTPClient(d.TLSFingerprint)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	if d.SHA256 == "" {
		res.Err = "direct fetch 缺少 SHA-256，拒绝写入"
		return res
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL, nil)
	if err != nil {
		res.Err = "构造请求失败: " + err.Error()
		return res
	}
	resp, err := client.Do(req)
	if err != nil {
		res.Err = "拉取失败: " + err.Error()
		return res
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		res.Err = fmt.Sprintf("拉取失败: 端点返回 HTTP %d", resp.StatusCode)
		return res
	}
	if resp.ContentLength > limit {
		res.Err = fmt.Sprintf("下载超过大小上限：声明 %d 字节，上限 %d 字节", resp.ContentLength, limit)
		return res
	}
	// 目标目录里上一次崩溃遗留的 .farm-put-* 在此顺手清掉（超过 24h 才动）。
	recoverDir(a, dir)
	// 临时文件放目标目录，复用 .farm-put-* 前缀以便崩溃残留被 recoverDir 回收。
	tmp, err := os.CreateTemp(dir, ".farm-put-*")
	if err != nil {
		res.Err = "建临时文件失败: " + err.Error()
		return res
	}
	tmpName := tmp.Name()
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	n, cerr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, limit+1))
	if cerr != nil {
		_ = tmp.Close()
		res.Err = "下载中断: " + cerr.Error()
		return res
	}
	if n > limit {
		_ = tmp.Close()
		res.Err = fmt.Sprintf("下载超过大小上限：已读超过 %d 字节（上限 %d）", n, limit)
		return res
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		_ = tmp.Close()
		res.Err = fmt.Sprintf("下载不完整：声明 %d 字节，实际 %d 字节", resp.ContentLength, n)
		return res
	}
	if d.Size > 0 && n != d.Size {
		_ = tmp.Close()
		res.Err = fmt.Sprintf("字节数不符：期望 %d，实际 %d", d.Size, n)
		return res
	}
	want := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(d.SHA256)))
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		_ = tmp.Close()
		res.Err = fmt.Sprintf("SHA-256 不符：期望 %s，实际 %s", want, got)
		return res
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		res.Err = "落盘失败: " + err.Error()
		return res
	}
	if err := tmp.Close(); err != nil {
		res.Err = err.Error()
		return res
	}
	// 落盘前复核路径：防止检查与写入之间目标被换成符号链接/Junction。
	if _, err := a.validateFileOperation(spec, fileOpWrite, spec.RemotePath); err != nil {
		res.Err = err.Error()
		return res
	}
	if _, err := installFile(tmpName, target); err != nil {
		res.Err = "写入目标失败: " + err.Error()
		return res
	}
	installed = true
	res.Status = protocol.Done
	res.Summary = strconv.FormatInt(n, 10)
	return res
}

// directSend 把白名单内的 RemotePath 推到临时 HTTPS 端点。
func (a *Agent) directSend(ctx context.Context, spec protocol.JobSpec, d *protocol.DirectSpec, res protocol.JobResult) protocol.JobResult {
	res.Status = protocol.Failed
	if err := directEndpointURL(d.URL); err != nil {
		res.Err = err.Error()
		return res
	}
	path, err := a.validateFileOperation(spec, fileOpRead, spec.RemotePath)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	f, fi, err := openCheckedRegular(path)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	defer f.Close()
	if d.Size > 0 && fi.Size() != d.Size {
		res.Err = fmt.Sprintf("远端文件大小与预期不一致：期望 %d，实际 %d", d.Size, fi.Size())
		return res
	}
	if fi.Size() > protocol.DirectMaxBytes {
		res.Err = fmt.Sprintf("direct 文件超过大小上限 %d 字节", protocol.DirectMaxBytes)
		return res
	}
	// 发送端先算源文件 SHA-256。接收端边写边算并用 X-Farm-Sha256 比对，
	// 保证“传输完成”的同时大小和摘要都一致。
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		res.Err = "计算源文件 SHA-256 失败: " + err.Error()
		return res
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if d.SHA256 != "" && !strings.EqualFold(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(d.SHA256), ":", ""), " ", ""), sum) {
		res.Err = "源文件 SHA-256 与预期不一致"
		return res
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		res.Err = "重绕文件失败: " + err.Error()
		return res
	}
	client, err := directHTTPClient(d.TLSFingerprint)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, d.URL, f)
	if err != nil {
		res.Err = "构造请求失败: " + err.Error()
		return res
	}
	req.ContentLength = fi.Size()
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Farm-Sha256", sum)
	resp, err := client.Do(req)
	if err != nil {
		res.Err = "推送失败: " + err.Error()
		return res
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(body))
		if detail != "" {
			res.Err = fmt.Sprintf("推送失败: 端点返回 HTTP %d: %s", resp.StatusCode, detail)
		} else {
			res.Err = fmt.Sprintf("推送失败: 端点返回 HTTP %d", resp.StatusCode)
		}
		return res
	}
	if got := strings.TrimSpace(resp.Header.Get("X-Farm-Sha256")); got != "" && !strings.EqualFold(got, sum) {
		res.Err = fmt.Sprintf("推送失败：接收端回报的 SHA-256 不一致（期望 %s，回报 %s）", sum, got)
		return res
	}
	res.Status = protocol.Done
	res.Summary = strconv.FormatInt(fi.Size(), 10)
	return res
}

// ---------------------------------------------------------------------------
// 文件传输
// ---------------------------------------------------------------------------

// fileSink 收集 hub 推来的分片，写完再原子替换目标文件。
type fileSink struct {
	mu   sync.Mutex
	path string
	tmp  *os.File
	size int64
	done chan error
	fin  sync.Once // 只认第一个结论：先到的是错误就一直是错误
	end  atomic.Bool
}

// finish 交一次结论。done 只有 1 个缓冲位，而且这些调用来自 WS 读循环：
// 阻塞写进去就等于把整条连接卡死（错误之后紧跟一个 EOF 分片是常态）。
func (s *fileSink) finish(err error) {
	s.fin.Do(func() {
		s.end.Store(true)
		s.done <- err
	})
}

var sinks sync.Map // jobID -> *fileSink

// chunkQueue 缓存「比 JobSpec 先到」的分片。
// hub 的 SendIn 在派发后立刻开跑，而 agent 是在 goroutine 里建 sink，
// 中间有一个几毫秒的窗口，分片会抢在 sink 注册前到达。
// 窗口之外的积压必须有上限，否则断链会攒爆内存。
type chunkQueue struct {
	mu    sync.Mutex
	items []protocol.FileChunk
	bytes int64
	at    time.Time
	err   string
}

var pendingChunks sync.Map // jobID -> *chunkQueue

func (a *Agent) runPut(ctx context.Context, spec protocol.JobSpec, res protocol.JobResult) protocol.JobResult {
	target, perr := a.validateFileOperation(spec, fileOpWrite, spec.RemotePath)
	if perr != nil {
		res.Status = protocol.Failed
		res.Err = perr.Error()
		return res
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		res.Status = protocol.Failed
		res.Err = "建目录失败: " + err.Error()
		return res
	}
	// 建目录后再复核一次目标路径，避免父目录被换成链接后继续写入。
	if _, err := a.validateFileOperation(spec, fileOpWrite, spec.RemotePath); err != nil {
		res.Status = protocol.Failed
		res.Err = err.Error()
		return res
	}
	recoverDir(a, dir)

	tmp, err := os.CreateTemp(dir, ".farm-put-*")
	if err != nil {
		res.Status = protocol.Failed
		res.Err = err.Error()
		return res
	}
	sink := &fileSink{path: target, tmp: tmp, done: make(chan error, 1)}
	sinks.Store(spec.JobID, sink)
	defer sinks.Delete(spec.JobID)
	if early, ok := pendingChunks.LoadAndDelete(spec.JobID); ok {
		q := early.(*chunkQueue)
		q.mu.Lock()
		if q.err != "" {
			q.mu.Unlock()
			_ = os.Remove(tmp.Name())
			res.Status = protocol.Failed
			res.Err = q.err
			return res
		}
		for _, fc := range q.items {
			deliverChunk(sink, fc)
		}
		q.mu.Unlock()
	}

	select {
	case err := <-sink.done:
		if err != nil {
			_ = os.Remove(tmp.Name())
			res.Status = protocol.Failed
			res.Err = err.Error()
			return res
		}
	case <-ctx.Done():
		_ = os.Remove(tmp.Name())
		res.Status = protocol.Failed
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.TermReason = protocol.TermTimeout
			res.Err = "等待数据超时"
		} else {
			res.TermReason = protocol.TermCancelled
			res.Err = "任务被撤销"
		}
		return res
	}

	if err := sink.tmp.Sync(); err != nil {
		_ = os.Remove(tmp.Name())
		res.Status = protocol.Failed
		res.Err = "落盘失败: " + err.Error()
		return res
	}
	if err := sink.tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		res.Status = protocol.Failed
		res.Err = err.Error()
		return res
	}
	bak, err := installFile(tmp.Name(), target)
	if err != nil {
		_ = os.Remove(tmp.Name())
		res.Status = protocol.Failed
		res.Err = err.Error()
		return res
	}
	res.Status = protocol.Done
	res.Summary = fmt.Sprintf("已写入 %s（%d 字节）", target, sink.size)
	if bak != "" {
		res.Summary += "，原文件备份在 " + filepath.Base(bak)
	}
	return res
}

func (a *Agent) runGet(ctx context.Context, spec protocol.JobSpec, res protocol.JobResult) protocol.JobResult {
	path, perr := a.validateFileOperation(spec, fileOpRead, spec.RemotePath)
	if perr != nil {
		res.Status = protocol.Failed
		res.Err = perr.Error()
		return res
	}
	// 优先走 HTTP 数据面：大文件不再占着 WS 控制通道。老 hub 没这个端点就回退分片。
	if n, ok := a.uploadGetHTTP(ctx, spec.JobID, path); ok {
		res.Status = protocol.Done
		res.Summary = fmt.Sprintf("已通过 HTTP 上传 %d 字节", n)
		return res
	}
	f, _, err := openCheckedRegular(path)
	if err != nil {
		res.Status = protocol.Failed
		res.Err = err.Error()
		return res
	}
	defer f.Close()

	buf := make([]byte, protocol.FileChunkBytes)
	var seq int64
	for {
		if ctx.Err() != nil {
			res.Status = protocol.Failed
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				res.TermReason = protocol.TermTimeout
				res.Err = "超时"
			} else {
				res.TermReason = protocol.TermCancelled
				res.Err = "取消"
			}
			return res
		}
		n, err := f.Read(buf)
		if n > 0 {
			seq++
			chunk := protocol.FileChunk{
				JobID: spec.JobID, Seq: seq, Dir: "out",
				Data: base64.StdEncoding.EncodeToString(buf[:n]),
			}
			if !a.send(protocol.TypeFileChunk, chunk) {
				res.Status = protocol.Failed
				res.Err = "hub 断线，传输中断"
				return res
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			res.Status = protocol.Failed
			res.Err = err.Error()
			return res
		}
	}
	a.send(protocol.TypeFileChunk, protocol.FileChunk{JobID: spec.JobID, Seq: seq + 1, Dir: "out", EOF: true})
	res.Status = protocol.Done
	res.Summary = fmt.Sprintf("已发出 %d 片", seq)
	return res
}

// onFileChunk 处理 hub 推来的文件分片。
func (a *Agent) onFileChunk(fc protocol.FileChunk) {
	v, ok := sinks.Load(fc.JobID)
	if !ok {
		q0, _ := pendingChunks.LoadOrStore(fc.JobID, &chunkQueue{at: time.Now()})
		q := q0.(*chunkQueue)
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.err != "" {
			return
		}
		if len(q.items) >= maxPendingChunks || q.bytes+int64(len(fc.Data)) > maxPendingBytes {
			note := fmt.Sprintf("%s（已缓存 %d 片 / %d 字节）", maxChunkFailuresNote, len(q.items), q.bytes)
			q.err = note
			q.items = nil
			q.bytes = 0
			a.log.Warn("分片缓存超限，任务将失败", "job", fc.JobID, "note", note)
			return
		}
		q.items = append(q.items, fc)
		q.bytes += int64(len(fc.Data))
		return
	}
	deliverChunk(v.(*fileSink), fc)
}

// sweepPendingChunks 回收超时没人认领的分片缓存。
func (a *Agent) sweepPendingChunks() {
	cutoff := time.Now().Add(-pendingQueueTTL)
	pendingChunks.Range(func(k, v any) bool {
		q := v.(*chunkQueue)
		q.mu.Lock()
		old := q.at.Before(cutoff)
		q.mu.Unlock()
		if old {
			pendingChunks.Delete(k)
		}
		return true
	})
}

// deliverChunk 把一片数据落到 sink。
func deliverChunk(sink *fileSink, fc protocol.FileChunk) {
	if sink.end.Load() {
		return // 已经有结论了，后面的分片直接丢，别写进半截文件
	}
	if fc.Err != "" {
		sink.finish(fmt.Errorf("%s", fc.Err))
		return
	}
	if fc.EOF {
		sink.finish(nil)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(fc.Data)
	if err != nil {
		sink.finish(fmt.Errorf("分片解码失败: %w", err))
		return
	}
	sink.mu.Lock()
	n, werr := sink.tmp.Write(raw)
	sink.size += int64(n)
	sink.mu.Unlock()
	if werr != nil {
		sink.finish(werr)
	}
}

// ---------------------------------------------------------------------------
// 小工具
// ---------------------------------------------------------------------------

func commandOutput(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func certSHA256(der []byte) (string, error) {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":"), nil
}

// fileSHA256Hex 计算本地文件的 SHA-256（小写十六进制）。
func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// uploadGetHTTP 把 `fs get` 的结果文件 PUT 到 hub 的 /v1/agent/blob/{id}。
// 返回 ok=false 表示这条路走不通（老 hub 没端点/网络失败），调用方回退 WS 分片。
// 只有 404/405/501 视为「hub 不支持」，不再换下一台；其它错误换下一台再试。
func (a *Agent) uploadGetHTTP(ctx context.Context, jobID, path string) (int64, bool) {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0, false
	}
	sum, serr := fileSHA256Hex(path)
	if serr != nil {
		return 0, false
	}
	for _, hub := range a.hubList() {
		base := strings.TrimRight(hub, "/")
		base = strings.Replace(base, "wss://", "https://", 1)
		base = strings.Replace(base, "ws://", "http://", 1)
		d, derr := a.dialer(a.fpFor(hub))
		if derr != nil {
			continue
		}
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: d.TLSClientConfig, Proxy: nil}}
		defer client.CloseIdleConnections()
		f, fi, oerr := openCheckedRegular(path)
		if oerr != nil {
			return 0, false
		}
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPut, base+"/v1/agent/blob/"+jobID, f)
		if rerr != nil {
			_ = f.Close()
			continue
		}
		req.ContentLength = fi.Size()
		req.Header.Set("Authorization", protocol.BearerPrefix+a.opt.Token)
		req.Header.Set("X-Farm-Node", a.opt.NodeID)
		req.Header.Set("X-Farm-Sha256", sum)
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, rerr := client.Do(req)
		_ = f.Close()
		if rerr != nil {
			a.log.Warn("HTTP 上传失败，换下一个 hub", "hub", hub, "err", rerr)
			continue
		}
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			return fi.Size(), true
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			return 0, false
		default:
			a.log.Warn("HTTP 上传被拒，回退分片", "hub", hub, "status", resp.StatusCode)
		}
	}
	return 0, false
}
