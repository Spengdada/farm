package hub

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spengdada/farm/internal/mcpserver"
	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
	"github.com/spengdada/farm/internal/secure"
	"github.com/spengdada/farm/internal/storage"
)

// Server 是 hub 的全部状态。
type Server struct {
	cfg   atomic.Pointer[Config]
	store *storage.Store
	log   *slog.Logger
	cert  tls.Certificate
	fp    string

	mu     sync.RWMutex
	agents map[string]*agentConn

	// dispatchLocks 保证同一节点的派发串行，避免重复 claim。
	// 槽位是不是空，由库里的 ClaimNext 判定，不看内存计数。
	dmu   sync.Mutex
	dlock map[string]*sync.Mutex

	httpSrv *http.Server

	// blob 是 CLI 与 agent 之间的文件中转，V1 全部走 hub 代理。
	blob *blobStore

	// started 是进程启动时间，/v1/metrics 的 uptime 用它算。
	started time.Time

	// lastAuditPrune 记录上次清理审计的 unix 秒，避免每分钟都扫一遍库。
	lastAuditPrune atomic.Int64

	// outRedactors 保存每条任务未完成的最后一行（以及私钥块状态）。
	// 输出分片可能把 token 切成两半，不能每个分片独立正则替换。
	outMu        sync.Mutex
	outRedactors map[string]*redact.Stream

	// authLimit 对运维密码的在线猜测按来源 IP 限速。
	authLimit *authLimiter

	// live 是心跳的内存态：15s 一次的心跳不每次都写库，读视图时用这里的 seen/指标。
	liveMu sync.Mutex
	live   map[string]*agentLiveness

	// wsMu 保护工作区 RPC 挂起表、单节点并发限制和 Hello 同步的工作区摘要缓存。
	wsMu      sync.Mutex
	wsPending map[string]chan protocol.WorkspaceResponse
	wsCache   map[string][]protocol.WorkspaceSummary
	wsNodeSem map[string]chan struct{}

	// mcpGW 是正在运行的 MCP Gateway 指针，供热切换「Gemini 省确认模式」注解。
	mcpGW atomic.Pointer[mcpserver.Gateway]
}

// New 组装 hub。
func New(cfg *Config, store *storage.Store, log *slog.Logger) (*Server, error) {
	hosts := []string{"localhost", "127.0.0.1"}
	if h, _, err := net.SplitHostPort(cfg.Listen); err == nil && h != "" && h != "0.0.0.0" {
		hosts = append(hosts, h)
	}
	cert, fp, err := EnsureCert(cfg.TLS.Cert, cfg.TLS.Key, hosts)
	if err != nil {
		return nil, err
	}
	blob, err := newBlobStore(filepath.Join(cfg.StateDir, "blobs"), cfg.Limits.BlobsMaxMB)
	if err != nil {
		return nil, err
	}
	s := &Server{
		store:        store,
		log:          log,
		cert:         cert,
		fp:           fp,
		agents:       make(map[string]*agentConn),
		started:      time.Now(),
		dlock:        make(map[string]*sync.Mutex),
		blob:         blob,
		outRedactors: make(map[string]*redact.Stream),
		authLimit:    newAuthLimiter(),
		live:         make(map[string]*agentLiveness),
		wsPending:    make(map[string]chan protocol.WorkspaceResponse),
		wsCache:      make(map[string][]protocol.WorkspaceSummary),
	}
	s.cfg.Store(cfg)
	return s, nil
}

// Fingerprint 返回证书指纹，agent 首次连接时用它固定服务端身份。
func (s *Server) Fingerprint() string { return s.fp }

