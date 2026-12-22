// Package cli 是本机侧的命令行：Agent、脚本和桌面端都通过它统一调用 farm。
// 所有命令都支持 --json，输出永远是可解析的，方便被程序调用。
package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/spengdada/farm/internal/kit"
	"github.com/spengdada/farm/internal/protocol"
)

// 配置还没写全时 LoadConfig 返回这两类错误；UI 首次接入要能在这时正常启动。
var (
	ErrNoHubEndpoint = errors.New("没有 hub 地址")
	ErrNoAdminToken  = errors.New("没有管理令牌")
)

// Config 是本机 CLI 连接 hub 的全部信息。
//
// Hub 和 Hubs 都能用：Hub 写逗号串、Hubs 写 YAML 列表，两者合并成一条有序地址表，
// 主 hub 在前。任何一条连不上就自动换下一条，所以 CLI 不会因为 hub 挂了而瞎。
type Config struct {
	Hub         string   `yaml:"hub"`
	Hubs        []string `yaml:"hubs,omitempty"`
	Token       string   `yaml:"token"`
	Fingerprint string   `yaml:"fingerprint,omitempty"`
	Insecure    bool     `yaml:"insecure,omitempty"`
}

// Endpoints 把 hub / hubs 揉成去重后的有序地址表，统一补 https:// 与去掉尾部斜杠。
func (c Config) Endpoints() []string {
	raw := make([]string, 0, len(c.Hubs)+1)
	raw = append(raw, strings.Split(c.Hub, ",")...)
	raw = append(raw, c.Hubs...)
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
			s = "https://" + s
		}
		s = strings.TrimRight(s, "/")
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// DefaultConfigPath 返回 ~/.farm/cli.yaml。
func DefaultConfigPath() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ".farm-cli.yaml"
	}
	return filepath.Join(h, ".farm", "cli.yaml")
}

// LoadConfig 依次从文件、环境变量取值，环境变量优先。
func LoadConfig(path string) (Config, error) {
	var c Config
	if path != "" {
		b, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := yaml.Unmarshal(b, &c); err != nil {
				return c, fmt.Errorf("解析 %s 失败: %w", path, err)
			}
		case !errors.Is(err, os.ErrNotExist):
			return c, err
		}
	}
	if v := os.Getenv("FARM_HUB"); v != "" {
		c.Hub = v
	}
	if v := os.Getenv("FARM_HUBS"); v != "" {
		c.Hubs = strings.Split(v, ",")
	}
	if v := os.Getenv("FARM_TOKEN"); v != "" {
		c.Token = v
	}
	if v := os.Getenv("FARM_FP"); v != "" {
		c.Fingerprint = v
	}
	if len(c.Endpoints()) == 0 {
		return c, fmt.Errorf("%w：写进 %s，或用 FARM_HUB 指定", ErrNoHubEndpoint, DefaultConfigPath())
	}
	if c.Token == "" {
		return c, fmt.Errorf("%w：写进 cli.yaml 的 token，或用 FARM_TOKEN 指定", ErrNoAdminToken)
	}
	return c, nil
}

// endpoint 是一个 hub 的地址与它专属的 http 客户端。
// 每个 hub 一张证书，指纹校验要按地址各配一份，不能共用 transport。
type endpoint struct {
	base string
	hc   *http.Client
}

// Client 是 hub 的 REST 客户端。它持有多条地址，按序切换：
// 只有「连不上」才换下一条，hub 已经回了话（哪怕是 500）就算这条路通，不切。
type Client struct {
	eps   []endpoint
	token string
	// wantFP 是配置里钉的指纹（已归一成小写无冒号），空表示没钉。
	wantFP string
	// active 记住上次成功的下标，下次先试它，避免每次都从挂掉的主 hub 开始等超时。
	active atomic.Int32
}

// NewClient 组装客户端。指纹非空时强制校验服务端证书，防中间人。
func NewClient(cfg Config) (*Client, error) {
	bases := cfg.Endpoints()
	if len(bases) == 0 {
		return nil, errors.New("没有可用的 hub 地址")
	}
	want := normalizeFP(cfg.Fingerprint)
	c := &Client{token: cfg.Token, wantFP: want}
	for _, base := range bases {
		if _, err := url.Parse(base); err != nil {
			return nil, fmt.Errorf("hub 地址不合法 %q: %w", base, err)
		}
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if want != "" {
			tlsCfg.InsecureSkipVerify = true // 只跳过链校验，身份由下面的指纹兜底
			tlsCfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("服务端没有给证书")
				}
				sum := sha256.Sum256(raw[0])
				got := hex.EncodeToString(sum[:])
				if got != want {
					return fmt.Errorf("证书指纹不匹配\n  期望 %s\n  实际 %s", want, got)
				}
				return nil
			}
		} else if cfg.Insecure || strings.HasPrefix(base, "http://") {
			tlsCfg.InsecureSkipVerify = true
		}
		c.eps = append(c.eps, endpoint{
			base: base,
			hc: &http.Client{
				Timeout: 0,
				Transport: &http.Transport{
					TLSClientConfig:     tlsCfg,
					MaxIdleConnsPerHost: 4,
					Proxy:               nil, // 显式关闭系统代理，内网流量不走 Clash
				},
			},
		})
	}
	return c, nil
}

