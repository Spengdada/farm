package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func (g *Gateway) createFileLinkTool(
	r *http.Request,
	auth *authContext,
	op, nodeID, wsID, relPath string,
	args map[string]any,
	audit func(op, result, errCode string),
) map[string]any {
	if nodeID == "" || wsID == "" || relPath == "" {
		return textResult("缺少 node_id、workspace_id 或 path", true)
	}
	scope := "files:download"
	if op == "upload" {
		scope = "files:upload"
	}
	if !auth.hasGrant(nodeID, wsID, scope) {
		audit("create_"+op+"_link", "denied", "grant_denied")
		return textResult("无权创建该文件传输链接", true)
	}
	if g.backend.IsMeteredNode(nodeID) {
		if ok, reason := g.checkMeteredQuota(r.Context(), nodeID, 0); !ok {
			audit("create_"+op+"_link", "denied", "metered_limit")
			return textResult(reason, true)
		}
	}

	maxSize := g.opt.MaxUploadBytes
	if v, ok := args["max_size"].(float64); ok && int64(v) > 0 && int64(v) < maxSize {
		maxSize = int64(v)
	}
	maxUses := 3
	if op == "upload" {
		maxUses = 1
	} else if v, ok := args["max_uses"].(float64); ok && int(v) > 0 && int(v) <= 10 {
		maxUses = int(v)
	}

	rawTok := newRandomToken(24)
	exp := time.Now().Add(g.opt.FileLinkTTL)
	capEntry := storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(rawTok),
		ClientID:     auth.ClientID,
		UserID:       auth.UserID,
		NodeID:       nodeID,
		WorkspaceID:  wsID,
		Operation:    op,
		RelativePath: relPath,
		MaxSize:      maxSize,
		ExpiresAt:    exp,
		MaxUses:      maxUses,
	}
	if err := g.store.SaveMCPFileCap(r.Context(), capEntry); err != nil {
		audit("create_"+op+"_link", "error", "store_error")
		return textResult("创建传输授权失败", true)
	}

	base := g.baseURL(r)
	var prefix, key string
	switch op {
	case "download":
		prefix, key = "/dl/", "download_url"
	case "upload":
		prefix, key = "/ul/", "upload_url"
	case "preview":
		if g.opt.PreviewOrigin != "" {
			base = g.opt.PreviewOrigin
		}
		prefix, key = "/pv/", "preview_url"
	}

	audit("create_"+op+"_link", "ok", "")
	return textResult(map[string]any{
		key:          base + prefix + rawTok,
		"expires_in": int(g.opt.FileLinkTTL.Seconds()),
		"max_uses":   maxUses,
		"max_size":   maxSize,
	}, false)
}

func (g *Gateway) checkMeteredQuota(ctx context.Context, nodeID string, addBytes int64) (bool, string) {
	now := time.Now().UTC()
	dayKey := now.Format("2006-01-02")
	monthKey := now.Format("2006-01")
	dayUsed, _ := g.store.GetTransferBytes(ctx, nodeID, dayKey)
	monthUsed, _ := g.store.GetTransferBytes(ctx, nodeID, monthKey)
	if dayUsed+addBytes > g.opt.MeteredDailyBytes {
		return false, fmt.Sprintf("4G 计费节点今日传输已达上限 (%d MB)", g.opt.MeteredDailyBytes>>20)
	}
	if monthUsed+addBytes > g.opt.MeteredMonthlyBytes {
		return false, fmt.Sprintf("4G 计费节点本月传输已达上限 (%d MB)", g.opt.MeteredMonthlyBytes>>20)
	}
	return true, ""
}

func (g *Gateway) recordTransferBytes(ctx context.Context, nodeID string, n int64) {
	if n <= 0 {
		return
	}
	now := time.Now().UTC()
	_ = g.store.AddTransferBytes(ctx, nodeID, now.Format("2006-01-02"), n)
	_ = g.store.AddTransferBytes(ctx, nodeID, now.Format("2006-01"), n)
}

