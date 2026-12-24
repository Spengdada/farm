package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/spengdada/farm/internal/mcpserver"
	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/secure"
	"github.com/spengdada/farm/internal/storage"
)

// hubMCPBackend 适配器：把 Hub 能力提供给 mcpserver.Gateway。
type hubMCPBackend struct {
	s *Server
}

func (b *hubMCPBackend) ListNodes(ctx context.Context) ([]protocol.NodeView, error) {
	nodes, err := b.s.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	cfg := b.s.config()
	kept := nodes[:0]
	for i := range nodes {
		nc, ok := cfg.Node(nodes[i].NodeID)
		if !ok {
			continue
		}
		b.s.applyLive(&nodes[i])
		nodes[i].Alias = nc.Alias
		nodes[i].Metered = nc.Metered
		if nodes[i].ConnStatus == protocol.Online && stale(nodes[i], now, cfg.Thresholds()) {
			nodes[i].Stale = true
		}
		kept = append(kept, nodes[i])
	}
	return kept, nil
}

func (b *hubMCPBackend) IsMeteredNode(nodeID string) bool {
	if nc, ok := b.s.config().Node(nodeID); ok {
		return nc.Metered
	}
	return false
}

func (b *hubMCPBackend) AuthenticateUser(credential string) (string, bool) {
	cfg := b.s.config()
	if credential == "" {
		return "", false
	}
	if cfg.AdminToken != "" && secure.Equal(credential, cfg.AdminToken) {
		return "admin", true
	}
	if ok, _ := cfg.VerifyOperatorPassword(credential); ok {
		return "operator", true
	}
	return "", false
}

func (b *hubMCPBackend) WorkspaceCall(ctx context.Context, nodeID string, req protocol.WorkspaceRequest) (protocol.WorkspaceResponse, error) {
	return b.s.CallWorkspace(ctx, nodeID, req)
}

func (b *hubMCPBackend) GetJob(ctx context.Context, jobID string) (*protocol.JobView, error) {
	rec, err := b.s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	return &protocol.JobView{
		JobID:      rec.JobID,
		TargetNode: rec.TargetNode,
		Kind:       rec.Kind,
		Status:     rec.Status,
		ExitCode:   rec.ExitCode,
		TermReason: rec.TermReason,
		Summary:    rec.Summary,
		CreatedAt:  rec.CreatedAt,
		UpdatedAt:  rec.UpdatedAt,
		FinishedAt: rec.FinishedAt,
	}, nil
}

func (b *hubMCPBackend) GetWorkspaceSummaries(nodeID string) []protocol.WorkspaceSummary {
	b.s.wsMu.Lock()
	defer b.s.wsMu.Unlock()
	list := b.s.wsCache[nodeID]
	out := make([]protocol.WorkspaceSummary, len(list))
	copy(out, list)
	return out
}

// CallWorkspace 经现有 Hub-Agent 认证 WebSocket 链路发送结构化工作区请求并等待响应。
// 若目标 Agent 未声明 workspace.v1 能力，立即返回明确错误，不傻等超时。
func (s *Server) CallWorkspace(ctx context.Context, nodeID string, req protocol.WorkspaceRequest) (protocol.WorkspaceResponse, error) {
	a := s.agent(nodeID)
	if a == nil {
		return protocol.WorkspaceResponse{}, fmt.Errorf("节点 %s 离线", nodeID)
	}
	if !a.hasWorkspaceCap {
		return protocol.WorkspaceResponse{
			RequestID: req.RequestID,
			OK:        false,
			ErrorCode: "unsupported_agent",
			Error:     fmt.Sprintf("节点 %s 的 Agent 版本过旧，不支持 workspace.v1 能力，请先升级 Agent", nodeID),
		}, nil
	}
	if req.RequestID == "" {
		req.RequestID = newLease()
	}
	// 单节点工作区 RPC 并发上限，防止 MCP 压满 Agent 连接而影响心跳与任务派发。
	s.wsMu.Lock()
	if s.wsNodeSem == nil {
		s.wsNodeSem = make(map[string]chan struct{})
	}
	sem, ok := s.wsNodeSem[nodeID]
	if !ok {
		sem = make(chan struct{}, 4)
		s.wsNodeSem[nodeID] = sem
	}
	s.wsMu.Unlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	default:
		return protocol.WorkspaceResponse{
			RequestID: req.RequestID,
			OK:        false,
			ErrorCode: "node_busy",
			Error:     fmt.Sprintf("节点 %s 当前工作区并发请求已满，请稍后重试", nodeID),
		}, nil
	}
	ch := make(chan protocol.WorkspaceResponse, 1)
	s.wsMu.Lock()
	s.wsPending[req.RequestID] = ch
	s.wsMu.Unlock()
	defer func() {
		s.wsMu.Lock()
		delete(s.wsPending, req.RequestID)
		s.wsMu.Unlock()
	}()

	env, err := protocol.NewEnvelope(protocol.TypeWorkspaceReq, req)
	if err != nil {
		return protocol.WorkspaceResponse{}, err
	}
	if err := a.push(env); err != nil {
		return protocol.WorkspaceResponse{}, fmt.Errorf("发送工作区请求失败: %w", err)
	}

	select {
	case resp := <-ch:
		return resp, nil
	case <-ctx.Done():
		return protocol.WorkspaceResponse{}, errors.New("工作区请求超时或已取消")
	case <-a.closed:
		return protocol.WorkspaceResponse{}, fmt.Errorf("节点 %s 已断开连接", nodeID)
	}
}