// Endpoints 返回全部配置的 hub 地址，主 hub 在前。给 farm health 用。
func (c *Client) Endpoints() []string {
	out := make([]string, len(c.eps))
	for i, e := range c.eps {
		out[i] = e.base
	}
	return out
}

func normalizeFP(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "sha256:")
	s = strings.ReplaceAll(s, ":", "")
	return s
}

// bodyFactory 每次尝试都要重新造一个请求体：换 hub 意味着重发，同一个 io.Reader 读两遍是空的。
// 第二个返回值是长度，-1 表示未知（走 chunked）。
type bodyFactory func() (io.Reader, int64, error)

// send 按序尝试所有 hub，返回第一个真正通了话的响应。调用方负责关 Body。
//
// 换 hub 的唯一判据是「根本没拿到响应」。hub 返回 4xx/5xx 说明它在干活、路是通的，
// 这时候换机器只会把「密码错了」变成「连不上」，把真正的错误盖掉。
func (c *Client) send(ctx context.Context, method, path string, hdr map[string]string, mk bodyFactory) (*http.Response, error) {
	start := int(c.active.Load())
	var last error
	for i := 0; i < len(c.eps); i++ {
		idx := (start + i) % len(c.eps)
		ep := c.eps[idx]

		var rd io.Reader
		var n int64 = -1
		if mk != nil {
			r, l, err := mk()
			if err != nil {
				return nil, err
			}
			rd, n = r, l
		}

		req, err := http.NewRequestWithContext(ctx, method, ep.base+path, rd)
		if err != nil {
			closeBody(rd)
			return nil, err
		}
		if n >= 0 {
			// 显式长度：让 net/http 别退化成 chunked。
			req.ContentLength = n
		}
		req.Header.Set("Authorization", protocol.BearerPrefix+c.token)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}

		resp, err := ep.hc.Do(req)
		closeBody(rd)
		if err != nil {
			last = fmt.Errorf("%s: %w", ep.base, err)
			continue
		}
		c.active.Store(int32(idx))
		return resp, nil
	}
	return nil, fmt.Errorf("所有 hub 都不可达（%d 条地址）: %w", len(c.eps), last)
}

// closeBody 关掉请求体（上传时是打开的文件）。Do 返回时请求体已经读完，关在这里不会提前截断。
func closeBody(r io.Reader) {
	if cl, ok := r.(io.Closer); ok {
		_ = cl.Close()
	}
}