// Handler 返回完整路由，供测试挂到 httptest 上。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/agent/ws", s.handleAgentWS)

	mux.Handle("GET /v1/nodes", s.admin(http.HandlerFunc(s.handleListNodes)))
	mux.Handle("POST /v1/nodes", s.adminStrict(http.HandlerFunc(s.handleAddNode)))
	mux.Handle("DELETE /v1/nodes/{id}", s.adminStrict(http.HandlerFunc(s.handleDeleteNode)))
	mux.Handle("PATCH /v1/nodes/{id}", s.adminStrict(http.HandlerFunc(s.handlePatchNode)))
	mux.Handle("POST /v1/nodes/{id}/rename", s.adminStrict(http.HandlerFunc(s.handleRenameNode)))
	mux.Handle("GET /v1/nodes/{id}/kit", s.adminStrict(http.HandlerFunc(s.handleNodeKit)))
	mux.Handle("POST /v1/nodes/{id}/drain", s.admin(http.HandlerFunc(s.handleDrain)))
	mux.Handle("POST /v1/nodes/{id}/undrain", s.admin(http.HandlerFunc(s.handleUndrain)))
	mux.Handle("POST /v1/nodes/{id}/disable", s.admin(http.HandlerFunc(s.handleDisable)))
	mux.Handle("POST /v1/nodes/{id}/enable", s.admin(http.HandlerFunc(s.handleEnable)))
	mux.Handle("POST /v1/reload", s.adminStrict(http.HandlerFunc(s.handleReload)))
	mux.Handle("GET /v1/dispatch", s.admin(http.HandlerFunc(s.handleDispatchStatus)))
	mux.Handle("POST /v1/dispatch", s.adminStrict(http.HandlerFunc(s.handleDispatchAction)))
	mux.Handle("POST /v1/jobs", s.admin(http.HandlerFunc(s.handleSubmit)))
	mux.Handle("GET /v1/jobs", s.admin(http.HandlerFunc(s.handleListJobs)))
	mux.Handle("POST /v1/jobs/gc", s.adminStrict(http.HandlerFunc(s.handleGCJobs)))
	mux.Handle("GET /v1/jobs/{id}", s.admin(http.HandlerFunc(s.handleGetJob)))
	mux.Handle("GET /v1/jobs/{id}/inspect", s.admin(http.HandlerFunc(s.handleInspectJob)))
	mux.Handle("POST /v1/jobs/{id}/cancel", s.admin(http.HandlerFunc(s.handleCancel)))
	mux.Handle("POST /v1/jobs/{id}/resolve", s.adminStrict(http.HandlerFunc(s.handleResolveJob)))
	mux.Handle("PUT /v1/agent/blob/{id}", http.HandlerFunc(s.handleAgentBlobPut))
	mux.Handle("POST /v1/blob/{id}", s.admin(http.HandlerFunc(s.handleBlobPut)))
	mux.Handle("GET /v1/blob/{id}", s.admin(http.HandlerFunc(s.handleBlobGet)))
	mux.Handle("GET /v1/jobs/{id}/log", s.admin(http.HandlerFunc(s.handleJobLog)))
	mux.Handle("GET /v1/audit", s.admin(http.HandlerFunc(s.handleAudit)))
	mux.Handle("GET /v1/metrics", s.admin(http.HandlerFunc(s.handleMetrics)))
	mux.Handle("POST /v1/admin/rotate", s.adminStrict(http.HandlerFunc(s.handleRotateAdmin)))
	mux.Handle("POST /v1/admin/operator-password", s.adminStrict(http.HandlerFunc(s.handleSetOperatorPassword)))
	mux.Handle("GET /v1/mcp/status", s.admin(http.HandlerFunc(s.handleMCPStatus)))
	mux.Handle("GET /v1/mcp/clients", s.admin(http.HandlerFunc(s.handleMCPListClients)))
	mux.Handle("PATCH /v1/mcp/clients/{id}", s.adminStrict(http.HandlerFunc(s.handleMCPPatchClient)))
	mux.Handle("POST /v1/mcp/clients/{id}/revoke", s.adminStrict(http.HandlerFunc(s.handleMCPRevokeClient)))
	mux.Handle("GET /v1/mcp/grants", s.admin(http.HandlerFunc(s.handleMCPListGrants)))
	mux.Handle("POST /v1/mcp/grants", s.adminStrict(http.HandlerFunc(s.handleMCPAddGrant)))
	mux.Handle("DELETE /v1/mcp/grants/{id}", s.adminStrict(http.HandlerFunc(s.handleMCPDeleteGrant)))
	mux.Handle("GET /v1/mcp/workspaces", s.admin(http.HandlerFunc(s.handleMCPListWorkspaces)))
	mux.Handle("GET /v1/mcp/audit", s.admin(http.HandlerFunc(s.handleMCPAudit)))
	mux.Handle("POST /v1/mcp/compat", s.adminStrict(http.HandlerFunc(s.handleMCPSetCompat)))
	mux.Handle("GET /v1/healthz", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "fp": s.fp})
	}))
	return mux
}

