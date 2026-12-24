// Package agent 是跑在工位上的常驻进程。它只做四件事：
// 维持到 hub 的 wss 长连接、执行派下来的任务、把结果回传、断网时把结果落盘等对账。
package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/workspace"
)

// Options 是 agent 的全部外部输入，全部来自命令行或 svc 配置。
type Options struct {
	// Hub 形如 wss://hub.example.com:8710。可以写逗号串给多个 hub。
	Hub string
	// Hubs 是 hub 地址列表，主 hub 在前；与 Hub 二选一，Hubs 优先。
	// 运行期还会被 <WorkDir>/hubs.txt 覆盖：加一个 hub 不用重装 agent，改文件即可。
	Hubs   []string
	NodeID string
	Token  string
	// Fingerprint 是 hub 证书的 SHA-256（冒号分隔）。非空时强制校验。
	// 多个 hub 共用同一张证书时只写一个；各用各的证书时按地址顺序写逗号串。
	Fingerprint  string
	Fingerprints []string
	// WorkDir 存放 pending 结果与任务日志。
	WorkDir string
	// Insecure 跳过证书校验，仅用于本机联调。
	Insecure bool
	Version  string
}

// Agent 是常驻实例。
type Agent struct {
	opt   Options
	log   *slog.Logger
	specs protocol.Specs

	seq     atomic.Int64
	running sync.Map // jobID -> *runHandle
	conn    atomic.Pointer[connState]
	wsExec  *workspace.Executor
}

type connState struct {
	ws *protocol.WSConn
}

// New 准备 agent。
func New(opt Options, log *slog.Logger) (*Agent, error) {
	if opt.NodeID == "" || opt.Token == "" {
		return nil, errors.New("agent: NodeID / Token 均必填")
	}
	if hubs := splitList(opt.Hubs); len(hubs) > 0 {
		opt.Hubs = hubs
	} else {
		opt.Hubs = splitList([]string{opt.Hub})
	}
	if len(opt.Hubs) == 0 {
		return nil, errors.New("agent: 至少要一个 hub 地址")
	}
	if fps := splitList(opt.Fingerprints); len(fps) > 0 {
		opt.Fingerprints = fps
	} else {
		opt.Fingerprints = splitList([]string{opt.Fingerprint})
	}
	// 默认安全：正常模式必须钉死 hub 证书指纹，不因配置缺失自动降级。
	// 只有用户显式 --insecure 才进入调试模式。
	if opt.Insecure {
		opt.Fingerprints = nil
		if log != nil {
			log.Warn("⚠ 已启用 --insecure：跳过 hub 证书指纹校验，仅限本机联调；生产环境必须配置 --fp")
		}
	} else {
		if len(opt.Fingerprints) == 0 {
			return nil, errors.New("agent: 必须配置 hub 证书指纹（--fp <SHA-256>）；仅本机联调可显式加 --insecure")
		}
		for i, f := range opt.Fingerprints {
			canon, ok := canonicalFP(f)
			if !ok {
				return nil, fmt.Errorf("agent: 证书指纹格式非法 %q（需要 64 位十六进制 SHA-256）", f)
			}
			opt.Fingerprints[i] = canon
		}
	}
	if opt.WorkDir == "" {
		opt.WorkDir = "work"
	}
	for _, d := range []string{opt.WorkDir, filepath.Join(opt.WorkDir, "pending"), filepath.Join(opt.WorkDir, "logs")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, fmt.Errorf("agent: mkdir %s: %w", d, err)
		}
	}
	specs := collectSpecs()
	wsReg := workspace.NewRegistry(filepath.Join(opt.WorkDir, "workspaces.yaml"))
	return &Agent{
		opt:    opt,
		log:    log,
		specs:  specs,
		wsExec: &workspace.Executor{Registry: wsReg, NodeID: opt.NodeID},
	}, nil
}

// splitList 把「逗号串 + 列表」揉成去重的有序表，空白与空项丢掉。
func splitList(vals []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range vals {
		for _, part := range strings.Split(v, ",") {
			part = strings.TrimSpace(part)
			if part == "" || seen[part] {
				continue
			}
			seen[part] = true
			out = append(out, part)
		}
	}
	return out
}

// hubsFile 是运行期可改的 hub 地址表，一行一个，`#` 开头是注释。
// 放在 WorkDir 而不是 service 参数里：换 hub 不用重装、不用改 unit、不用重启。
const hubsFile = "hubs.txt"