// HubProbe 是一台 hub 的自述。farm health 用它判断「谁活着、谁在册几台」。
type HubProbe struct {
	Hub       string `json:"hub"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Nodes     int    `json:"nodes_total,omitempty"`
	Online    int    `json:"nodes_online,omitempty"`
	// Stale 是「连着但心跳过期」的行数：看着 ONLINE，实际派不下去。
	// 单列出来，否则 hub 挂过一次之后每台的在线数会明显虚高。
	Stale int    `json:"nodes_stale,omitempty"`
	FP    string `json:"fp,omitempty"`
	// FPMatch 只有配了指纹才有意义；没配时恒为 true（没钉就没有不符）。
	FPMatch bool   `json:"fp_match"`
	Error   string `json:"error,omitempty"`
}

// Active 返回最近一次成功请求用的地址，没成功过就是第一条。
func (c *Client) Active() string {
	return c.eps[int(c.active.Load())%len(c.eps)].base
}

func (c *Client) find(base string) *endpoint {
	base = strings.TrimRight(base, "/")
	for i := range c.eps {
		if c.eps[i].base == base {
			return &c.eps[i]
		}
	}
	return nil
}

// raw 往指定 endpoint 发一个空体请求。和 send 的区别：它绝不换机器。
func (c *Client) raw(ctx context.Context, ep endpoint, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, ep.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", protocol.BearerPrefix+c.token)
	return ep.hc.Do(req)
}

// Probe 单独探一台 hub：活没活、多久回、在册几台、证书对不对。
// health 要的是「每台都算一遍」，所以这条路径故意不走 send 的切换逻辑。
func (c *Client) Probe(ctx context.Context, base string) HubProbe {
	out := HubProbe{Hub: strings.TrimRight(base, "/"), FPMatch: true}
	ep := c.find(base)
	if ep == nil {
		out.Error = "地址不在配置里"
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	t0 := time.Now()
	resp, err := c.raw(ctx, *ep, http.MethodGet, "/v1/healthz")
	if err != nil {
		out.Error = err.Error()
		return out
	}
	defer resp.Body.Close()
	out.LatencyMS = time.Since(t0).Milliseconds()
	out.OK = resp.StatusCode == http.StatusOK
	var hz struct {
		OK bool   `json:"ok"`
		FP string `json:"fp"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&hz)
	if !out.OK {
		out.Error = fmt.Sprintf("healthz 返回 %d", resp.StatusCode)
		return out
	}
	out.FP = hz.FP
	if c.wantFP != "" {
		out.FPMatch = normalizeFP(hz.FP) == c.wantFP
	}

	// 再拉一次节点表：有的 hub 起来了但配置没同步，在册 0 台，这种情况要看得见。
	nresp, err := c.raw(ctx, *ep, http.MethodGet, "/v1/nodes")
	if err != nil {
		out.Error = "节点表: " + err.Error()
		return out
	}
	defer nresp.Body.Close()
	var ns []protocol.NodeView
	if err := json.NewDecoder(io.LimitReader(nresp.Body, 8<<20)).Decode(&ns); err != nil {
		out.Error = "节点表解析: " + err.Error()
		return out
	}
	out.Nodes = len(ns)
	for _, n := range ns {
		if n.ConnStatus != protocol.Online {
			continue
		}
		if n.Stale {
			out.Stale++
			continue
		}
		out.Online++
	}
	return out
}

func (c *Client) nodesAt(ctx context.Context, ep endpoint) ([]protocol.NodeView, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	resp, err := c.raw(ctx, ep, http.MethodGet, "/v1/nodes")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("hub 返回 %d", resp.StatusCode)
	}
	var ns []protocol.NodeView
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&ns); err != nil {
		return nil, err
	}
	return ns, nil
}

// PinTo 把客户端钉在「这台节点在线」的那个 hub 上。
//
// 返回三个值：钉到的地址、找到没找到、以及「有没有 hub 真的回过节点表」。
// 最后一个值是用来区分两种「没找到」的：全舰队都不在线（该立刻报错，别去排队 600 秒）
// 和 hub 本身连不上（那是另一种错，交给正常路径去报）。
//
// 没有这一步，节点漂到备 hub 之后 `farm run --node node-a` 会把任务交给主 hub，
// 主 hub 眼里那台是离线的，于是一路排队到超时——多 hub 反而更难用。
func (c *Client) PinTo(ctx context.Context, nodeID string) (hub string, found, scanned bool) {
	start := int(c.active.Load())
	for i := 0; i < len(c.eps); i++ {
		idx := (start + i) % len(c.eps)
		ns, err := c.nodesAt(ctx, c.eps[idx])
		if err != nil {
			continue
		}
		scanned = true
		for _, n := range ns {
			// 必须排除 stale：hub 上「连着但心跳过期」的行看着是 ONLINE，实际派不下去。
			if n.NodeID == nodeID && n.ConnStatus == protocol.Online && !n.Stale {
				c.active.Store(int32(idx))
				return c.eps[idx].base, true, true
			}
		}
	}
	return "", false, scanned
}