// Run 启动 HTTP/WS 服务并阻塞。
func (s *Server) Run(ctx context.Context) error {
	s.httpSrv = &http.Server{
		Addr:              s.config().Listen,
		Handler:           s.Handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", s.config().Listen)
	if err != nil {
		return fmt.Errorf("hub: listen: %w", err)
	}
	s.log.Info("hub 已启动",
		"listen", s.config().Listen,
		"tls_fingerprint", s.fp,
		"schema_version", 2,
		"db", filepath.Join(s.config().StateDir, "farm.db"))

	// 上一次进程留下的 ONLINE 是旧连接的事实，重启后已不成立；先标离线，
	// 等各 agent 重连的 Hello 逐个恢复。否则在第一次心跳前会短暂「假在线」。
	if n, err := s.store.MarkAllNodesOffline(ctx); err != nil {
		s.log.Warn("启动时重置节点连接状态失败", "err", err)
	} else if n > 0 {
		s.log.Info("已把上次遗留的在线节点标为离线，等待 agent 重连", "nodes", n)
	}
	// 升级前登记、却从没连过的节点先补登记时间，之后才轮到清扫判定。
	s.backfillPending(ctx)
	// 启动先扫一遍：上次崩溃留下的 running 可能永远不会有人来认领。
	s.sweepOnce(ctx)
	go s.sweepLoop(ctx)
	go s.dispatchLoop(ctx)
	if gw := s.newMCPGateway(); gw != nil {
		s.mcpGW.Store(gw)
		go func(gw *mcpserver.Gateway) {
			defer func() {
				if r := recover(); r != nil {
					s.log.Error("MCP Gateway 发生 panic，不影响 Hub 核心服务", "panic", r)
				}
			}()
			if err := gw.Run(ctx); err != nil {
				s.log.Error("MCP Gateway 退出（不影响 Hub 核心服务）", "err", err)
			}
		}(gw)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- s.httpSrv.ServeTLS(ln, "", "")
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// admin 是 REST 接口的鉴权中间件。它认两种凭据：
//  1. 管理令牌（原逻辑，任何来源）；
//  2. 运维密码（Argon2id 哈希在 nodes.yaml），但只接受来自 mesh 10.144.0.0/24 或本机回环的来源。
//
// 运维密码登录失败按来源 IP 限速（每分钟最多 5 次），窗口到期自动恢复。
// 审计只记事件，不记密码或令牌原文。
func (s *Server) admin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.config()
		tok := protocol.BearerToken(r)
		if cfg.AdminToken != "" && secure.Equal(tok, cfg.AdminToken) {
			next.ServeHTTP(w, r)
			return
		}
		if isMeshSource(r) {
			ip := clientIP(r)
			if ok, wait := s.authLimit.allow(ip); !ok {
				secs := int(wait.Seconds()) + 1
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				s.store.Audit(r.Context(), "unknown", "", "auth_failed", "operator", "rate_limited")
				writeJSON(w, http.StatusTooManyRequests, protocol.ErrorResponse{
					Error: fmt.Sprintf("认证失败次数过多，请 %d 秒后再试", secs)})
				return
			}
			if ok, rehash := cfg.VerifyOperatorPassword(tok); ok {
				s.authLimit.success(ip)
				if rehash {
					s.upgradeOperatorPassword(tok)
				}
				s.store.Audit(r.Context(), "operator", "", "operator_login", "", "ok")
				next.ServeHTTP(w, r)
				return
			}
			if tok != "" {
				s.authLimit.fail(ip)
				s.store.Audit(r.Context(), "unknown", "", "auth_failed", "operator", "bad_password")
			} else {
				s.store.Audit(r.Context(), "unknown", "", "auth_failed", "operator", "missing_credential")
			}
		} else if tok != "" {
			s.store.Audit(r.Context(), "unknown", "", "auth_failed", "", "forbidden_source")
		}
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Error: "unauthorized"})
	})
}

// upgradeOperatorPassword 把旧版 SHA-256 哈希在登录成功后立即升级为 Argon2id 并落盘。
func (s *Server) upgradeOperatorPassword(password string) {
	hash, err := HashOperatorPassword(password)
	if err != nil {
		s.log.Warn("升级运维密码哈希失败", "err", err)
		return
	}
	cfg := s.config().clone()
	cfg.OperatorPasswordHash = hash
	if err := cfg.Save(); err != nil {
		s.log.Warn("保存升级后的运维密码哈希失败", "err", err)
		return
	}
	if err := s.reload(); err != nil {
		s.log.Warn("重载升级后的运维密码哈希失败", "err", err)
		return
	}
	s.store.Audit(context.Background(), "system", "", "operator_password_upgrade", "", "ok")
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return strings.TrimSpace(host)
}

