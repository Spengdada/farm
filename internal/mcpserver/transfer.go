package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

// countingResponseWriter 按实际写出字节数统计流量（用于 Range 与中断后的精准计费）。
type countingResponseWriter struct {
	http.ResponseWriter
	written int64
}

func (w *countingResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.written += int64(n)
	return n, err
}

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
	// download 使用短时会话（允许同会话多次 Range 请求），max_uses 记录会话字节预算；
	// upload 仍保持单次原子授权。
	maxUses := 1
	if op == "preview" {
		maxUses = 10
	} else if op == "download" {
		maxUses = int(maxSize * 4) // 会话总字节额度默认 4x max_size
		if maxUses <= 0 {
			maxUses = int(g.opt.MaxUploadBytes)
		}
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

func (g *Gateway) tryReserveTransfer(ctx context.Context, nodeID string, n int64) (dayKey, monthKey string, err error) {
	now := time.Now().UTC()
	dayKey = now.Format("2006-01-02")
	monthKey = now.Format("2006-01")
	err = g.store.TryReserveTransferBytes(ctx, nodeID, dayKey, monthKey, n, g.opt.MeteredDailyBytes, g.opt.MeteredMonthlyBytes)
	return dayKey, monthKey, err
}

func (g *Gateway) acquireTransferForNode(w http.ResponseWriter, nodeID string) (func(), bool) {
	select {
	case g.transferSem <- struct{}{}:
	default:
		http.Error(w, "并发文件传输已达上限，请稍后重试", http.StatusTooManyRequests)
		return nil, false
	}
	if nodeID != "" && g.backend.IsMeteredNode(nodeID) {
		select {
		case g.meteredSem <- struct{}{}:
			return func() {
				<-g.meteredSem
				<-g.transferSem
			}, true
		default:
			<-g.transferSem
			http.Error(w, "4G 计费节点并发传输已达上限，请稍后重试", http.StatusTooManyRequests)
			return nil, false
		}
	}
	return func() { <-g.transferSem }, true
}

func (g *Gateway) recordLegBytes(ctx context.Context, nodeID, leg string, n int64) {
	if n <= 0 {
		return
	}
	now := time.Now().UTC()
	_ = g.store.AddTransferBytes(ctx, nodeID, now.Format("2006-01-02")+":"+leg, n)
	_ = g.store.AddTransferBytes(ctx, nodeID, now.Format("2006-01")+":"+leg, n)
}

// handleDownload 处理 GET/HEAD /dl/{token}。
// 支持短时会话多段 Range 请求，并严格区分 Worker→Hub 与 Hub→Client 两段实际流量口径。
func (g *Gateway) handleDownload(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if tok == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	// 会话型校验：同一授权允许多个 Range 请求与 HEAD 探测。
	capEntry, err := g.store.GetMCPFileCap(r.Context(), storage.HashMCPToken(tok), "download")
	if err != nil {
		http.Error(w, "下载会话无效或已过期", http.StatusForbidden)
		return
	}

	rel, ok := g.acquireTransferForNode(w, capEntry.NodeID)
	if !ok {
		return
	}
	defer rel()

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
	w2hBytes := int64(len(data))
	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])
	etag := `"` + shaHex + `"`

	// 校验文件在会话期间未发生静默替换
	if capEntry.FileHash != "" && capEntry.FileHash != shaHex {
		http.Error(w, "目标文件已变化，请重新创建下载链接", http.StatusConflict)
		return
	}

	w.Header().Set("ETag", etag)
	w.Header().Set("X-Farm-Sha256", shaHex)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, path.Base(capEntry.RelativePath)))
	w.Header().Set("Cache-Control", "no-store")

	metered := g.backend.IsMeteredNode(capEntry.NodeID)
	// 如实记录 Worker→Hub 实际传输字节（即使客户端发的是 Range 或 HEAD，
	// 只要 Worker 经 WorkspaceCall 把文件送到了 Hub，就必须记入 w2h 口径）。
	if metered {
		g.recordLegBytes(context.Background(), capEntry.NodeID, "w2h", w2hBytes)
	}

	// HEAD 请求不消耗客户端下载字节额度。
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		return
	}

	// 计算本次预计发送字节（Range 精准估算），并发原子预占 4G 配额。
	expectedBytes := estimateRangeBytes(r.Header.Get("Range"), w2hBytes)
	var dayKey, monthKey string
	if metered {
		dayKey, monthKey, err = g.tryReserveTransfer(r.Context(), capEntry.NodeID, expectedBytes)
		if err != nil {
			http.Error(w, "4G 计费节点流量配额不足", http.StatusTooManyRequests)
			return
		}
	}

	cw := &countingResponseWriter{ResponseWriter: w}
	http.ServeContent(cw, r, path.Base(capEntry.RelativePath), time.Now(), bytes.NewReader(data))

	// 按实际写出字节修正 4G 流量统计与 Hub→Client 口径。
	if metered {
		g.recordLegBytes(context.Background(), capEntry.NodeID, "h2c", cw.written)
		delta := cw.written - expectedBytes
		if delta != 0 {
			_ = g.store.AdjustTransferBytes(context.Background(), capEntry.NodeID, dayKey, monthKey, delta)
		}
	}
	if cw.written > 0 {
		if berr := g.store.AddMCPFileCapBytes(context.Background(), capEntry.ID, cw.written, int64(capEntry.MaxUses)); errors.Is(berr, storage.ErrCapLimit) {
			_ = g.store.RevokeMCPFileCap(context.Background(), capEntry.ID)
		}
	}
	g.store.AddMCPAudit(context.Background(), storage.MCPAuditLog{
		UserID:      capEntry.UserID,
		ClientID:    capEntry.ClientID,
		NodeID:      capEntry.NodeID,
		WorkspaceID: capEntry.WorkspaceID,
		ToolName:    "transfer",
		Operation:   "download",
		Result:      "ok",
	})
}