// do 发请求并解 JSON。
func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var hdr map[string]string
	var raw []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		raw = b
		hdr = map[string]string{"Content-Type": "application/json"}
	}
	mk := bodyFactory(func() (io.Reader, int64, error) {
		if raw == nil {
			return nil, 0, nil
		}
		return bytes.NewReader(raw), int64(len(raw)), nil
	})
	resp, err := c.send(ctx, method, path, hdr, mk)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		var er protocol.ErrorResponse
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if json.Unmarshal(raw, &er) == nil && er.Error != "" {
			return fmt.Errorf("%s", er.Error)
		}
		return fmt.Errorf("hub 返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ListNodes 拉节点列表。
func (c *Client) ListNodes(ctx context.Context) ([]protocol.NodeView, error) {
	var v []protocol.NodeView
	err := c.do(ctx, http.MethodGet, "/v1/nodes", nil, &v)
	return v, err
}

// ListAllNodes 把每台 hub 的节点表合并成一张真视图。
//
// 多 hub 之后只看一台必然漏：节点漂在备 hub 上，主 hub 那边显示 STALE/离线。
// 合并规则：真在线压过假在线压过离线；同级比 last_seen，谁新听谁的。
// 全部 hub 都不可达才报错——只有一台挂了不该让 ls 变成瞎的。
func (c *Client) ListAllNodes(ctx context.Context) ([]protocol.NodeView, error) {
	type res struct {
		ns  []protocol.NodeView
		err error
	}
	ch := make(chan res, len(c.eps))
	for i := range c.eps {
		ep := c.eps[i]
		go func() {
			ns, err := c.nodesAt(ctx, ep)
			ch <- res{ns, err}
		}()
	}
	byID := map[string]protocol.NodeView{}
	reachable := false
	var lastErr error
	for range c.eps {
		r := <-ch
		if r.err != nil {
			lastErr = r.err
			continue
		}
		reachable = true
		for _, n := range r.ns {
			old, seen := byID[n.NodeID]
			if !seen || fresher(n, old) {
				byID[n.NodeID] = n
			}
		}
	}
	if !reachable {
		return nil, lastErr
	}
	out := make([]protocol.NodeView, 0, len(byID))
	for _, n := range byID {
		out = append(out, n)
	}
	return out, nil
}

// ListJobsAll 拉最近的任务（UI 旧入口，保留兼容）。
func (c *Client) ListJobsAll(ctx context.Context, node string) ([]protocol.JobView, error) {
	return c.listJobs(ctx, node, 500)
}

// ListJobsPage 按页码取任务。阶段一多 hub 下按 limit*page 各拉一份再合并切片；
// 阶段二收敛单 hub 后可以换成 SQL OFFSET，前端协议不变。
func (c *Client) ListJobsPage(ctx context.Context, node string, limit, page int) ([]protocol.JobView, int, bool, error) {
	return c.ListJobsPageStatus(ctx, node, "", limit, page)
}

// ListJobsPageStatus 是带状态过滤的分页版本；status 可为单个状态，也可用逗号分隔多个。
// UI 的任务页筛选走这里，不再只筛当前这一页。
func (c *Client) ListJobsPageStatus(ctx context.Context, node, status string, limit, page int) ([]protocol.JobView, int, bool, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if page < 1 {
		page = 1
	}
	js, total, err := c.ListJobsPageOffset(ctx, node, status, limit, (page-1)*limit)
	if err != nil {
		return nil, 0, false, err
	}
	return js, total, (page-1)*limit+len(js) < total, nil
}

// ListJobsPageOffset 走 hub 的 offset 分页；总数从 X-Total-Count 读。
// 单 hub 下就是一次请求，不再像旧实现那样先拉 500 条再切片。
func (c *Client) ListJobsPageOffset(ctx context.Context, node, status string, limit, offset int) ([]protocol.JobView, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	var lastErr error
	start := int(c.active.Load())
	for i := 0; i < len(c.eps); i++ {
		ep := c.eps[(start+i)%len(c.eps)]
		ctx1, cancel := context.WithTimeout(ctx, 8*time.Second)
		q := url.Values{}
		q.Set("limit", strconv.Itoa(limit))
		q.Set("offset", strconv.Itoa(offset))
		if node != "" {
			q.Set("node", node)
		}
		if status != "" {
			q.Set("status", status)
		}
		resp, err := c.raw(ctx1, ep, http.MethodGet, "/v1/jobs?"+q.Encode())
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		var js []protocol.JobView
		derr := json.NewDecoder(resp.Body).Decode(&js)
		total := -1
		if v := resp.Header.Get("X-Total-Count"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				total = n
			}
		}
		resp.Body.Close()
		cancel()
		if resp.StatusCode >= 300 || derr != nil {
			lastErr = fmt.Errorf("hub %s: HTTP %d", ep.base, resp.StatusCode)
			continue
		}
		if total < 0 {
			total = offset + len(js)
		}
		c.active.Store(int32((start + i) % len(c.eps)))
		return js, total, nil
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的 hub")
	}
	return nil, 0, lastErr
}

