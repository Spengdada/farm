package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spengdada/farm/internal/pathx"
	"github.com/spengdada/farm/internal/protocol"
)

// directServeTTL 是一次性传输服务的存活下限。实际 TTL 按文件大小放大：
// 3 MB/s 是现场 p2p 的保守速率，大文件不能 10 分钟就自我了断。
const directServeTTL = 10 * time.Minute

// directConnectGate 是「节点连上来了吗」的等待上限。auto 模式下超过这个时间还没有
// 任何一个请求打进来，就认定直连不可达，关掉监听让客户端立刻失败，然后回退 hub。
const directConnectGate = 25 * time.Second

// directTempTTL 是 CLI 侧直传临时文件的保留时间。比这更久的一定是崩溃/强杀遗留，
// 启动新的传输前顺手清掉；正在进行的传输文件 mtime 很新，不会被误删。
const directTempTTL = 24 * time.Hour

// directUploadState 是上传 handler 与等待协程之间共享的一次性结果。
type directUploadState struct {
	bytes  atomic.Int64
	sha256 atomic.Value // string，接收过程中算出的 SHA-256
	want   atomic.Value // string，发送端在 X-Farm-Sha256 里声明的摘要
}

func (s *directUploadState) hash() string {
	v, _ := s.sha256.Load().(string)
	return v
}

func (s *directUploadState) expected() string {
	v, _ := s.want.Load().(string)
	return v
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// directRecvLimit 返回接收端实际允许读取的最大字节数。有声明按声明值，
// 没有声明才退到硬上限；两者都不能超过协议层的 DirectMaxBytes。
func directRecvLimit(declared int64) int64 {
	if declared > 0 && declared <= protocol.DirectMaxBytes {
		return declared
	}
	return protocol.DirectMaxBytes
}

// cleanupStaleDirectTemps 删掉目标目录里超过 directTempTTL 的
// `<name>.farm.tmp.<token>` 残留。只按 mtime 判断，不碰新文件——并发传输安全。
func cleanupStaleDirectTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-directTempTTL)
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), ".farm.tmp.") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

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

// newEphemeralCert 为单次直连生成临时自签证书（ECDSA P-256），返回证书与
// SHA-256 指纹。指纹通过 hub 的可信控制链路（DirectSpec.TLSFingerprint）交给
// 节点钉死，避免明文 HTTP 泄露文件内容与一次性令牌。
func newEphemeralCert() (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "farm-direct"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, formatCertFP(sum[:]), nil
}

// directHostPort 推算节点该访问的本机地址与端口。
func directHostPort(c *Client, advertise string, port int) (string, error) {
	host := advertise
	if host == "" {
		ip, err := localOutboundIP(c.Base())
		if err != nil {
			return "", fmt.Errorf("推算节点该访问的本机地址失败（可加 --advertise 指定）: %w", err)
		}
		host = ip
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
	}
	return host, nil
}

// oneShotGate 实现 AVAILABLE(0) → IN_USE(1) → CONSUMED(2) 原子状态机：
// 并发请求只有一个能通过 CompareAndSwap 进入，其余直接失败；消费后不再可用。
type oneShotGate struct {
	state atomic.Int32
	once  sync.Once
	done  chan struct{}
}

func (g *oneShotGate) acquire() bool { return g.state.CompareAndSwap(0, 1) }

// finish 用 close 广播完成信号：收摊 goroutine 和等待校验的主协程都要能收到，
// 用单值发送会被其中一个先读走，另一个永远等不到（fs get --direct 曾因此必然超时）。
func (g *oneShotGate) finish() {
	g.state.Store(2)
	g.once.Do(func() {
		if g.done != nil {
			close(g.done)
		}
	})
}