// adminStrict 只认管理令牌，不给运维密码。用于轮换管理令牌、改运维密码这类
// 「拿到密码就能把真正管理员锁在门外」的端点。
func (s *Server) adminStrict(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admin := s.config().AdminToken
		if admin == "" || !secure.Equal(protocol.BearerToken(r), admin) {
			writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Error: "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isMeshSource 判断请求是不是从 EasyTier 网段或本机发起的。
// 只看 TCP 来源地址，不看 X-Forwarded-For（hub 前面没有反向代理）。
func isMeshSource(r *http.Request) bool {
	ip := net.ParseIP(clientIP(r))
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	_, mesh, err := net.ParseCIDR("10.144.0.0/24")
	return err == nil && mesh.Contains(ip)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func newLease() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------------------
// agent 连接
// ---------------------------------------------------------------------------

type agentConn struct {
	nodeID          string
	node            *NodeConfig
	ws              *protocol.WSConn
	send            chan *protocol.Envelope
	closed          chan struct{}
	once            sync.Once
	hasWorkspaceCap bool
}

func (a *agentConn) close() {
	a.once.Do(func() {
		close(a.closed)
		// ws 为 nil 只在测试里出现（fakeAgent 不建真连接），生产路径一定有值。
		if a.ws != nil {
			_ = a.ws.Close()
		}
	})
}

// push 把消息塞进写队列。队列满说明对端卡死，直接断开。
func (a *agentConn) push(e *protocol.Envelope) error {
	select {
	case a.send <- e:
		return nil
	case <-a.closed:
		return errors.New("hub: agent closed")
	case <-time.After(10 * time.Second):
		a.close()
		return errors.New("hub: agent send timeout")
	}
}

func (s *Server) agent(nodeID string) *agentConn {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.agents[nodeID]
}

func (s *Server) setAgent(a *agentConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.agents[a.nodeID]; ok {
		old.close()
	}
	s.agents[a.nodeID] = a
}

func (s *Server) dropAgent(nodeID string, a *agentConn) {
	s.mu.Lock()
	if cur, ok := s.agents[nodeID]; ok && cur == a {
		delete(s.agents, nodeID)
	}
	s.mu.Unlock()
	a.close()
}

// handleAgentWS 处理 agent 的 wss 长连接。
func (s *Server) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	tok := protocol.BearerToken(r)
	nc, ok := s.config().NodeByToken(tok)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorResponse{Error: "bad node token"})
		return
	}

	raw, err := protocol.Upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.log.Warn("ws 升级失败", "node", nc.ID, "err", err)
		return
	}
	// 保活（ping/pong 续期读超时）在 WSConn 内部装好，这里不要覆盖 handler。
	ws := protocol.NewWSConn(raw)

	a := &agentConn{
		nodeID: nc.ID,
		node:   nc,
		ws:     ws,
		send:   make(chan *protocol.Envelope, 64),
		closed: make(chan struct{}),
	}

	// hello 必须在 30 秒内到达，否则视为扫描器。
	env, err := ws.Read(30 * time.Second)
	if err != nil || env.Type != protocol.TypeHello {
		s.log.Warn("握手失败", "node", nc.ID, "err", err)
		ws.Close()
		return
	}
	var hello protocol.Hello
	if err := env.Decode(&hello); err != nil {
		ws.Close()
		return
	}
	if hello.NodeID != nc.ID {
		s.log.Warn("node_id 与 token 不匹配", "token_node", nc.ID, "claimed", hello.NodeID)
		ws.Close()
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	caps := hello.Capabilities
	if len(caps) == 0 {
		caps = protocol.BaselineCaps()
	}
	a.hasWorkspaceCap = protocol.MissingCaps(caps, []string{protocol.CapWorkspace}) == ""
	nodeView := protocol.NodeView{
		NodeID:           hello.NodeID,
		Hostname:         hello.Specs.Hostname,
		OS:               hello.Specs.OS,
		Arch:             hello.Specs.Arch,
		CPUModel:         hello.Specs.CPUModel,
		CPUCores:         hello.Specs.CPUCores,
		RAMTotalM:        hello.Specs.RAMTotalM,
		Runtimes:         hello.Specs.Runtimes,
		Pools:            nc.Pools,
		Weight:           nc.Weight,
		DispatchStrength: nc.DispatchStrength,
		Metered:          nc.Metered,
		Caps:             caps,
		AgentVersion:     hello.Version,
		ProtoVersion:     hello.ProtocolVersion,
	}
	// 上线这一整段（写画像 → 换会话 → 对账）都在该节点的派发锁里做：
	//  1. 写库和「谁是新会话」必须原子，否则老会话的 OFFLINE 可能盖掉刚写的 ONLINE；
	//  2. 对账没做完之前不许派新活，否则刚派的任务会被当成「agent 不认的旧任务」取消掉。
	lk := s.lockFor(nc.ID)
	lk.Lock()
	if err := s.store.UpsertNode(ctx, nodeView); err != nil {
		s.log.Error("写节点画像失败", "node", nc.ID, "err", err)
	}
	s.forgetLive(nc.ID)
	s.wsMu.Lock()
	if len(hello.Workspaces) > 0 {
		s.wsCache[nc.ID] = hello.Workspaces
	} else {
		delete(s.wsCache, nc.ID)
	}
	s.wsMu.Unlock()
	s.setAgent(a)
	// 对账：把 hub 认为正在跑、agent 也还在跑的任务留下；agent 已经丢了的要标 unknown。
	if err := s.reconcile(ctx, a, hello); err != nil {
		s.log.Warn("对账失败", "node", nc.ID, "err", err)
	}
	lk.Unlock()

	s.log.Info("agent 上线", "node", nc.ID, "host", hello.Specs.Hostname,
		"version", hello.Version, "pending", hello.Pending, "running", len(hello.Running))

	// 写协程
	go func() {
		ping := time.NewTicker(protocol.PingInterval)
		defer ping.Stop()
		for {
			select {
			case <-a.closed:
				return
			case <-ctx.Done():
				return
			case env := <-a.send:
				if err := a.ws.Write(env); err != nil {
					a.close()
					return
				}
			case <-ping.C:
				if err := a.ws.Ping(); err != nil {
					a.close()
					return
				}
			}
		}
	}()

	// 读循环
	for {
		env, err := a.ws.Read(protocol.ReadTimeout)
		if err != nil {
			break
		}
		if err := s.onAgentMessage(ctx, a, env); err != nil {
			s.log.Warn("处理消息失败", "node", nc.ID, "type", env.Type, "err", err)
		}
	}

	cancel()
	// 拆会话整段进同一把锁：判断「我是不是当前会话」和写 OFFLINE 必须原子。
	// 少了这把锁，新会话刚写完 ONLINE 就被老会话的 OFFLINE 盖掉 —— 表现为
	// 机器连接正常、心跳正常，但 hub 从此不再给它派活，只能靠人工重连。
	lk.Lock()
	defer lk.Unlock()
	if s.agent(nc.ID) != a {
		s.log.Debug("旧会话退出，不覆盖新会话状态", "node", nc.ID)
		return
	}
	s.dropAgent(nc.ID, a)
	if wasCurrent, err := s.store.MarkNodeOfflineIfCurrent(context.Background(), nc.ID, true); err != nil {
		s.log.Warn("标离线失败", "node", nc.ID, "err", err)
	} else if !wasCurrent {
		return
	}
	ids, err := s.store.MarkNodeJobsUnknown(context.Background(), nc.ID)
	if err != nil {
		s.log.Warn("标 unknown 失败", "node", nc.ID, "err", err)
	}
	if len(ids) > 0 {
		s.log.Warn("节点掉线，任务转 unknown", "node", nc.ID, "jobs", ids)
	}
	s.log.Info("agent 下线", "node", nc.ID)
}