func (c *Client) GCJobs(ctx context.Context, req protocol.JobGCRequest) (protocol.JobGCResponse, error) {
	var total protocol.JobGCResponse
	var lastErr error
	reachable := false
	for i := range c.eps {
		ep := c.eps[i]
		ctx1, cancel := context.WithTimeout(ctx, 8*time.Second)
		body, _ := json.Marshal(req)
		httpReq, err := http.NewRequestWithContext(ctx1, http.MethodPost, ep.base+"/v1/jobs/gc", bytes.NewReader(body))
		if err == nil {
			httpReq.Header.Set("Authorization", protocol.BearerPrefix+c.token)
			httpReq.Header.Set("Content-Type", "application/json")
			var resp *http.Response
			resp, err = ep.hc.Do(httpReq)
			if err == nil {
				func() {
					defer resp.Body.Close()
					if resp.StatusCode >= 300 {
						b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
						err = fmt.Errorf("hub 返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
						return
					}
					var r protocol.JobGCResponse
					if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
						return
					}
					reachable = true
					total.Candidates += r.Candidates
					total.Deleted += r.Deleted
					total.DryRun = r.DryRun
				}()
			}
		}
		cancel()
		if err != nil {
			lastErr = err
		}
	}
	if !reachable {
		return total, lastErr
	}
	return total, nil
}

func (c *Client) listJobs(ctx context.Context, node string, limit int) ([]protocol.JobView, error) {
	return c.listJobsFiltered(ctx, node, "", limit)
}

// ListJobsFiltered 按节点/状态拉取；多 hub 下按 job_id 去重，再按创建时间倒序。
// HubMetrics 是 /v1/metrics 的响应，CLI 只做展示，不参与判定。
type HubMetrics struct {
	Hub         string           `json:"hub"`
	UptimeSec   int64            `json:"uptime_sec"`
	Goroutines  int              `json:"goroutines"`
	NodesTotal  int              `json:"nodes_total"`
	NodesOnline int              `json:"nodes_online"`
	Jobs        map[string]int64 `json:"jobs"`
	AuditRows   int64            `json:"audit_rows"`
	DBSizeBytes int64            `json:"db_size_bytes"`
	DiskFreeMB  int64            `json:"disk_free_mb"`
}