// hubList 每次拨号前重读一遍地址表。文件不存在就退回命令行给的那份。
func (a *Agent) hubList() []string {
	b, err := os.ReadFile(filepath.Join(a.opt.WorkDir, hubsFile))
	if err != nil {
		return a.opt.Hubs
	}
	var lines []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return a.opt.Hubs
	}
	return splitList(lines)
}

// fpFor 取某个 hub 的证书指纹：指纹表与地址表按位置对齐；只给一个时全体共用。
func (a *Agent) fpFor(url string) string {
	if a.opt.Insecure || len(a.opt.Fingerprints) == 0 {
		return ""
	}
	if len(a.opt.Fingerprints) == 1 {
		return a.opt.Fingerprints[0]
	}
	for i, h := range a.opt.Hubs {
		if strings.EqualFold(strings.TrimRight(h, "/"), strings.TrimRight(url, "/")) && i < len(a.opt.Fingerprints) {
			return a.opt.Fingerprints[i]
		}
	}
	return a.opt.Fingerprints[0]
}

func collectSpecs() protocol.Specs {
	s := protocol.Specs{OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: hostname()}
	if info, err := cpu.Info(); err == nil && len(info) > 0 {
		s.CPUModel = strings.TrimSpace(info[0].ModelName)
	}
	if n, err := cpu.Counts(true); err == nil {
		s.CPUCores = n
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		s.RAMTotalM = int64(vm.Total / (1 << 20))
	}
	s.Runtimes = detectRuntimes()
	return s
}

func hostname() string {
	if h, err := host.Info(); err == nil && h.Hostname != "" {
		return h.Hostname
	}
	h, _ := os.Hostname()
	return h
}

// detectRuntimes 探测常见运行时版本，供 V2 的 need 标签过滤使用。
func detectRuntimes() map[string]string {
	out := map[string]string{}
	if v, err := commandOutput("java", "-version"); err == nil {
		out["jdk"] = firstVersion(v)
	}
	if v, err := commandOutput("go", "version"); err == nil {
		out["go"] = firstVersion(v)
	}
	if v, err := commandOutput("node", "--version"); err == nil {
		out["node"] = strings.TrimPrefix(strings.TrimSpace(v), "v")
	}
	return out
}

func firstVersion(s string) string {
	for _, f := range strings.Fields(s) {
		f = strings.Trim(f, `",`)
		if f != "" && f[0] >= '0' && f[0] <= '9' {
			return f
		}
	}
	return ""
}

// Run 是常驻主循环：按地址表轮着连，全都连不上才退避。
//
// 一台 hub 挂了不该让 agent 傻等 30 秒——表里还有别的地址就立刻换过去。
// 只有「绕一圈一个都没连上」才睡，睡醒重读 hubs.txt 从头再来。
func (a *Agent) Run(ctx context.Context) error {
	const maxBackoff = 30 * time.Second
	backoff := time.Second
	hubs := a.hubList()
	idx, fails := 0, 0
	a.log.Info("hub 地址表", "count", len(hubs), "hubs", strings.Join(hubs, " "))

	for {
		// 每一轮都重读地址表：改 hubs.txt 立刻生效，不用等绕完一圈失败、更不用重装 agent。
		hubs = a.hubList()
		if ctx.Err() != nil {
			return nil
		}
		if len(hubs) == 0 {
			return errors.New("agent: 没有任何 hub 地址")
		}
		if fails >= len(hubs) {
			// 一圈都没连上：睡一觉，重读配置后从头再来。
			wait := jitteredBackoff(backoff)
			a.log.Warn("所有 hub 都连不上，退避后再试", "backoff", wait)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			}
			if backoff *= 2; backoff > maxBackoff {
				backoff = maxBackoff
			}
			fails, idx = 0, 0
			continue
		}

		url := hubs[idx%len(hubs)]
		start := time.Now()
		connected, err := a.session(ctx, url)
		if ctx.Err() != nil {
			return nil
		}
		idx++

		if connected {
			fails, backoff = 0, time.Second
			a.log.Warn("与 hub 断开", "hub", url, "err", err,
				"held", time.Since(start).Round(time.Second).String())
			// 刚连上就掉 = 对面多半在重启，别热循环扇它。
			if time.Since(start) < 3*time.Second {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(jitteredBackoff(time.Second)):
				}
			}
			continue
		}
		fails++
		a.log.Warn("hub 连不上，换下一个", "hub", url, "err", err,
			"tried", fails, "of", len(hubs))
	}
}