func estimateRangeBytes(rangeHdr string, total int64) int64 {
	if rangeHdr == "" || !strings.HasPrefix(rangeHdr, "bytes=") {
		return total
	}
	spec := strings.TrimPrefix(rangeHdr, "bytes=")
	if idx := strings.IndexByte(spec, ','); idx >= 0 {
		spec = spec[:idx]
	}
	parts := strings.SplitN(strings.TrimSpace(spec), "-", 2)
	if len(parts) != 2 {
		return total
	}
	if parts[0] == "" {
		suffix, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || suffix <= 0 {
			return total
		}
		if suffix > total {
			return total
		}
		return suffix
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 || start >= total {
		return total
	}
	if parts[1] == "" {
		return total - start
	}
	end, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || end < start {
		return total
	}
	if end >= total {
		end = total - 1
	}
	return end - start + 1
}

// handleUpload 处理 PUT/POST /ul/{token}，绑定具体节点/工作区/路径与大小限制。
func (g *Gateway) handleUpload(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if tok == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	tokenHash := storage.HashMCPToken(tok)
	// 先校验授权有效性（不消费），避免并发受限时白白消耗一次性上传授权。
	capEntry, err := g.store.GetMCPFileCap(r.Context(), tokenHash, "upload")
	if err != nil {
		http.Error(w, "上传链接无效、已过期或已使用", http.StatusForbidden)
		return
	}
	rel, ok := g.acquireTransferForNode(w, capEntry.NodeID)
	if !ok {
		return
	}
	defer rel()
	// 获取并发名额后再原子消费一次性授权；若消费失败，defer rel() 自动释放名额。
	capEntry, err = g.store.UseMCPFileCap(r.Context(), tokenHash, "upload")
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
		if _, _, err := g.tryReserveTransfer(r.Context(), capEntry.NodeID, int64(len(data))); err != nil {
			http.Error(w, "4G 计费节点流量配额不足", http.StatusTooManyRequests)
			return
		}
		g.recordLegBytes(context.Background(), capEntry.NodeID, "h2w", int64(len(data)))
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
		g.store.AddMCPAudit(context.Background(), storage.MCPAuditLog{
			UserID:      capEntry.UserID,
			ClientID:    capEntry.ClientID,
			NodeID:      capEntry.NodeID,
			WorkspaceID: capEntry.WorkspaceID,
			ToolName:    "transfer",
			Operation:   "upload",
			Result:      "error",
			ErrorCode:   resp.ErrorCode,
		})
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	sum := sha256.Sum256(data)
	g.store.AddMCPAudit(context.Background(), storage.MCPAuditLog{
		UserID:      capEntry.UserID,
		ClientID:    capEntry.ClientID,
		NodeID:      capEntry.NodeID,
		WorkspaceID: capEntry.WorkspaceID,
		ToolName:    "transfer",
		Operation:   "upload",
		Result:      "ok",
	})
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
	tokenHash := storage.HashMCPToken(tok)
	// 先校验授权有效性（不扣减次数），避免并发受限时消耗预览次数。
	capEntry, err := g.store.GetMCPFileCap(r.Context(), tokenHash, "preview")
	if err != nil {
		http.Error(w, "预览链接无效、已过期或超出使用次数", http.StatusForbidden)
		return
	}
	rel, ok := g.acquireTransferForNode(w, capEntry.NodeID)
	if !ok {
		return
	}
	defer rel()
	// 获取并发名额后再原子扣减预览次数；若失败，defer rel() 自动释放名额。
	capEntry, err = g.store.UseMCPFileCap(r.Context(), tokenHash, "preview")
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