// AuditRow 是一条审计记录。
type AuditRow struct {
	ID     int64     `json:"id"`
	Caller string    `json:"caller"`
	NodeID string    `json:"node_id"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

type auditPage struct {
	Rows       []AuditRow `json:"rows"`
	NextBefore int64      `json:"next_before"`
}

// DispatchStatus 是全局任务分摊开关的状态。
type DispatchStatus struct {
	State   string `json:"state"`
	Queued  int    `json:"queued"`
	Running int    `json:"running"`
}

// DispatchStatus 读当前分摊状态。
func (c *Client) DispatchStatus(ctx context.Context) (DispatchStatus, error) {
	var st DispatchStatus
	err := c.do(ctx, http.MethodGet, "/v1/dispatch", nil, &st)
	return st, err
}

// SetDispatch 开/关任务分摊。off 会进入 draining，存量池任务跑完后才变 off。
func (c *Client) SetDispatch(ctx context.Context, action string) (DispatchStatus, error) {
	var st DispatchStatus
	err := c.do(ctx, http.MethodPost, "/v1/dispatch", map[string]string{"action": action}, &st)
	return st, err
}

// Metrics 读当前 hub 的运行指标。
func (c *Client) Metrics(ctx context.Context) (HubMetrics, error) {
	var out HubMetrics
	err := c.do(ctx, http.MethodGet, "/v1/metrics", nil, &out)
	return out, err
}

// Audit 分页读审计；before 为 0 表示第一页。
func (c *Client) Audit(ctx context.Context, node, action string, limit int, before int64) ([]AuditRow, int64, error) {
	return c.AuditFiltered(ctx, node, action, "", time.Time{}, time.Time{}, limit, before)
}

// AuditFiltered 在 Audit 基础上多 caller 与时间范围过滤；零值时间表示不限。
func (c *Client) AuditFiltered(ctx context.Context, node, action, caller string, since, until time.Time, limit int, before int64) ([]AuditRow, int64, error) {
	q := url.Values{}
	if node != "" {
		q.Set("node", node)
	}
	if action != "" {
		q.Set("action", action)
	}
	if caller != "" {
		q.Set("caller", caller)
	}
	if !since.IsZero() {
		q.Set("since", since.Format(time.RFC3339))
	}
	if !until.IsZero() {
		q.Set("until", until.Format(time.RFC3339))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	var out auditPage
	if err := c.do(ctx, http.MethodGet, "/v1/audit?"+q.Encode(), nil, &out); err != nil {
		return nil, 0, err
	}
	return out.Rows, out.NextBefore, nil
}

func (c *Client) ListJobsFiltered(ctx context.Context, node, status string, limit int) ([]protocol.JobView, error) {
	return c.listJobsFiltered(ctx, node, status, limit)
}

func (c *Client) listJobsFiltered(ctx context.Context, node, status string, limit int) ([]protocol.JobView, error) {
	type res struct {
		js  []protocol.JobView
		err error
	}
	ch := make(chan res, len(c.eps))
	for i := range c.eps {
		ep := c.eps[i]
		go func() {
			ctx1, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			q := url.Values{}
			q.Set("limit", strconv.Itoa(limit))
			if node != "" {
				q.Set("node", node)
			}
			if status != "" {
				q.Set("status", status)
			}
			resp, err := c.raw(ctx1, ep, http.MethodGet, "/v1/jobs?"+q.Encode())
			if err != nil {
				ch <- res{err: err}
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode >= 300 {
				ch <- res{err: fmt.Errorf("hub 返回 %d", resp.StatusCode)}
				return
			}
			var js []protocol.JobView
			if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&js); err != nil {
				ch <- res{err: err}
				return
			}
			ch <- res{js: js}
		}()
	}

	seen := map[string]bool{}
	var out []protocol.JobView
	reachable := false
	var lastErr error
	for range c.eps {
		r := <-ch
		if r.err != nil {
			lastErr = r.err
			continue
		}
		reachable = true
		for _, j := range r.js {
			if seen[j.JobID] {
				continue
			}
			seen[j.JobID] = true
			out = append(out, j)
		}
	}
	if !reachable {
		return nil, lastErr
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if status != "" {
		allowed := map[string]bool{}
		for _, part := range strings.Split(status, ",") {
			if part = strings.TrimSpace(part); part != "" {
				allowed[part] = true
			}
		}
		filtered := out[:0]
		for _, j := range out {
			if allowed[string(j.Status)] {
				filtered = append(filtered, j)
			}
		}
		out = filtered
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// fresher 判断 a 是否比 b 更能代表这台机器的真实状态。
func fresher(a, b protocol.NodeView) bool {
	rank := func(n protocol.NodeView) int {
		switch {
		case n.ConnStatus == protocol.Online && !n.Stale:
			return 2
		case n.ConnStatus == protocol.Online:
			return 1
		}
		return 0
	}
	if ra, rb := rank(a), rank(b); ra != rb {
		return ra > rb
	}
	return a.LastSeenAt.After(b.LastSeenAt)
}

// Drain 切换节点的调度开关（旧接口，等价于 drain / undrain）。
func (c *Client) Drain(ctx context.Context, id string, on bool) error {
	act := "undrain"
	if on {
		act = "drain"
	}
	return c.SetAdminState(ctx, id, act)
}

// SetAdminState 改管理意图：drain / undrain / disable / enable。
func (c *Client) SetAdminState(ctx context.Context, id, action string) error {
	switch action {
	case "drain", "undrain", "disable", "enable":
	default:
		return fmt.Errorf("未知的管理动作 %q", action)
	}
	return c.do(ctx, http.MethodPost, "/v1/nodes/"+url.PathEscape(id)+"/"+action, nil, nil)
}

// InspectJob 取任务全貌，含 lease 前缀与输出尾巴，给人判断 unknown 用。
func (c *Client) InspectJob(ctx context.Context, id string) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/inspect", nil, &out)
	return out, err
}

// ResolveJob 人工处置 unknown：done / failed / retry。
func (c *Client) ResolveJob(ctx context.Context, id, action, note string) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/resolve",
		map[string]string{"action": action, "note": note}, &out)
	return out, err
}

// RotateAdmin 轮换管理令牌，旧令牌立即失效。
func (c *Client) RotateAdmin(ctx context.Context) (string, error) {
	var out struct {
		Token string `json:"admin_token"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/admin/rotate", nil, &out); err != nil {
		return "", err
	}
	return out.Token, nil
}

// Submit 提交任务。
func (c *Client) Submit(ctx context.Context, req protocol.SubmitRequest) (protocol.SubmitResponse, error) {
	var r protocol.SubmitResponse
	err := c.do(ctx, http.MethodPost, "/v1/jobs", req, &r)
	return r, err
}

// GetJob 查任务。
func (c *Client) GetJob(ctx context.Context, id string) (protocol.JobView, error) {
	var v protocol.JobView
	err := c.do(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(id), nil, &v)
	return v, err
}

