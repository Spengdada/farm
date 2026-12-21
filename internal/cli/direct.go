package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spengdada/farm/internal/pathx"
	"github.com/spengdada/farm/internal/protocol"
)

// directServeTTL 是一次性传输服务的存活下限。实际 TTL 按文件大小放大：
// 3 MB/s 是现场 p2p 的保守速率，大文件不能 10 分钟就自我了断。
const directServeTTL = 10 * time.Minute

// directConnectGate 是「节点连上来了吗」的等待上限。auto 模式下超过这个时间还没有
// 任何一个请求打进来，就认定直连不可达，关掉监听让 curl 立刻失败，然后回退 hub。
const directConnectGate = 25 * time.Second

// serveTTL 按体积放大一次性服务的存活时间，最少 directServeTTL。
func serveTTL(size int64) time.Duration {
	// 1 MB ≈ 0.34 s（3 MB/s），再留 5 分钟余量；上限 6 小时。
	d := time.Duration(float64(size)/(3<<20)*float64(time.Second)) + directServeTTL
	if d > 6*time.Hour {
		d = 6 * time.Hour
	}
	return d
}

// withStartSignal 在第一个请求到达时通知调用方（用来判断直连是否真的建立）。
func withStartSignal(h http.Handler, started chan<- struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		h.ServeHTTP(w, r)
	})
}

// fsPutDirect 让目标节点直接从本机拉文件，字节不经过 hub。
//
// 走的是「本机起一次性 HTTP 服务 + 节点主动出站拉」：两个方向都是主动连接，
// 不需要任何一端有公网入站。实际链路取决于网络：同局域网可直接到达，
// 跨网时经组网中继转发。
func fsPutDirect(g globals, c *Client, node, local, remote, advertise string, timeout int) error {
	fi, err := os.Stat(local)
	if err != nil {
		return fmt.Errorf("本地文件不可读: %w", err)
	}
	if fi.IsDir() {
		return fmt.Errorf("direct 只支持单文件")
	}
	osName, dirs, err := nodeInfo(c, node)
	if err != nil {
		return err
	}
	// direct 落下的是 shell 命令，hub 对 fs 作业的 allowed_dirs 校验管不到这里，
	// 必须在 CLI 侧补一遍，否则 --direct 就成了「任意路径随便写」。
	if len(dirs) > 0 {
		if _, ok := pathx.AnyWithin(dirs, remote); !ok {
			return fmt.Errorf("节点 %s 的目录白名单不接受路径 %s（补目录：farm node set %s --dirs \"...\"）", node, remote, node)
		}
	}

	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return fmt.Errorf("本机起监听失败: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	host := advertise
	if host == "" {
		ip, derr := localOutboundIP(c.Base())
		if derr != nil {
			return fmt.Errorf("推算节点该访问的本机地址失败（可加 --advertise 指定）: %w", derr)
		}
		host = ip
	}
	hostPort := host
	if _, _, err := net.SplitHostPort(host); err != nil {
		hostPort = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
	}
	token := randHex(16)
	u := fmt.Sprintf("http://%s/d/%s/%s", hostPort, token, url.PathEscape(filepath.Base(local)))

	done := make(chan struct{}, 1)
	started := make(chan struct{}, 1)
	var gateTripped atomic.Bool
	srv := &http.Server{
		Handler:           withStartSignal(oneShotFileHandler(local, token, done), started),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	stopTimer := time.AfterFunc(serveTTL(fi.Size()), func() { _ = srv.Close() })
	defer stopTimer.Stop()
	defer func() { _ = srv.Close() }()

	// 连接门禁：节点迟迟不来拉，就当场关服务并回退，别干等 --timeout。
	go func() {
		select {
		case <-started:
		case <-time.After(directConnectGate):
			gateTripped.Store(true)
			_ = srv.Close()
		}
	}()

	ctx, cancel := g.ctx()
	defer cancel()
	// --timeout 是「作业」超时；直连的大文件还得按体积放大 curl 的 --max-time，
	// 否则 3 GB 的文件会在 600 秒被 curl 自己掐断，然后白白回退 hub。
	eff := timeout
	if need := int(fi.Size()/(2<<20)) + 180; need > eff {
		eff = need
	}
	cmd := remotePullCommand(osName, remote, u, eff)
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node,
		Kind:       protocol.KindShell,
		Cmd:        cmd,
		TimeoutSec: eff,
	})
	if err != nil {
		return fmt.Errorf("直连推文件失败：提交远端任务失败：%w", err)
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(eff)*time.Second+30*time.Second)
	if err != nil {
		return fmt.Errorf("直连推文件失败：等待节点任务 %s 结束超时/中断：%w（完整日志在节点上，任务号 %s）", resp.JobID, err, resp.JobID)
	}
	if j.Status != protocol.Done {
		if gateTripped.Load() {
			return directGateFailure("推文件", node, hostPort, &j)
		}
		return directJobFailure("推文件", node, j)
	}
	got, perr := strconv.ParseInt(lastIntLine(j.Summary), 10, 64)
	if perr != nil {
		return fmt.Errorf("节点没有回报落盘字节数，无法确认完整性: %q", j.Summary)
	}
	if got != fi.Size() {
		return fmt.Errorf("字节数对不上：本地 %d，远端 %d", fi.Size(), got)
	}
	if g.json {
		return emitJSON(map[string]any{
			"job_id": resp.JobID, "local": local, "remote": remote,
			"bytes": got, "via": "direct", "url": u,
		})
	}
	fmt.Printf("%s → %s:%s（%d 字节，direct 直传）\n", local, node, remote, got)
	return nil
}