// jitteredBackoff 给指数退避加 ±25% 的随机抖动，避免一批 agent
// 在 hub 重启后同一秒整齐重连（惊群），也避免固定频率无限重试。
func jitteredBackoff(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	quarter := d / 4
	if quarter <= 0 {
		return d
	}
	return d - quarter + time.Duration(rand.Int64N(int64(2*quarter)+1))
}

func (a *Agent) dialer(fp string) (websocket.Dialer, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if a.opt.Insecure {
		tlsCfg.InsecureSkipVerify = true
	} else {
		want, ok := canonicalFP(fp)
		if !ok {
			return websocket.Dialer{}, errors.New("agent: 缺少合法的 hub 证书指纹，拒绝建立连接（调试请显式加 --insecure）")
		}
		tlsCfg.InsecureSkipVerify = true // 只跳过链校验，身份由下面的指纹钉死
		tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("agent: 服务端未提供证书")
			}
			got, err := certSHA256(rawCerts[0])
			if err != nil {
				return err
			}
			if got != want {
				return fmt.Errorf("agent: 证书指纹不符\n  期望 %s\n  实际 %s", want, got)
			}
			return nil
		}
	}
	dial := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 10 * time.Second,
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     10 * time.Second,
			Interval: 5 * time.Second,
			Count:    3,
		},
	}
	return websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		TLSClientConfig:  tlsCfg,
		Proxy:            nil, // 绝不走系统代理：本机开着 Clash 时会劫持，直接绕开
		NetDialContext:   dial.DialContext,
	}, nil
}

// session 是一次完整连接的生命周期。connected 表示握手成功过——
// 这个区分是整个切换逻辑的支点：没连上是「换下一台」，连上又断是「上一台挂了」。
func (a *Agent) session(ctx context.Context, hub string) (connected bool, err error) {
	d, err := a.dialer(a.fpFor(hub))
	if err != nil {
		return false, err
	}
	url := hubWSURL(hub)
	header := map[string][]string{"Authorization": {protocol.BearerPrefix + a.opt.Token}}
	raw, resp, err := d.DialContext(ctx, url, header)
	if err != nil {
		if resp != nil {
			return false, fmt.Errorf("agent: 握手失败 HTTP %d: %w", resp.StatusCode, err)
		}
		return false, fmt.Errorf("agent: 拨号失败: %w", err)
	}
	// 保活（ping/pong 续期读超时）在 WSConn 内部装好，这里不要覆盖 handler。
	ws := protocol.NewWSConn(raw)

	pending := a.pendingCount()
	hello := protocol.Hello{
		NodeID:          a.opt.NodeID,
		Boot:            bootTime(),
		Specs:           a.specs,
		Pending:         pending,
		Running:         a.runningIDs(),
		Version:         a.opt.Version,
		ProtocolVersion: agentProtocolVersion,
		Capabilities:    agentCaps(),
		Workspaces:      a.workspaceSummaries(),
	}
	env, err := protocol.NewEnvelope(protocol.TypeHello, hello)
	if err != nil {
		ws.Close()
		return false, err
	}
	if err := ws.Write(env); err != nil {
		ws.Close()
		return false, err
	}

	// 等 welcome，30 秒不来就重连。
	first, err := ws.Read(30 * time.Second)
	if err != nil || first.Type != protocol.TypeWelcome {
		ws.Close()
		if err == nil {
			err = fmt.Errorf("agent: 期望 welcome，收到 %s", first.Type)
		}
		return false, err
	}
	var welcome protocol.Welcome
	_ = first.Decode(&welcome)

	a.conn.Store(&connState{ws: ws})
	defer a.conn.Store(nil)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// 切 WiFi 后旧 TCP 可能既不 RST 也不报错，只能等 90 秒读超时。
	// 网卡集合一变就主动关连接，重连循环会立刻接上。
	go a.watchNetwork(ctx, func() { _ = ws.Close() })

	a.log.Info("已连上 hub", "hub", hub, "node", a.opt.NodeID, "pending", pending, "running", len(hello.Running))

	go a.heartbeatLoop(ctx, hello.Workspaces)
	go a.flushPending(ctx)
	// 分片缓存只在 hub 派发后的几毫秒窗口里有内容，超时没人认领就回收。
	go a.pendingChunkSweeper(ctx)

	// hub 要求撤销的任务
	for _, id := range welcome.Cancel {
		if h, ok := a.running.Load(id); ok {
			h.(*runHandle).cancel()
		}
	}

	for {
		e, err := ws.Read(protocol.ReadTimeout)
		if err != nil {
			cancel()
			ws.Close()
			return true, err
		}
		a.onMessage(ctx, e)
	}
}