func (s *Server) onWorkspaceResp(resp protocol.WorkspaceResponse) {
	s.wsMu.Lock()
	ch, ok := s.wsPending[resp.RequestID]
	s.wsMu.Unlock()
	if ok {
		select {
		case ch <- resp:
		default:
		}
	}
}

func (s *Server) newMCPGateway() *mcpserver.Gateway {
	mc := s.config().MCP
	if !mc.Enabled {
		return nil
	}
	opt := mcpserver.Options{
		AuthMode:             mc.Mode,
		StaticToken:          mc.Token,
		Listen:               mc.Listen,
		Domain:               mc.Domain,
		AutoTLS:              mc.AutoTLS,
		BehindProxy:          mc.BehindProxy,
		CertCacheDir:         mc.CertCacheDir,
		PublicURL:            mc.PublicURL,
		PreviewOrigin:        mc.PreviewOrigin,
		AllowedHosts:         mc.AllowedHosts,
		AllowedOrigins:       mc.AllowedOrigins,
		ShowWorkspacePath:    mc.ShowWorkspacePath,
		GeminiCompatReadOnly: mc.GeminiCompatReadOnly,
		MaxCallsPerMin:       mc.MaxCallsPerMin,
		MaxConcurrent:        mc.MaxConcurrent,
		MaxUploadBytes:       mc.MaxUploadBytes,
		MeteredDailyBytes:    mc.MeteredDailyBytes,
		MeteredMonthlyBytes:  mc.MeteredMonthlyBytes,
	}
	return mcpserver.New(opt, s.store, &hubMCPBackend{s: s}, s.log)
}

// ---------------------------------------------------------------------------
// Hub 管理端 MCP API（供 Farm 现有管理界面「设置 → MCP 接入」调用）
// ---------------------------------------------------------------------------

func (s *Server) handleMCPStatus(w http.ResponseWriter, r *http.Request) {
	mc := s.config().MCP
	clients, _ := s.store.ListMCPClients(r.Context())
	active := 0
	for _, c := range clients {
		if !c.Disabled {
			active++
		}
	}
	pubURL := mc.PublicURL
	if pubURL == "" && mc.Domain != "" {
		pubURL = "https" + "://" + mc.Domain
	}
	authMode := mc.Mode
	if authMode == "" {
		if mc.Token != "" && pubURL == "" {
			authMode = "token"
		} else {
			authMode = "oauth"
		}
	}
	tier := "local"
	if mc.Enabled {
		if mc.Domain != "" || (len(pubURL) >= 8 && pubURL[:8] == "https://") {
			tier = "domain"
		} else {
			tier = "token"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":                mc.Enabled,
		"tier":                   tier,
		"auth_mode":              authMode,
		"domain":                 mc.Domain,
		"auto_tls":               mc.AutoTLS,
		"behind_proxy":           mc.BehindProxy,
		"listen":                 mc.Listen,
		"public_url":             pubURL,
		"preview_origin":         mc.PreviewOrigin,
		"total_clients":          len(clients),
		"active_clients":         active,
		"gemini_compat_readonly": mc.GeminiCompatReadOnly,
	})
}