// GetJobAnywhere 在所有 hub 上找这条任务。
//
// 任务记录只存在「提交它的那台」hub 上（状态共享还没做），所以备 hub 接管之后
// `farm job <id>` 不能只问主 hub，否则刚跑过的任务会凭空「不存在」。
func (c *Client) GetJobAnywhere(ctx context.Context, id string) (protocol.JobView, error) {
	var last error
	start := int(c.active.Load())
	for i := 0; i < len(c.eps); i++ {
		idx := (start + i) % len(c.eps)
		ep := c.eps[idx]
		ctx1, cancel := context.WithTimeout(ctx, 15*time.Second)
		v, err := func() (protocol.JobView, error) {
			resp, err := c.raw(ctx1, ep, http.MethodGet, "/v1/jobs/"+url.PathEscape(id))
			if err != nil {
				return protocol.JobView{}, err
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				var er protocol.ErrorResponse
				if json.Unmarshal(b, &er) == nil && er.Error != "" {
					return protocol.JobView{}, fmt.Errorf("%s", er.Error)
				}
				return protocol.JobView{}, fmt.Errorf("hub 返回 %d", resp.StatusCode)
			}
			var v protocol.JobView
			return v, json.Unmarshal(b, &v)
		}()
		cancel()
		if err == nil {
			c.active.Store(int32(idx))
			return v, nil
		}
		last = err
	}
	return protocol.JobView{}, last
}

// Cancel 撤任务。
func (c *Client) Cancel(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/jobs/"+url.PathEscape(id)+"/cancel", nil, nil)
}

// Base 返回当前优先使用的 hub 地址（direct 直传时用它推算本机出口地址）。
func (c *Client) Base() string {
	if len(c.eps) == 0 {
		return ""
	}
	i := int(c.active.Load())
	if i < 0 || i >= len(c.eps) {
		i = 0
	}
	return c.eps[i].base
}

// WaitTerminal 轮询到任务终态。
func (c *Client) WaitTerminal(ctx context.Context, id string, limit time.Duration) (protocol.JobView, error) {
	deadline := time.Now().Add(limit)
	wait := 300 * time.Millisecond
	for {
		j, err := c.GetJob(ctx, id)
		if err != nil {
			return j, err
		}
		switch j.Status {
		case protocol.Done, protocol.Failed, protocol.Unknown:
			return j, nil
		}
		if time.Now().After(deadline) {
			return j, fmt.Errorf("等待超时，任务 %s 仍在 %s", id, j.Status)
		}
		select {
		case <-ctx.Done():
			return j, ctx.Err()
		case <-time.After(wait):
		}
		if wait < 2*time.Second {
			wait += 200 * time.Millisecond
		}
	}
}