// oneShotFileHandler 只认带正确令牌的那一条路径，服务成功一次就通知调用方收摊。
func oneShotFileHandler(path, token string, done chan<- struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "/d/" + token + "/"
		if !strings.HasPrefix(r.URL.Path, want) || r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(path)
		if err != nil {
			http.Error(w, "本地文件读不到", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			http.Error(w, "本地文件读不到", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		if r.Method == http.MethodGet {
			if _, err := io.Copy(w, f); err != nil {
				return
			}
		}
		select {
		case done <- struct{}{}:
		default:
		}
	})
}

// localOutboundIP 问操作系统「去这个 hub 地址走哪张网卡」，拿到本机在网格里的地址。
// 不会真的连上，UDP dial 只做路由选择。
func localOutboundIP(hubBase string) (string, error) {
	pu, err := url.Parse(hubBase)
	if err != nil {
		return "", err
	}
	host := pu.Hostname()
	port := pu.Port()
	if port == "" {
		port = "443"
	}
	conn, err := net.DialTimeout("udp", net.JoinHostPort(host, port), 3*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	la, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return "", fmt.Errorf("拿不到本机出口地址")
	}
	return la.IP.String(), nil
}

func remotePullCommand(osName, remote, u string, timeout int) string {
	if osName == "windows" {
		tmp := `$env:TEMP\farm-pull-` + randHex(4) + `.bin`
		return fmt.Sprintf(
			`curl.exe -fsS --max-time %d -o "%s" "%s"; if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }; Move-Item -LiteralPath "%s" -Destination "%s" -Force; (Get-Item -LiteralPath "%s").Length`,
			timeout, tmp, u, tmp, remote, remote)
	}
	tmp := "/tmp/farm-pull-" + randHex(4) + ".bin"
	q := shellQuote(tmp)
	r := shellQuote(remote)
	return fmt.Sprintf("curl -fsS --max-time %d -o %s %s && mv -f %s %s && stat -c %%s %s",
		timeout, q, shellQuote(u), q, r, r)
}

// fsGetDirect 让目标节点把文件直接推给本机，字节不经过 hub。
//
// 与 put 对称：本机起一次性「只收一次」的端点，节点主动 PUT 上来。
// 落盘先写 .farm.tmp.<token>，字节数核对通过才原子 rename 到目标路径。
func fsGetDirect(g globals, c *Client, node, remote, local, advertise string, timeout int) error {
	osName, dirs, err := nodeInfo(c, node)
	if err != nil {
		return err
	}
	// 读侧同样补 allowed_dirs：direct 走 shell，hub 的校验管不到。
	if len(dirs) > 0 {
		if _, ok := pathx.AnyWithin(dirs, remote); !ok {
			return fmt.Errorf("节点 %s 的目录白名单不接受路径 %s（补目录：farm node set %s --dirs \"...\"）", node, remote, node)
		}
	}

	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return fmt.Errorf("本机起监听失败: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	host := advertise
	if host == "" {
		ip, derr := localOutboundIP(c.Base())
		if derr != nil {
			return fmt.Errorf("推算节点该访问的本机地址失败（可加 --advertise 指定）: %w", derr)
		}
		host = ip
	}
	hostPort := host
	if _, _, err := net.SplitHostPort(host); err != nil {
		hostPort = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
	}
	token := randHex(16)
	u := fmt.Sprintf("http://%s/u/%s/%s", hostPort, token, url.PathEscape(filepath.Base(remote)))

	tmp := local + ".farm.tmp." + token
	done := make(chan struct{}, 1)
	started := make(chan struct{}, 1)
	var gateTripped atomic.Bool
	var got int64
	srv := &http.Server{
		Handler: withStartSignal(oneShotUploadHandler(tmp, token, done, &got), started),
		// 大文件上传要慢慢收，别让默认超时把连接掐了。
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      0,
	}
	go func() { _ = srv.Serve(ln) }()
	stopTimer := time.AfterFunc(6*time.Hour, func() { _ = srv.Close() })
	defer stopTimer.Stop()
	defer func() { _ = srv.Close() }()
	defer os.Remove(tmp)

	go func() {
		select {
		case <-started:
		case <-time.After(directConnectGate):
			gateTripped.Store(true)
			_ = srv.Close()
		}
	}()

	ctx, cancel := g.ctx()
	defer cancel()
	// 先问节点要体积，按同样口径放大超时（拿不到就按 --timeout 走）。
	eff := timeout
	if n := remoteFileSize(c, node, osName, remote); n > 0 {
		if need := int(n/(2<<20)) + 180; need > eff {
			eff = need
		}
	}
	cmd := remotePushCommand(osName, remote, u, eff)
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node,
		Kind:       protocol.KindShell,
		Cmd:        cmd,
		TimeoutSec: eff,
	})
	if err != nil {
		return fmt.Errorf("直连取文件失败：提交远端任务失败：%w", err)
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(eff)*time.Second+30*time.Second)
	if err != nil {
		return fmt.Errorf("直连取文件失败：等待节点任务 %s 结束超时/中断：%w（完整日志在节点上，任务号 %s）", resp.JobID, err, resp.JobID)
	}
	if j.Status != protocol.Done {
		if gateTripped.Load() {
			return directGateFailure("取文件", node, hostPort, &j)
		}
		return directJobFailure("取文件", node, j)
	}
	// 远端命令已经返回 200 并不代表本机读到了 handler 写下的 got；等它的完成信号，
	// 避免和上传 goroutine 抢着读 got（race），也确认落盘的临时文件存在。
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		return fmt.Errorf("直连取文件失败：节点任务完成但本机没有收到文件")
	}
	want, perr := strconv.ParseInt(lastIntLine(j.Summary), 10, 64)
	if perr != nil {
		return fmt.Errorf("节点没有回报字节数，无法确认完整性: %q", j.Summary)
	}
	if err := finalizeDirectDownload(tmp, local, got, want); err != nil {
		return err
	}
	if g.json {
		return emitJSON(map[string]any{
			"job_id": resp.JobID, "local": local, "remote": remote,
			"bytes": got, "via": "direct", "url": u,
		})
	}
	fmt.Printf("%s:%s → %s（%d 字节，direct 直传）\n", node, remote, local, got)
	return nil
}