// handleDownload 处理 GET/HEAD /dl/{token}，支持 Range、ETag、过期与限次。
func (g *Gateway) handleDownload(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if tok == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	capEntry, err := g.store.UseMCPFileCap(r.Context(), storage.HashMCPToken(tok), "download")
	if err != nil {
		http.Error(w, "下载链接无效、已过期或超出使用次数", http.StatusForbidden)
		return
	}

	resp, err := g.backend.WorkspaceCall(r.Context(), capEntry.NodeID, protocol.WorkspaceRequest{
		RequestID:    newRandomToken(8),
		Operation:    protocol.WsReadFile,
		WorkspaceID:  capEntry.WorkspaceID,
		RelativePath: capEntry.RelativePath,
		Deadline:     time.Now().Add(30 * time.Second),
	})
	if err != nil || !resp.OK {
		http.Error(w, "读取目标文件失败", http.StatusBadGateway)
		return
	}
	var payload struct {
		Content string `json:"content"`
		SHA256  string `json:"sha256"`
	}
	if err := json.Unmarshal(resp.Data, &payload); err != nil {
		http.Error(w, "文件响应解析失败", http.StatusBadGateway)
		return
	}
	data := []byte(payload.Content)
	if g.backend.IsMeteredNode(capEntry.NodeID) {
		if ok, reason := g.checkMeteredQuota(r.Context(), capEntry.NodeID, int64(len(data))); !ok {
			http.Error(w, reason, http.StatusTooManyRequests)
			return
		}
		g.recordTransferBytes(r.Context(), capEntry.NodeID, int64(len(data)))
	}

	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Farm-Sha256", hex.EncodeToString(sum[:]))
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, path.Base(capEntry.RelativePath)))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, path.Base(capEntry.RelativePath), time.Now(), bytes.NewReader(data))
}

// handleUpload 处理 PUT/POST /ul/{token}，绑定具体节点/工作区/路径与大小限制。
func (g *Gateway) handleUpload(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if tok == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	capEntry, err := g.store.UseMCPFileCap(r.Context(), storage.HashMCPToken(tok), "upload")
	if err != nil {
		http.Error(w, "上传链接无效、已过期或已使用", http.StatusForbidden)
		return
	}
	limit := capEntry.MaxSize
	if limit <= 0 || limit > g.opt.MaxUploadBytes {
		limit = g.opt.MaxUploadBytes
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		http.Error(w, "读取上传内容失败", http.StatusBadRequest)
		return
	}
	if int64(len(data)) > limit {
		http.Error(w, fmt.Sprintf("文件超过上传上限 %d 字节", limit), http.StatusRequestEntityTooLarge)
		return
	}
	if g.backend.IsMeteredNode(capEntry.NodeID) {
		if ok, reason := g.checkMeteredQuota(r.Context(), capEntry.NodeID, int64(len(data))); !ok {
			http.Error(w, reason, http.StatusTooManyRequests)
			return
		}
		g.recordTransferBytes(r.Context(), capEntry.NodeID, int64(len(data)))
	}

	argsBytes, _ := json.Marshal(map[string]any{"content": string(data)})
	resp, err := g.backend.WorkspaceCall(r.Context(), capEntry.NodeID, protocol.WorkspaceRequest{
		RequestID:    newRandomToken(8),
		Operation:    protocol.WsWriteFile,
		WorkspaceID:  capEntry.WorkspaceID,
		RelativePath: capEntry.RelativePath,
		Args:         argsBytes,
		Deadline:     time.Now().Add(30 * time.Second),
	})
	if err != nil || !resp.OK {
		msg := "写入目标工作区失败"
		if resp.Error != "" {
			msg = resp.Error
		}
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	sum := sha256.Sum256(data)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"path":          capEntry.RelativePath,
		"bytes_written": len(data),
		"sha256":        hex.EncodeToString(sum[:]),
	})
}

// handlePreview 处理 GET /pv/{token}，强制沙箱 CSP 隔离，防止读取 Farm 管理凭证。
func (g *Gateway) handlePreview(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if tok == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	capEntry, err := g.store.UseMCPFileCap(r.Context(), storage.HashMCPToken(tok), "preview")
	if err != nil {
		http.Error(w, "预览链接无效、已过期或超出使用次数", http.StatusForbidden)
		return
	}

	resp, err := g.backend.WorkspaceCall(r.Context(), capEntry.NodeID, protocol.WorkspaceRequest{
		RequestID:    newRandomToken(8),
		Operation:    protocol.WsReadFile,
		WorkspaceID:  capEntry.WorkspaceID,
		RelativePath: capEntry.RelativePath,
		Deadline:     time.Now().Add(30 * time.Second),
	})
	if err != nil || !resp.OK {
		http.Error(w, "读取预览文件失败", http.StatusBadGateway)
		return
	}
	var payload struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(resp.Data, &payload); err != nil {
		http.Error(w, "解析失败", http.StatusBadGateway)
		return
	}

	ext := strings.ToLower(path.Ext(capEntry.RelativePath))
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		ct = "text/plain; charset=utf-8"
	}
	// 严格安全隔离头：sandbox 禁止脚本访问父源凭证与 Farm API。
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Security-Policy", "sandbox allow-styles; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none';")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(payload.Content))
}