// FetchLog 取回任务完整输出。
func (c *Client) FetchLog(ctx context.Context, id string) (string, error) {
	resp, err := c.send(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(id)+"/log", nil, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("取日志失败 %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return string(b), nil
}

// UploadBlob 把本地文件推给 hub，供 put 任务使用。
// 同时声明 SHA-256，hub 校验不通过会拒绝落定，避免把坏文件当成功。
func (c *Client) UploadBlob(ctx context.Context, jobID, localPath string, prog *transferProgress, rate int64) (int64, error) {
	sum, err := fileSHA256(localPath)
	if err != nil {
		return 0, err
	}
	mk := bodyFactory(func() (io.Reader, int64, error) {
		f, err := os.Open(localPath)
		if err != nil {
			return nil, 0, err
		}
		fi, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, 0, err
		}
		var rd io.Reader = f
		rd = wrapRateLimitReader(rd, rate)
		rd = wrapProgressReader(rd, prog)
		return rd, fi.Size(), nil
	})
	resp, err := c.send(ctx, http.MethodPost, "/v1/blob/"+url.PathEscape(jobID),
		map[string]string{
			"Content-Type":  "application/octet-stream",
			"X-Farm-Sha256": sum,
		}, mk)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return 0, fmt.Errorf("上传失败 %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var r struct {
		Bytes int64 `json:"bytes"`
	}
	_ = json.Unmarshal(b, &r)
	return r.Bytes, nil
}

// fileSHA256 计算本地文件的 SHA-256（小写十六进制）。
func fileSHA256(path string) (string, error) {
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

// DownloadBlob 把 hub 上的结果文件取回本地。
func (c *Client) DownloadBlob(ctx context.Context, jobID, localPath string, prog *transferProgress, rate int64) (int64, error) {
	resp, err := c.send(ctx, http.MethodGet, "/v1/blob/"+url.PathEscape(jobID), nil, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return 0, fmt.Errorf("下载失败 %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if dir := filepath.Dir(localPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, err
		}
	}
	f, err := os.Create(localPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	prog.setTotal(resp.ContentLength)
	rd := wrapRateLimitReader(wrapProgressReader(resp.Body, prog), rate)
	return io.Copy(f, rd)
}

// KitSpec 取一台机器的安装身份（/kit?bare=1）。
//
// hub 只回一层 JSON，不生成包；CLI 拿它配本机 kit-assets 拼包。
func (c *Client) KitSpec(ctx context.Context, id, osName string) (*kit.Spec, error) {
	q := url.Values{}
	q.Set("os", osName)
	q.Set("bare", "1")
	resp, err := c.send(ctx, http.MethodGet, "/v1/nodes/"+url.PathEscape(id)+"/kit?"+q.Encode(), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("取节点身份失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var er protocol.ErrorResponse
		if json.Unmarshal(raw, &er) == nil && er.Error != "" {
			return nil, fmt.Errorf("%s", er.Error)
		}
		return nil, fmt.Errorf("取节点身份失败: hub 返回 %d: %s",
			resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读节点身份失败: %w", err)
	}
	// 旧 hub 会无视 bare，直接回 zip/tar.gz。按内容而不是 Content-Type 判断：
	// 有的测试/反代会把 JSON 标成 text/plain，而压缩包第一个字节一定不是 '{'。
	body := bytes.TrimSpace(raw)
	if len(body) == 0 || body[0] != '{' {
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "非 JSON 内容"
		}
		return nil, fmt.Errorf("hub 返回 %s 而不是身份 JSON，可能还没升级 bare 接口", ct)
	}
	var s kit.Spec
	if err := json.Unmarshal(body, &s); err != nil {
		return nil, fmt.Errorf("解析节点身份 JSON 失败: %w", err)
	}
	if s.NodeID == "" {
		return nil, fmt.Errorf("hub 返回的身份 JSON 不完整：缺 node_id")
	}
	return &s, nil
}

// DownloadKit 让 hub 现场生成一台机器的安装包并写入 localPath。
func (c *Client) DownloadKit(ctx context.Context, id, osName, localPath string) (int64, error) {
	q := url.Values{}
	q.Set("os", osName)
	resp, err := c.send(ctx, http.MethodGet, "/v1/nodes/"+url.PathEscape(id)+"/kit?"+q.Encode(), nil, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return 0, fmt.Errorf("生成安装包失败 %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if dir := filepath.Dir(localPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, err
		}
	}
	f, err := os.Create(localPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(f, resp.Body)
}

// OpenKit 返回安装包的流，调用方负责 Close。给 UI 直接转发用，不落盘。
func (c *Client) OpenKit(ctx context.Context, id, osName string) (io.ReadCloser, error) {
	q := url.Values{}
	q.Set("os", osName)
	resp, err := c.send(ctx, http.MethodGet, "/v1/nodes/"+url.PathEscape(id)+"/kit?"+q.Encode(), nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("生成安装包失败 %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp.Body, nil
}

// NodePatch 是节点可变字段的局部更新。
type NodePatch struct {
	Alias            *string   `json:"alias,omitempty"`
	Pools            *[]string `json:"pools,omitempty"`
	AllowOverflow    *bool     `json:"allow_overflow,omitempty"`
	MaxSlots         *int      `json:"max_slots,omitempty"`
	Weight           *int      `json:"weight,omitempty"`
	DispatchStrength *string   `json:"dispatch_strength,omitempty"`
	Metered          *bool     `json:"metered,omitempty"`
	Dirs             *[]string `json:"allowed_dirs,omitempty"`
	Note             *string   `json:"note,omitempty"`
	VIP              *int      `json:"vip,omitempty"`
	RotateToken      bool      `json:"rotate_token,omitempty"`
}

// AddNode 在 hub 上登记一台新设备，返回令牌和现成的安装命令。
func (c *Client) AddNode(ctx context.Context, body map[string]any) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPost, "/v1/nodes", body, &out)
	return out, err
}

// PatchNode 改别名、池、槽位、计费标记。不改 id，也不用重装 agent。
func (c *Client) PatchNode(ctx context.Context, id string, p NodePatch) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPatch, "/v1/nodes/"+url.PathEscape(id), p, &out)
	return out, err
}

// DeleteNode 从配置里移除节点。
func (c *Client) DeleteNode(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/nodes/"+url.PathEscape(id), nil, nil)
}

// RenameNode 改硬 id，改完要在那台机器上重装 agent。
func (c *Client) RenameNode(ctx context.Context, id, newID string) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPost, "/v1/nodes/"+url.PathEscape(id)+"/rename",
		map[string]string{"new_id": newID}, &out)
	return out, err
}

// Reload 让 hub 从磁盘重读 nodes.yaml。
func (c *Client) Reload(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPost, "/v1/reload", nil, &out)
	return out, err
}