// finalizeDirectDownload 在字节数核对通过后，把临时文件原子换到最终路径。
// 之前漏掉了 os.Rename：命令打印成功，文件却还叫 .farm.tmp.<token>。
func finalizeDirectDownload(tmp, local string, got, want int64) error {
	if got != want {
		return fmt.Errorf("字节数对不上：节点 %d，本机收到 %d", want, got)
	}
	if err := os.Rename(tmp, local); err != nil {
		return fmt.Errorf("直连取文件失败：写入 %s 失败: %w", local, err)
	}
	return nil
}

// oneShotUploadHandler 只认带正确令牌的那一条 PUT 路径，收满一次就收摊。
func oneShotUploadHandler(tmp, token string, done chan<- struct{}, got *int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "/u/" + token + "/"
		if !strings.HasPrefix(r.URL.Path, want) || r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		f, err := os.Create(tmp)
		if err != nil {
			http.Error(w, "本机写不了临时文件", http.StatusInternalServerError)
			return
		}
		n, cerr := io.Copy(f, r.Body)
		if e := f.Close(); cerr == nil {
			cerr = e
		}
		if cerr != nil {
			http.Error(w, "接收中断", http.StatusInternalServerError)
			return
		}
		*got = n
		select {
		case done <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	})
}

// remoteFileSize 问节点要一个文件的字节数，拿不到返回 -1（调用方按默认超时处理）。
func remoteFileSize(c *Client, node, osName, remote string) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var cmd string
	if osName == "windows" {
		cmd = fmt.Sprintf(`try { (Get-Item -LiteralPath "%s").Length } catch { exit 1 }`, remote)
	} else {
		cmd = "stat -c %s " + shellQuote(remote)
	}
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node, Kind: protocol.KindShell, Cmd: cmd, TimeoutSec: 15,
	})
	if err != nil {
		return -1
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, 20*time.Second)
	if err != nil || j.Status != protocol.Done {
		return -1
	}
	n, err := strconv.ParseInt(lastIntLine(j.Summary), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

func remotePushCommand(osName, remote, u string, timeout int) string {
	if osName == "windows" {
		return fmt.Sprintf(
			`curl.exe -fsS --max-time %d -T "%s" "%s"; if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }; (Get-Item -LiteralPath "%s").Length`,
			timeout, remote, u, remote)
	}
	r := shellQuote(remote)
	return fmt.Sprintf("curl -fsS --max-time %d -T %s %s && stat -c %%s %s",
		timeout, r, shellQuote(u), r)
}

func nodeInfo(c *Client, node string) (string, []string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ns, err := c.ListNodes(ctx)
	if err != nil {
		return "", nil, err
	}
	for _, n := range ns {
		if n.NodeID == node {
			return n.OS, n.AllowedDirs, nil
		}
	}
	return "", nil, fmt.Errorf("节点表里没有 %s", node)
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// lastIntLine 取输出里最后一行纯数字（节点用它将落盘字节数回传）。
func lastIntLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		if _, err := strconv.ParseInt(t, 10, 64); err == nil {
			return t
		}
		return ""
	}
	return ""
}