func (a *Agent) onMessage(ctx context.Context, e *protocol.Envelope) {
	switch e.Type {
	case protocol.TypeJob:
		var spec protocol.JobSpec
		if err := e.Decode(&spec); err != nil {
			a.log.Warn("任务解析失败", "err", err)
			return
		}
		go a.execJob(ctx, spec)
	case protocol.TypeCancel:
		var c protocol.Cancel
		if err := e.Decode(&c); err != nil {
			return
		}
		if h, ok := a.running.Load(c.JobID); ok {
			h.(*runHandle).cancel()
		}
	case protocol.TypeAck:
		var ack protocol.Ack
		if err := e.Decode(&ack); err != nil {
			return
		}
		a.dropPending(ack.JobID, ack.Attempt)
	case protocol.TypeFileChunk:
		var fc protocol.FileChunk
		if err := e.Decode(&fc); err != nil {
			return
		}
		a.onFileChunk(fc)
	case protocol.TypeWorkspaceReq:
		var req protocol.WorkspaceRequest
		if err := e.Decode(&req); err != nil {
			a.log.Warn("工作区请求解析失败", "err", err)
			return
		}
		go a.handleWorkspaceReq(ctx, req)
	default:
		// 未知类型忽略，保持前向兼容。
	}
}

// heartbeatLoop 每 15 秒上报一次动态指标；检测到 workspaces.yaml 变更时顺带热同步给 hub。
func (a *Agent) heartbeatLoop(ctx context.Context, initialWorkspaces []protocol.WorkspaceSummary) {
	lastWS, _ := json.Marshal(initialWorkspaces)
	tk := time.NewTicker(15 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			cs := a.conn.Load()
			if cs == nil {
				continue
			}
			hb := protocol.Heartbeat{
				NodeID:  a.opt.NodeID,
				Metrics: collectMetrics(),
				Running: a.runningIDs(),
			}
			if curWS := a.workspaceSummaries(); a.wsExec != nil && a.wsExec.Registry != nil {
				if curBytes, err := json.Marshal(curWS); err == nil && string(curBytes) != string(lastWS) {
					hb.Workspaces = curWS
					hb.WorkspacesSynced = true
					lastWS = curBytes
				}
			}
			env, err := protocol.NewEnvelope(protocol.TypeHeartbeat, hb)
			if err != nil {
				continue
			}
			if err := cs.ws.Write(env); err != nil {
				return
			}
		}
	}
}

func collectMetrics() protocol.Metrics {
	var m protocol.Metrics
	if p, err := cpu.Percent(0, false); err == nil && len(p) > 0 {
		m.CPUPct = p[0]
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		m.RAMAvailM = int64(vm.Available / (1 << 20))
	}
	if du, err := disk.Usage(workDisk()); err == nil {
		m.DiskAvailM = int64(du.Free / (1 << 20))
	}
	return m
}

func workDisk() string {
	if runtime.GOOS == "windows" {
		return "C:"
	}
	return "/"
}

func bootTime() time.Time {
	if h, err := host.Info(); err == nil && h.BootTime > 0 {
		return time.Unix(int64(h.BootTime), 0)
	}
	return time.Time{}
}

func (a *Agent) runningIDs() []string {
	var ids []string
	a.running.Range(func(k, _ any) bool {
		ids = append(ids, k.(string))
		return true
	})
	return ids
}

// send 向当前连接发一帧。连接不存在时返回 false，调用方据此落盘。
func (a *Agent) send(t protocol.MsgType, payload any) bool {
	cs := a.conn.Load()
	if cs == nil {
		return false
	}
	env, err := protocol.NewEnvelope(t, payload)
	if err != nil {
		return false
	}
	return cs.ws.Write(env) == nil
}

func (a *Agent) nextSeq() int64 { return a.seq.Add(1) }

// canonicalFP 把 SHA-256 指纹归一成 "AA:BB:..." 形式；格式非法返回 false。
// 接受带冒号/不带冒号、大小写、sha256: 前缀。
func canonicalFP(s string) (string, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.TrimPrefix(s, "sha256:")
	s = strings.NewReplacer(":", "", " ", "").Replace(s)
	if len(s) != 64 {
		return "", false
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return "", false
	}
	parts := make([]string, len(b))
	for i, v := range b {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{v}))
	}
	return strings.Join(parts, ":"), true
}