// fsPutDirect 让目标节点直接从本机拉文件，字节不经过 hub。
//
// 本机起一次性 HTTPS 端点（临时自签证书 + 随机路径令牌），通过结构化 direct 任务
// 把 URL、证书指纹、摘要和远端路径交给节点；节点在本机做路径终审后直连拉取。
// 远端路径不进入任何 shell 命令字符串，节点也不需要 curl / PowerShell。
func fsPutDirect(g globals, c *Client, node, local, remote, advertise string, timeout int, rate int64) error {
	fi, err := os.Stat(local)
	if err != nil {
		return fmt.Errorf("本地文件不可读: %w", err)
	}
	if fi.IsDir() {
		return fmt.Errorf("direct 只支持单文件")
	}
	if fi.Size() > protocol.DirectMaxBytes {
		return fmt.Errorf("direct 单文件上限 %d 字节，当前文件 %d 字节", protocol.DirectMaxBytes, fi.Size())
	}
	prog := newTransferProgress("上传", fi.Size(), g.json)
	defer prog.finish()
	_, dirs, err := nodeInfo(c, node)
	if err != nil {
		return err
	}
	// CLI 侧预检只是体验优化；最终授权由 Agent 用同一份 allowed_dirs 再校验。
	// 空白名单明确表示禁止文件操作，不能解释为「允许任意目录」。
	if len(dirs) == 0 {
		return fmt.Errorf("节点 %s 未配置受管目录，禁止文件操作（补目录：farm node set %s --dirs \"...\"）", node, node)
	}
	if _, ok := pathx.AnyWithin(dirs, remote); !ok {
		return fmt.Errorf("节点 %s 的目录白名单不接受路径 %s（补目录：farm node set %s --dirs \"...\"）", node, remote, node)
	}
	sum, err := fileSHA256(local)
	if err != nil {
		return fmt.Errorf("计算本地文件摘要失败: %w", err)
	}
	cert, fp, err := newEphemeralCert()
	if err != nil {
		return fmt.Errorf("生成临时证书失败: %w", err)
	}
	rawLn, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return fmt.Errorf("本机起监听失败: %w", err)
	}
	port := rawLn.Addr().(*net.TCPAddr).Port
	hostPort, err := directHostPort(c, advertise, port)
	if err != nil {
		_ = rawLn.Close()
		return err
	}
	token := randHex(16)
	u := fmt.Sprintf("https://%s/d/%s/%s", hostPort, token, url.PathEscape(filepath.Base(local)))

	done := make(chan struct{}, 1)
	started := make(chan struct{}, 1)
	var gateTripped atomic.Bool
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	srv := &http.Server{
		Handler:           withStartSignal(oneShotFileHandler(local, token, done, prog, rate), started),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = srv.Serve(tlsLn) }()
	stopTimer := time.AfterFunc(serveTTL(fi.Size()), func() { _ = srv.Close() })
	defer stopTimer.Stop()
	defer func() { _ = srv.Close() }()
	stop := make(chan struct{})
	defer close(stop)
	// 请求处理完就关监听，不再接受新连接；调用方提前返回时也不会留下阻塞的 goroutine。
	go func() {
		select {
		case <-done:
		case <-stop:
		}
		_ = tlsLn.Close()
	}()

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
	// --timeout 是「作业」超时；大文件按体积放大，否则 3 GB 的文件会在 600 秒被掐断。
	eff := timeout
	if need := int(fi.Size()/(2<<20)) + 180; need > eff {
		eff = need
	}
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node,
		Kind:       protocol.KindDirect,
		RemotePath: remote,
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            u,
			TLSFingerprint: fp,
			SHA256:         sum,
			Size:           fi.Size(),
		},
		TimeoutSec: eff,
	})
	if err != nil {
		return fmt.Errorf("直连推文件失败：提交远端任务失败：%w", err)
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(eff)*time.Second+30*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			_ = cancelJobNow(c, resp.JobID)
			return fmt.Errorf("直连推文件已取消：已请求 hub 撤销任务 %s（%v）", resp.JobID, err)
		}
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
			"bytes": got, "via": "direct",
		})
	}
	fmt.Printf("%s → %s:%s（%d 字节，direct 直传）\n", local, node, remote, got)
	return nil
}