// directJobFailure 把远端 job 的完整失败信息交给使用者，而不是只说一句「直传失败」。
// 这样 NAT、防火墙、curl 超时、落盘失败等都能直接看到；日志过长时仍给完整日志路径。
func directJobFailure(action, node string, j protocol.JobView) error {
	reason := string(j.TermReason)
	if reason == "" {
		reason = "-"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "直连%s失败：节点 %s 的远端命令没有成功（job %s，状态 %s，exit=%d，原因 %s）。",
		action, node, j.JobID, j.Status, j.ExitCode, reason)
	if j.Summary != "" {
		b.WriteString("\n\n远端输出：\n")
		b.WriteString(truncate(j.Summary, ""))
	} else if j.LogPath != "" {
		b.WriteString("\n")
	}
	if j.LogPath != "" {
		fmt.Fprintf(&b, "\n[完整日志] %s\n", j.LogPath)
	}
	return &exitError{code: j.ExitCode, msg: b.String()}
}

// directGateFailure 是「直连没建立」的专门说明。最常见的原因就是两端无法打洞。
func directGateFailure(action, node, hostPort string, j *protocol.JobView) error {
	var b strings.Builder
	fmt.Fprintf(&b, "直连%s失败：节点 %s 在 %d 秒内没有连上本机的临时端点 %s。\n",
		action, node, int(directConnectGate.Seconds()), hostPort)
	b.WriteString("原因：这次 P2P/直连没有打通（无法打洞）。常见情况：两端 NAT 类型受限或对称 NAT、防火墙拦截本机临时端口、--advertise 指定的地址对端不可达。\n")
	b.WriteString("可尝试：加 --advertise <节点能访问到的本机地址>；检查两端防火墙；或加 --no-direct 走 hub 中转。")
	if j != nil && j.Summary != "" {
		b.WriteString("\n\n远端输出：\n")
		b.WriteString(truncate(j.Summary, ""))
	} else if j != nil && j.LogPath != "" {
		b.WriteString("\n")
	}
	if j != nil && j.LogPath != "" {
		fmt.Fprintf(&b, "\n[完整日志] %s\n", j.LogPath)
	}
	return &exitError{code: 1, msg: b.String()}
}