func (s *Server) onAgentMessage(ctx context.Context, a *agentConn, env *protocol.Envelope) error {
	switch env.Type {
	case protocol.TypeHeartbeat:
		var hb protocol.Heartbeat
		if err := env.Decode(&hb); err != nil {
			return err
		}
		// 用当前配置算，不用连接时缓存的 a.node —— 否则 node set 之后
		// 调度标志要等 agent 重连才生效。
		nc := a.node
		if cur, ok := s.config().Node(a.nodeID); ok {
			nc = cur
		}
		// 心跳只写指标。admin_state 归管理端点，conn_status 归连接生命周期。
		if hb.WorkspacesSynced {
			s.wsMu.Lock()
			if len(hb.Workspaces) > 0 {
				s.wsCache[a.nodeID] = hb.Workspaces
			} else {
				delete(s.wsCache, a.nodeID)
			}
			s.wsMu.Unlock()
		}
		elig := s.eligibleForAnyPool(nc, hb.Metrics)
		return s.noteHeartbeat(ctx, a.nodeID, hb.Metrics, elig)

	case protocol.TypeResult:
		var res protocol.JobResult
		if err := env.Decode(&res); err != nil {
			return err
		}
		return s.onResult(ctx, a, res)

	case protocol.TypeWorkspaceResp:
		var resp protocol.WorkspaceResponse
		if err := env.Decode(&resp); err != nil {
			return err
		}
		s.onWorkspaceResp(resp)
		return nil

	case protocol.TypeOutput:
		var oc protocol.OutputChunk
		if err := env.Decode(&oc); err != nil {
			return err
		}
		// V1 只把输出追加到 per-job 日志文件，不推给 CLI。
		return s.appendOutput(a.nodeID, oc)

	case protocol.TypeFileChunk:
		var fc protocol.FileChunk
		if err := env.Decode(&fc); err != nil {
			return err
		}
		if fc.Err != "" {
			s.blob.AbortOut(fc.JobID)
			return nil
		}
		var raw []byte
		if fc.Data != "" {
			b, derr := base64.StdEncoding.DecodeString(fc.Data)
			if derr != nil {
				return derr
			}
			raw = b
		}
		_, werr := s.blob.WriteOut(fc.JobID, raw, fc.EOF)
		if werr != nil {
			// 半截 blob 必须立刻丢掉，并且让 agent 停手。
			// 不喊停的话 agent 照常报 done，而 hub 上只有半份文件 —— 下载回来就是坏文件。
			s.blob.AbortOut(fc.JobID)
			if errors.Is(werr, ErrBlobQuota) {
				s.abortTransfer(a, fc.JobID, "中转区已满")
			}
		}
		return werr

	case protocol.TypePong:
		return nil
	}
	return nil
}

// abortTransfer 让 agent 立刻停掉一条正在传的任务。
func (s *Server) abortTransfer(a *agentConn, jobID, why string) {
	env, err := protocol.NewEnvelope(protocol.TypeCancel, protocol.Cancel{JobID: jobID, Force: true})
	if err != nil {
		return
	}
	if err := a.push(env); err != nil {
		s.log.Warn("撤销传输失败", "node", a.nodeID, "job", jobID, "err", err)
		return
	}
	s.log.Warn("已让 agent 停止传输", "node", a.nodeID, "job", jobID, "reason", why)
}

// finishJob 是 hub 内部所有终态写入的唯一入口：先 flush 输出尾行，
// 再交给 storage 落库（storage 还会再脱敏一次，双保险）。
func (s *Server) finishJob(ctx context.Context, jobID string, attempt int, lease string,
	st protocol.JobStatus, exit int, reason protocol.TermReason, summary, logPath string) error {
	if err := s.flushOutput(jobID); err != nil {
		s.log.Warn("输出尾行落盘失败", "job", jobID, "err", err)
	}
	return s.store.FinishJob(ctx, jobID, attempt, lease, st, exit, reason, summary, logPath)
}