// oneShotFileHandler 只认带正确令牌的那一条路径，且只能成功消费一次。
func oneShotFileHandler(path, token string, done chan struct{}, prog *transferProgress, rate int64) http.Handler {
	gate := &oneShotGate{done: done}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "/d/" + token + "/"
		if !strings.HasPrefix(r.URL.Path, want) || r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		if !gate.acquire() {
			http.Error(w, "一次性传输端点已使用", http.StatusGone)
			return
		}
		defer gate.finish()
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
		if fi.Size() > protocol.DirectMaxBytes {
			http.Error(w, fmt.Sprintf("发送失败：文件超过大小上限 %d 字节", protocol.DirectMaxBytes), http.StatusRequestEntityTooLarge)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		if r.Method == http.MethodGet {
			// 只发 stat 时这么多字节：文件在传输中被追加也不会越过 Content-Length。
			src := wrapRateLimitReader(io.LimitReader(f, fi.Size()), rate)
			if _, err := io.Copy(wrapProgressWriter(w, prog), src); err != nil {
				return
			}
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

// fsGetDirect 让目标节点把文件直接推给本机，字节不经过 hub。
//
// 与 put 对称：本机起一次性 HTTPS「只收一次」端点，节点在本机校验路径后 PUT 上来。
// 落盘先写 .farm.tmp.<token>，字节数核对通过才原子 rename 到目标路径。
func fsGetDirect(g globals, c *Client, node, remote, local, advertise string, timeout int, rate int64) error {
	_, dirs, err := nodeInfo(c, node)
	if err != nil {
		return err
	}
	// 读侧同样明确空白名单 = 禁止；最终授权仍在 Agent。
	if len(dirs) == 0 {
		return fmt.Errorf("节点 %s 未配置受管目录，禁止文件操作（补目录：farm node set %s --dirs \"...\"）", node, node)
	}
	if _, ok := pathx.AnyWithin(dirs, remote); !ok {
		return fmt.Errorf("节点 %s 的目录白名单不接受路径 %s（补目录：farm node set %s --dirs \"...\"）", node, remote, node)
	}
	// 先问节点要体积（结构化 stat），按同样口径放大超时（拿不到就按 --timeout 走）。
	var wantSize int64
	eff := timeout
	if n := remoteFileSize(c, node, remote); n > 0 {
		wantSize = n
		if need := int(n/(2<<20)) + 180; need > eff {
			eff = need
		}
	}
	if wantSize > protocol.DirectMaxBytes {
		return fmt.Errorf("direct 单文件上限 %d 字节，远端文件 %d 字节", protocol.DirectMaxBytes, wantSize)
	}
	prog := newTransferProgress("下载", wantSize, g.json)
	defer prog.finish()
	if dir := filepath.Dir(local); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("建本地目标目录失败: %w", err)
		}
		cleanupStaleDirectTemps(dir)
	}

	cert, fp, err := newEphemeralCert()
	if err != nil {
		return fmt.Errorf("生成临时证书失败: %w", err)
	}
	rawLn, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return fmt.Errorf("本机起监听失败: %w", err)
	}
	port := rawLn.Addr().(*net.TCPAddr).Port
	hostPort, err := directHostPort(c, advertise, port)
	if err != nil {
		_ = rawLn.Close()
		return err
	}
	token := randHex(16)
	u := fmt.Sprintf("https://%s/u/%s/%s", hostPort, token, url.PathEscape(filepath.Base(remote)))

	tmp := local + ".farm.tmp." + token
	done := make(chan struct{}, 1)
	started := make(chan struct{}, 1)
	var gateTripped atomic.Bool
	out := &directUploadState{}
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	srv := &http.Server{
		Handler:           withStartSignal(oneShotUploadHandler(tmp, token, done, out, directRecvLimit(wantSize), prog, rate), started),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      0,
	}
	go func() { _ = srv.Serve(tlsLn) }()
	stopTimer := time.AfterFunc(6*time.Hour, func() { _ = srv.Close() })
	defer stopTimer.Stop()
	defer func() { _ = srv.Close() }()
	defer os.Remove(tmp)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-done:
		case <-stop:
		}
		_ = tlsLn.Close()
	}()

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
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node,
		Kind:       protocol.KindDirect,
		RemotePath: remote,
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectSend,
			URL:            u,
			TLSFingerprint: fp,
			Size:           wantSize,
		},
		TimeoutSec: eff,
	})
	if err != nil {
		return fmt.Errorf("直连取文件失败：提交远端任务失败：%w", err)
	}
	j, err := c.WaitTerminal(ctx, resp.JobID, time.Duration(eff)*time.Second+30*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			_ = cancelJobNow(c, resp.JobID)
			return fmt.Errorf("直连取文件已取消：已请求 hub 撤销任务 %s（%v）", resp.JobID, err)
		}
		return fmt.Errorf("直连取文件失败：等待节点任务 %s 结束超时/中断：%w（完整日志在节点上，任务号 %s）", resp.JobID, err, resp.JobID)
	}
	if j.Status != protocol.Done {
		if gateTripped.Load() {
			return directGateFailure("取文件", node, hostPort, &j)
		}
		return directJobFailure("取文件", node, j)
	}
	// 远端任务返回成功不代表本机 handler 已经写完；等完成信号再核对字节数。
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		return fmt.Errorf("直连取文件失败：节点任务完成但本机没有收到文件")
	}
	if out.expected() == "" {
		return fmt.Errorf("直连取文件失败：节点没有提供 SHA-256 校验值（agent 可能版本过旧），已拒绝落盘")
	}
	if gotHash := out.hash(); gotHash != out.expected() {
		return fmt.Errorf("直连取文件失败：SHA-256 校验不一致（期望 %s，实际 %s）", out.expected(), gotHash)
	}
	want, perr := strconv.ParseInt(lastIntLine(j.Summary), 10, 64)
	if perr != nil {
		return fmt.Errorf("节点没有回报字节数，无法确认完整性: %q", j.Summary)
	}
	got := out.bytes.Load()
	if err := finalizeDirectDownload(tmp, local, got, want); err != nil {
		return err
	}
	if g.json {
		return emitJSON(map[string]any{
			"job_id": resp.JobID, "local": local, "remote": remote,
			"bytes": got, "via": "direct",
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

// oneShotUploadHandler 只认带正确令牌的那一条 PUT 路径，且只能消费一次。
//
// 所有实际读到的字节都经过 LimitReader(max+1)：即便没有 Content-Length（chunked），
// 或者声明的长度是假的，超过 max 也会立即停止、删掉半截临时文件并返回 413。
// 写入过程中同步算 SHA-256，与发送端 X-Farm-Sha256 声明比对，失败返回 422。
func oneShotUploadHandler(tmp, token string, done chan struct{}, out *directUploadState, maxBytes int64, prog *transferProgress, rate int64) http.Handler {
	gate := &oneShotGate{done: done}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "/u/" + token + "/"
		if !strings.HasPrefix(r.URL.Path, want) || r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		if !gate.acquire() {
			http.Error(w, "一次性传输端点已使用", http.StatusGone)
			return
		}
		defer gate.finish()
		if maxBytes <= 0 {
			maxBytes = protocol.DirectMaxBytes
		}
		if r.ContentLength > maxBytes {
			http.Error(w, fmt.Sprintf("接收失败：文件超过大小上限 %d 字节", maxBytes), http.StatusRequestEntityTooLarge)
			return
		}
		expected := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(
			strings.TrimSpace(r.Header.Get("X-Farm-Sha256"))))
		if expected != "" && !isSHA256Hex(expected) {
			http.Error(w, "接收失败：X-Farm-Sha256 不是合法的 SHA-256", http.StatusBadRequest)
			return
		}
		f, err := os.Create(tmp)
		if err != nil {
			http.Error(w, "本机写不了临时文件", http.StatusInternalServerError)
			return
		}
		h := sha256.New()
		body := wrapRateLimitReader(wrapProgressReader(r.Body, prog), rate)
		n, cerr := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, maxBytes+1))
		gotHash := hex.EncodeToString(h.Sum(nil))
		if cerr == nil && n > maxBytes {
			cerr = fmt.Errorf("文件超过大小上限 %d 字节", maxBytes)
		}
		if cerr == nil && r.ContentLength >= 0 && n != r.ContentLength {
			cerr = fmt.Errorf("声明 %d 字节，实际读到 %d 字节", r.ContentLength, n)
		}
		if cerr == nil && expected != "" && gotHash != expected {
			_ = f.Close()
			_ = os.Remove(tmp)
			http.Error(w, fmt.Sprintf("SHA-256 校验失败：期望 %s，实际 %s", expected, gotHash), http.StatusUnprocessableEntity)
			return
		}
		if cerr != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			code := http.StatusInternalServerError
			if n > maxBytes {
				code = http.StatusRequestEntityTooLarge
			}
			http.Error(w, "接收失败："+cerr.Error(), code)
			return
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			http.Error(w, "落盘失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(tmp)
			http.Error(w, "落盘失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		out.bytes.Store(n)
		out.sha256.Store(gotHash)
		out.want.Store(expected)
		w.Header().Set("X-Farm-Sha256", gotHash)
		w.WriteHeader(http.StatusOK)
	})
}

// remoteFileSize 问节点要一个文件的字节数（结构化 direct stat），拿不到返回 -1。
// 不再拼接 PowerShell / stat 命令，路径只走 RemotePath 字段。
func remoteFileSize(c *Client, node, remote string) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	resp, err := c.Submit(ctx, protocol.SubmitRequest{
		TargetNode: node,
		Kind:       protocol.KindDirect,
		RemotePath: remote,
		Direct:     &protocol.DirectSpec{Op: protocol.DirectStat},
		TimeoutSec: 15,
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
// 这样 NAT、防火墙、超时、落盘失败等都能直接看到；日志过长时仍给完整日志路径。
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