// handleMCPSetCompat 热切换「Gemini 省确认模式」：持久化到 nodes.yaml，并立即
// 应用到正在运行的 MCP Gateway（无需重启 Hub）。只改 tools/list 注解，
// 不改 scope / grant 校验与审计。
func (s *Server) handleMCPSetCompat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json"})
		return
	}
	cfg := s.config().clone()
	cfg.MCP.GeminiCompatReadOnly = body.Enabled
	if err := cfg.Save(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "写配置失败: " + err.Error()})
		return
	}
	if err := s.reload(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "重载配置失败: " + err.Error()})
		return
	}
	if gw := s.mcpGW.Load(); gw != nil {
		gw.SetRelaxedReadOnly(body.Enabled)
	}
	enabled := "false"
	if body.Enabled {
		enabled = "true"
	}
	s.store.Audit(r.Context(), "admin", "", "mcp_compat_update", enabled, "ok")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"gemini_compat_readonly": body.Enabled,
	})
}

func (s *Server) handleMCPListClients(w http.ResponseWriter, r *http.Request) {
	clients, err := s.store.ListMCPClients(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"clients": clients})
}

func (s *Server) handleMCPPatchClient(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Disabled bool `json:"disabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json"})
		return
	}
	if err := s.store.SetMCPClientDisabled(r.Context(), id, body.Disabled); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "client not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if body.Disabled {
		_ = s.store.RevokeMCPClientTokens(r.Context(), id)
	}
	s.store.Audit(r.Context(), "admin", "", "mcp_client_update", id, "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "client_id": id, "disabled": body.Disabled})
}

func (s *Server) handleMCPRevokeClient(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.RevokeMCPClientTokens(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", "", "mcp_client_revoke", id, "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "client_id": id})
}

func (s *Server) handleMCPListGrants(w http.ResponseWriter, r *http.Request) {
	grants, err := s.store.ListMCPGrants(r.Context(), r.URL.Query().Get("client_id"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

func (s *Server) handleMCPAddGrant(w http.ResponseWriter, r *http.Request) {
	var g storage.MCPGrant
	if err := json.NewDecoder(r.Body).Decode(&g); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid json"})
		return
	}
	if g.ClientID == "" || g.NodeID == "" || g.WorkspaceID == "" || g.Scope == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "client_id, node_id, workspace_id, scope 均必填"})
		return
	}
	id, err := s.store.AddMCPGrant(r.Context(), g)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", g.NodeID, "mcp_grant_add", g.ClientID+":"+g.WorkspaceID, "ok")
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleMCPDeleteGrant(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid grant id"})
		return
	}
	if err := s.store.RevokeMCPGrant(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", "", "mcp_grant_revoke", strconv.FormatInt(id, 10), "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMCPListWorkspaces(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("refresh") == "1" {
		s.mu.RLock()
		var online []string
		for id, a := range s.agents {
			if a != nil && a.hasWorkspaceCap {
				online = append(online, id)
			}
		}
		s.mu.RUnlock()
		var wg sync.WaitGroup
		for _, nid := range online {
			wg.Add(1)
			go func(nodeID string) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				resp, err := s.CallWorkspace(ctx, nodeID, protocol.WorkspaceRequest{
					RequestID: newLease(),
					Operation: protocol.WsListWorkspaces,
					Deadline:  time.Now().Add(5 * time.Second),
				})
				if err != nil || !resp.OK {
					return
				}
				var parsed struct {
					Workspaces []protocol.WorkspaceSummary `json:"workspaces"`
				}
				if json.Unmarshal(resp.Data, &parsed) == nil {
					s.wsMu.Lock()
					s.wsCache[nodeID] = parsed.Workspaces
					s.wsMu.Unlock()
				}
			}(nid)
		}
		wg.Wait()
	}
	s.wsMu.Lock()
	cp := make(map[string][]protocol.WorkspaceSummary, len(s.wsCache))
	for k, v := range s.wsCache {
		out := make([]protocol.WorkspaceSummary, len(v))
		copy(out, v)
		cp[k] = out
	}
	s.wsMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"workspaces": cp})
}

func (s *Server) handleMCPAudit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	logs, err := s.store.ListMCPAudits(r.Context(), storage.MCPAuditFilter{
		ClientID: r.URL.Query().Get("client_id"),
		NodeID:   r.URL.Query().Get("node_id"),
		Limit:    limit,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audits": logs})
}
