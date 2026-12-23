package ui

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

func (s *server) handleMCPStatus(w http.ResponseWriter, r *http.Request) {
	out, err := s.cli().MCPStatus(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到 MCP 状态："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPClients(w http.ResponseWriter, r *http.Request) {
	out, err := s.cli().MCPClients(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到 MCP 客户端列表："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPClientToggle(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少 client_id")
		return
	}
	var body struct {
		Disabled bool `json:"disabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "参数解析失败")
		return
	}
	out, err := s.cli().MCPSetClientDisabled(r.Context(), id, body.Disabled)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "更新客户端状态失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPClientRevoke(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少 client_id")
		return
	}
	out, err := s.cli().MCPRevokeClient(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "撤销令牌失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPGrants(w http.ResponseWriter, r *http.Request) {
	out, err := s.cli().MCPGrants(r.Context(), strings.TrimSpace(r.URL.Query().Get("client_id")))
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到授权列表："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPGrantAdd(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "参数解析失败")
		return
	}
	out, err := s.cli().MCPAddGrant(r.Context(), body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "新增授权失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *server) handleMCPGrantDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "非法授权 ID")
		return
	}
	if err := s.cli().MCPDeleteGrant(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadGateway, "撤销授权失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *server) handleMCPWorkspaces(w http.ResponseWriter, r *http.Request) {
	out, err := s.cli().MCPWorkspaces(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到工作区列表："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := queryInt(r, "limit", 50, 1, 200)
	out, err := s.cli().MCPAudit(r.Context(), strings.TrimSpace(q.Get("client_id")), strings.TrimSpace(q.Get("node_id")), limit)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到 MCP 审计日志："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}