func parseInt(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// ---------------------------------------------------------------------------
// pending 结果落盘
// ---------------------------------------------------------------------------

type pendingFile struct {
	Result protocol.JobResult `json:"result"`
}

func (a *Agent) pendingPath(jobID string) string {
	return filepath.Join(a.opt.WorkDir, "pending", jobID+".json")
}

// spoolResult 在断网时把结果写盘，重连后自动补交。
func (a *Agent) spoolResult(r protocol.JobResult) {
	b, err := json.MarshalIndent(pendingFile{Result: r}, "", "  ")
	if err != nil {
		a.log.Error("结果序列化失败", "job", r.JobID, "err", err)
		return
	}
	tmp := a.pendingPath(r.JobID) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		a.log.Error("结果落盘失败", "job", r.JobID, "err", err)
		return
	}
	// 原子替换，避免断电留下半个文件。
	if err := os.Rename(tmp, a.pendingPath(r.JobID)); err != nil {
		a.log.Error("结果落盘重命名失败", "job", r.JobID, "err", err)
	}
}

func (a *Agent) dropPending(jobID string, _ int) {
	if err := os.Remove(a.pendingPath(jobID)); err != nil && !os.IsNotExist(err) {
		a.log.Warn("删除 pending 失败", "job", jobID, "err", err)
	}
}

func (a *Agent) pendingCount() int {
	ents, err := os.ReadDir(filepath.Join(a.opt.WorkDir, "pending"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n
}

// flushPending 重连后把所有离线结果补交，等 hub 回 ack 再删。
func (a *Agent) flushPending(ctx context.Context) {
	dir := filepath.Join(a.opt.WorkDir, "pending")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var pf pendingFile
		if err := json.Unmarshal(b, &pf); err != nil {
			a.log.Warn("pending 文件损坏，移走", "file", e.Name(), "err", err)
			_ = os.Rename(filepath.Join(dir, e.Name()), filepath.Join(dir, e.Name()+".bad"))
			continue
		}
		if !a.send(protocol.TypeResult, pf.Result) {
			return
		}
		a.log.Info("补交离线结果", "job", pf.Result.JobID, "status", pf.Result.Status)
	}
	_ = ctx
}

// agentProtocolVersion 是 agent 侧实现的线协议版本，随 hello 上报。
// 0.1.2 及更早的 agent 不带这个字段（=0），hub 据此判断是否支持新能力。
const agentProtocolVersion = 2

// agentCaps 是本版本具备的能力，hub 派发前会对照。
func agentCaps() []string {
	return []string{protocol.CapShell, protocol.CapFS, protocol.CapCancel, protocol.CapCwd, protocol.CapDirect, protocol.CapWorkspace}
}

func (a *Agent) workspaceSummaries() []protocol.WorkspaceSummary {
	if a.wsExec == nil || a.wsExec.Registry == nil {
		return nil
	}
	return a.wsExec.Registry.Summaries(a.opt.NodeID)
}

func (a *Agent) handleWorkspaceReq(ctx context.Context, req protocol.WorkspaceRequest) {
	if a.wsExec == nil {
		a.send(protocol.TypeWorkspaceResp, protocol.WorkspaceResponse{
			RequestID: req.RequestID,
			OK:        false,
			ErrorCode: "unsupported",
			Error:     "agent 未启用工作区模块",
		})
		return
	}
	resp := a.wsExec.Execute(ctx, req)
	a.send(protocol.TypeWorkspaceResp, resp)
}

func (a *Agent) pendingChunkSweeper(ctx context.Context) {
	tk := time.NewTicker(30 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			a.sweepPendingChunks()
		}
	}
}

// hubWSURL 把 https:// / http:// 归一成 wss:// / ws://，再拼上 agent 端点。
// 运维写配置时习惯写 https，不该因此连不上。
func hubWSURL(hub string) string {
	u := strings.TrimRight(strings.TrimSpace(hub), "/")
	switch {
	case strings.HasPrefix(u, "https://"):
		u = "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		u = "ws://" + strings.TrimPrefix(u, "http://")
	case !strings.HasPrefix(u, "wss://") && !strings.HasPrefix(u, "ws://"):
		u = "wss://" + u
	}
	return u + "/v1/agent/ws"
}