// onResult 处理结果上报，三种情况分开：
//  1. running → 终态：正常落库
//  2. unknown → 终态：结果回得比掉线判定晚，允许修正（attempt/lease 必须原样）
//  3. 已是同一 attempt 的终态：幂等 ack，避免 agent 无限重放
//
// attempt/lease 已被新一版接管时无条件拒收，且不回 ack。
func (s *Server) onResult(ctx context.Context, a *agentConn, res protocol.JobResult) error {
	if j, err := s.store.GetJob(ctx, res.JobID); err == nil {
		if j.Attempt == res.Attempt && secure.Equal(j.LeaseToken, res.LeaseToken) {
			// 只有「已判定过」的终态才幂等短路；unknown 还需要被真实结果修正。
			if j.Status == protocol.Done || j.Status == protocol.Failed {
				s.log.Info("重复结果，幂等 ack", "node", a.nodeID, "job", res.JobID, "status", j.Status)
				s.sendAck(a, res.JobID, res.Attempt)
				return nil
			}
		}
	}
	err := s.finishJob(ctx, res.JobID, res.Attempt, res.LeaseToken,
		res.Status, res.ExitCode, res.TermReason, res.Summary, res.LogPath)
	if errors.Is(err, storage.ErrLeaseRejected) {
		s.log.Warn("拒收过期结果（attempt/lease 不符）",
			"node", a.nodeID, "job", res.JobID, "attempt", res.Attempt,
			"reason", res.TermReason)
		s.store.Audit(ctx, "agent", a.nodeID, "job_result_stale", res.JobID, string(res.Status))
		return nil
	}
	if err != nil {
		return err
	}
	s.sendAck(a, res.JobID, res.Attempt)
	s.store.Audit(ctx, "agent", a.nodeID, "job_result", res.JobID, string(res.Status))
	s.log.Info("任务完成", "node", a.nodeID, "job", res.JobID,
		"status", res.Status, "exit", res.ExitCode, "reason", res.TermReason)
	go s.dispatch(a.nodeID)
	go s.maybeFinishDrain(context.Background())
	return nil
}

func (s *Server) sendAck(a *agentConn, jobID string, attempt int) {
	if ack, err := protocol.NewEnvelope(protocol.TypeAck, protocol.Ack{JobID: jobID, Attempt: attempt}); err == nil {
		_ = a.push(ack)
	}
}

// eligibleForAnyPool 只用于 farm ls 的「调度」列展示，不参与任何决策。
func (s *Server) eligibleForAnyPool(n *NodeConfig, m protocol.Metrics) bool {
	// 与 CanDispatchPool 保持同一套条件：allow_overflow 只管槽位，不参与「能不能进池」。
	if n.Metered || len(n.Pools) == 0 {
		return false
	}
	if m.CPUPct >= s.config().Thresholds().CPUHighPct || m.RAMAvailM < s.config().Thresholds().MinRAMMB || m.DiskAvailM < s.config().Thresholds().MinDiskMB {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// 派发
// ---------------------------------------------------------------------------

func (s *Server) lockFor(nodeID string) *sync.Mutex {
	s.dmu.Lock()
	defer s.dmu.Unlock()
	m, ok := s.dlock[nodeID]
	if !ok {
		m = &sync.Mutex{}
		s.dlock[nodeID] = m
	}
	return m
}

// blobWaitLimit 是 fs put 等源文件上传的上限。超过就判失败，别让队列饿死。
const blobWaitLimit = 15 * time.Minute

// dispatchAll 扫一遍所有登记节点，把能派的都派出去。
//
// 兜底用：正常派发由「提交」「任务完成」「agent 重连」三处触发，但 undrain、hub 重启后
// 遗留的队列没人管 —— 任务会一直躺在 queued 等到下次有人提交为止。这条循环就是那个「没人」。
func (s *Server) dispatchAll() {
	for _, id := range s.config().NodeIDs() {
		s.dispatch(id)
	}
}

// dispatchLoop 每 3 秒兜底扫一次。单节点派发有独立的锁，慢的节点拖不住别的节点。
func (s *Server) dispatchLoop(ctx context.Context) {
	tk := time.NewTicker(3 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			// 空闲时不做 13 次 GetNode/ClaimNext；只有真的有排队任务才扫。
			// draining 的收尾判断仍要每轮跑：running 任务结束时才会归零。
			if n, err := s.store.CountQueued(ctx); err == nil && n == 0 {
				s.maybeFinishDrain(ctx)
				continue
			}
			s.dispatchAll()
			s.maybeFinishDrain(ctx)
		}
	}
}

// sweepPending 删掉过期未接入的节点。
//
// 为什么要有：装机器是「生成装机包 → 拷过去 → 那台机器连上来」三段，中间可能隔几天。
// 生成过但最终没装的、机器临时换掉的，那条身份就不该永远挂在权威配置里——令牌没人用
// 还留着，等于凭空多一把钥匙。判定条件很保守：只在 nodes 表里完全没有这一行
// （即从没连过一次）才动，连过一次的就是真机器，关机再久也保留。由 sweepLoop 每分钟带一遍。
func (s *Server) sweepPending(ctx context.Context) {
	ttl := s.config().PendingTTL()
	if ttl <= 0 {
		return
	}
	rows, err := s.store.ListNodes(ctx)
	if err != nil {
		s.log.Warn("扫描未接入节点失败", "error", err)
		return
	}
	connected := make(map[string]struct{}, len(rows))
	for _, n := range rows {
		connected[n.NodeID] = struct{}{}
	}
	now := time.Now()
	var expired []string
	for _, id := range s.config().NodeIDs() {
		nc, ok := s.config().Node(id)
		if !ok {
			continue
		}
		if pendingExpired(nc, connected, now, ttl) {
			expired = append(expired, id)
		}
	}
	for _, id := range expired {
		ok, err := s.dropNode(id)
		if err != nil {
			s.log.Warn("回收未接入节点失败", "node", id, "error", err)
			continue
		}
		if !ok {
			continue
		}
		s.log.Info("节点超时未接入，已回收", "node", id, "ttl", ttl.String())
		s.store.Audit(ctx, "hub", id, "node_expired", "ttl="+ttl.String(), "ok")
	}
}

// pendingExpired 是回收判定的全部逻辑：有登记时间、从没连过、超过 TTL。
// 只碰「登记了但一次都没连上来」的节点——连过一次就是真机器，关机多久都保留。
func pendingExpired(nc *NodeConfig, connected map[string]struct{}, now time.Time, ttl time.Duration) bool {
	if nc == nil || nc.CreatedAt.IsZero() || ttl <= 0 {
		return false
	}
	if _, seen := connected[nc.ID]; seen {
		return false
	}
	return now.Sub(nc.CreatedAt) >= ttl
}

// backfillPending 给「升级前就登记、但一次都没连过」的节点补一个登记时间。
// 不补的话它们永远是零值，按 pendingExpired 的规则就永远不会被回收——等于漏网。
// 从升级这一刻开始计时，不追溯删除，免得升级当晚把自己刚生成的节点清掉。
func (s *Server) backfillPending(ctx context.Context) {
	rows, err := s.store.ListNodes(ctx)
	if err != nil {
		s.log.Warn("补登记时间失败", "error", err)
		return
	}
	connected := make(map[string]struct{}, len(rows))
	for _, n := range rows {
		connected[n.NodeID] = struct{}{}
	}
	cfg := s.config().clone()
	now := time.Now().UTC()
	changed := 0
	for i := range cfg.Nodes {
		if !cfg.Nodes[i].CreatedAt.IsZero() {
			continue
		}
		if _, seen := connected[cfg.Nodes[i].ID]; seen {
			continue
		}
		cfg.Nodes[i].CreatedAt = now
		changed++
	}
	if changed == 0 {
		return
	}
	if err := cfg.Save(); err != nil {
		s.log.Warn("写回归登记录时间失败", "error", err)
		return
	}
	if err := s.reload(); err != nil {
		s.log.Warn("重载配置失败", "error", err)
		return
	}
	s.log.Info("为未接入的老节点补了登记时间，从此刻开始计 TTL", "nodes", changed)
}

// dispatch 把该节点排队的任务尽量派出去。
// 能不能派由 CanDispatchDirect 判；有没有槽位由库里的 ClaimNext 判。
func (s *Server) dispatch(nodeID string) {
	lk := s.lockFor(nodeID)
	lk.Lock()
	defer lk.Unlock()

	for {
		a := s.agent(nodeID)
		if a == nil {
			return
		}
		nc, ok := s.config().Node(nodeID)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		view, err := s.getNodeView(ctx, nodeID)
		if err != nil {
			cancel()
			return
		}
		if ok, reason := CanDispatchDirect(nc, view, view.ActiveJobs, time.Now(), s.config().Thresholds()); !ok {
			// 排水状态下只允许「维护任务」穿透：升级流程先 drain、等存量归零，
			// 再投一条 allow_draining 的部署任务。普通任务仍然被拒。
			if reason == ReasonDraining {
				has, herr := s.store.HasQueuedMaintenance(ctx, nodeID)
				if herr == nil && has {
					// 继续往下 claim；ClaimNext 会按优先级取到维护任务。
				} else {
					cancel()
					if reason != "slots_full" {
						s.log.Debug("暂不派发", "node", nodeID, "reason", reason)
					}
					return
				}
			} else {
				cancel()
				if reason != "slots_full" {
					s.log.Debug("暂不派发", "node", nodeID, "reason", reason)
				}
				return
			}
		}

		lease := newLease()
		rec, claimed, err := s.store.ClaimNext(ctx, nodeID, nc.MaxSlots, lease)
		cancel()
		switch {
		case errors.Is(err, storage.ErrNoSlot):
			return
		case err != nil:
			s.log.Warn("claim 失败", "node", nodeID, "err", err)
			return
		case !claimed:
			return
		}

		// put 任务的源文件必须已经在 hub 上。没上传完就退回队尾等，
		// 等太久说明上传方已经放弃，直接判失败 —— 否则它会一直占着队头，
		// 把同一节点后面所有任务饿死（每 3 秒重试一次，永远不前进）。
		if rec.Kind == protocol.KindPut {
			if _, berr := s.blob.Size(rec.JobID); berr != nil {
				if time.Since(rec.CreatedAt) > blobWaitLimit {
					err := s.finishJob(context.Background(), rec.JobID, rec.Attempt, rec.LeaseToken,
						protocol.Failed, -1, protocol.TermNoData,
						"hub 上找不到该任务的源文件，上传可能失败了", "")
					if err != nil && !errors.Is(err, storage.ErrLeaseRejected) {
						s.log.Warn("判废无源任务失败", "job", rec.JobID, "err", err)
					}
					s.log.Warn("任务没有源文件，已判失败", "node", nodeID, "job", rec.JobID)
					continue
				}
				if err := s.store.RequeueJobBack(context.Background(), rec.JobID, rec.Attempt, rec.LeaseToken); err != nil &&
					!errors.Is(err, storage.ErrLeaseRejected) {
					s.log.Warn("退队失败", "job", rec.JobID, "err", err)
				}
				return
			}
		}

		spec := protocol.JobSpec{
			JobID:       rec.JobID,
			BatchID:     rec.BatchID,
			Kind:        rec.Kind,
			Cmd:         rec.Cmd,
			RemotePath:  rec.RemotePath,
			LocalPath:   rec.LocalPath,
			Grep:        rec.Grep,
			Lines:       rec.Lines,
			TimeoutSec:  rec.TimeoutSec,
			Cwd:         rec.Cwd,
			AllowedDirs: nc.AllowedDirs,
			Direct:      rec.Direct,
			Attempt:     rec.Attempt,
			LeaseToken:  rec.LeaseToken,
		}
		env, err := protocol.NewEnvelope(protocol.TypeJob, spec)
		if err != nil {
			return
		}
		if err := a.push(env); err != nil {
			s.log.Warn("派发失败，任务退回队列", "node", nodeID, "job", rec.JobID, "err", err)
			_ = s.store.RequeueJob(context.Background(), rec.JobID, rec.Attempt, rec.LeaseToken)
			return
		}
		s.log.Info("已派发", "node", nodeID, "job", rec.JobID, "attempt", rec.Attempt)
		if rec.Kind == protocol.KindPut {
			go s.blob.SendIn(a, rec.JobID)
		}
	}
}

// reconcile 处理重连后的任务对账。
func (s *Server) reconcile(ctx context.Context, a *agentConn, hello protocol.Hello) error {
	running := make(map[string]bool, len(hello.Running))
	for _, id := range hello.Running {
		running[id] = true
	}
	// 只问库要这个节点的 running 任务，不要「最近 200 条再筛」：
	// 跑得久的任务会被挤出窗口，对账就再也看不见它了。
	jobs, err := s.store.RunningJobs(ctx, a.nodeID)
	if err != nil {
		return err
	}
	var cancel []string
	for _, j := range jobs {
		if running[j.JobID] {
			continue
		}
		// hub 认为在跑，agent 已经不跑了：这条任务的结果永远回不来了。
		if err := s.finishJob(ctx, j.JobID, j.Attempt, j.LeaseToken, protocol.Unknown, -1,
			protocol.TermAgentLost, "agent 重连后未报告该任务，结果未知", ""); err != nil &&
			!errors.Is(err, storage.ErrLeaseRejected) {
			return err
		}
		cancel = append(cancel, j.JobID)
	}
	welcome := protocol.Welcome{
		NodeID:     a.nodeID,
		ServerTime: time.Now(),
		Cancel:     cancel,
	}
	env, err := protocol.NewEnvelope(protocol.TypeWelcome, welcome)
	if err != nil {
		return err
	}
	if err := a.push(env); err != nil {
		return err
	}
	go s.dispatch(a.nodeID)
	return nil
}

// config 返回当前生效的配置。热更新时指针原子替换，读侧永远拿到一致的快照。
func (s *Server) config() *Config { return s.cfg.Load() }

// reload 从磁盘重读 nodes.yaml 并原地替换。改完配置不用重启 hub。
func (s *Server) reload() error {
	cur := s.config()
	nc, err := Load(cur.SourcePath)
	if err != nil {
		return err
	}
	s.cfg.Store(nc)
	// 阈值不再单独缓存：s.th 字段是并发写、别处并发读的数据竞争源头，
	// 现在一律走 s.config().Thresholds()。
	s.log.Info("配置已重载", "nodes", len(nc.Nodes))
	return nil
}

// decodeJSON 读请求体，限制大小，防止恶意超长 body。
func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("请求体解析失败: %w", err)
	}
	return nil
}
