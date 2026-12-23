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
	// download 严格区分使用次数（max_uses，默认 3，上限 10）与累计字节额度（max_bytes）。
	// upload 保持单次原子授权；preview 允许有限次数隔离预览。
	maxUses := 1
	var maxBytes int64
	switch op {
	case "download":
		maxUses = 3
		if v, ok := args["max_uses"].(float64); ok && int(v) > 0 {
			maxUses = int(v)
			if maxUses > 10 {
				maxUses = 10
			}
		}
		maxBytes = maxSize * 4 // 会话总字节额度默认 4x max_size
		if maxBytes <= 0 {
			maxBytes = g.opt.MaxUploadBytes
		}
	case "upload":
		maxUses = 1
		maxBytes = maxSize
	case "preview":
		maxUses = 10
		maxBytes = 0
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
		MaxBytes:     maxBytes,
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

const (
	minTransferTimeout = 30 * time.Second
	maxTransferTimeout = 5 * time.Minute
	assumedBytesPerSec = 512 << 10 // 按 0.5 MiB/s 保守估算大文件传输耗时
)

// transferTimeout 根据预计传输大小动态计算超时，避免大文件被固定 30s 提前中断。
func transferTimeout(sizeBytes int64) time.Duration {
	if sizeBytes <= 0 {
		return minTransferTimeout
	}
	est := time.Duration(sizeBytes/assumedBytesPerSec+1) * time.Second
	d := minTransferTimeout + est
	if d > maxTransferTimeout {
		return maxTransferTimeout
	}
	return d
}

// parseBoundedRangeLen 仅在 Range 头明确给出了有界长度时返回字节数（用于读取前预占额度）。
func parseBoundedRangeLen(rangeHdr string) (int64, bool) {
	if rangeHdr == "" || !strings.HasPrefix(rangeHdr, "bytes=") {
		return 0, false
	}
	spec := strings.TrimPrefix(rangeHdr, "bytes=")
	if idx := strings.IndexByte(spec, ','); idx >= 0 {
		spec = spec[:idx]
	}
	parts := strings.SplitN(strings.TrimSpace(spec), "-", 2)
	if len(parts) != 2 {
		return 0, false
	}
	if parts[0] == "" {
		suffix, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || suffix <= 0 {
			return 0, false
		}
		return suffix, true
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 || parts[1] == "" {
		return 0, false
	}
	end, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || end < start {
		return 0, false
	}
	return end - start + 1, true
}

const (
	resNone = iota
	resReserved
	resCommitted
	resReleased
)

// byteReservation 保证每一次额度预占只能完成一次状态转换（RESERVED → COMMITTED | RELEASED），
// 防止重复结算或重复退款。
type byteReservation struct {
	state    int
	reserved int64
	commitFn func(reserved, actual int64)
}

func (r *byteReservation) reserve(amount int64, fn func(reserved, actual int64)) {
	r.state = resReserved
	r.reserved = amount
	r.commitFn = fn
}

func (r *byteReservation) commit(actual int64) {
	if r.state != resReserved {
		return
	}
	r.state = resCommitted
	if r.commitFn != nil {
		r.commitFn(r.reserved, actual)
	}
}

func (r *byteReservation) release() {
	if r.state != resReserved {
		return
	}
	r.state = resReleased
	if r.commitFn != nil {
		r.commitFn(r.reserved, 0)
	}
}

// handleDownload 处理 GET/HEAD /dl/{token}。
// HEAD 不读取文件内容、不消耗次数与流量；
// GET 在调用 WorkspaceCall 之前按保守上限（max_size）原子预占 4G 流量与授权字节额度，
// 读取完成后按真实传输方向分别结算：Agent→Hub 结算 4G 主额度，Hub→Client 结算下载会话字节额度。
func (g *Gateway) handleDownload(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if tok == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	tokenHash := storage.HashMCPToken(tok)
	// 先校验授权有效性（不扣减次数）。
	capEntry, err := g.store.GetMCPFileCap(r.Context(), tokenHash, "download")
	if err != nil {
		http.Error(w, "下载会话无效、已过期或已达使用次数上限", http.StatusForbidden)
		return
	}

	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, path.Base(capEntry.RelativePath)))
	w.Header().Set("Cache-Control", "no-store")
	if capEntry.FileHash != "" {
		w.Header().Set("ETag", `"`+capEntry.FileHash+`"`)
		w.Header().Set("X-Farm-Sha256", capEntry.FileHash)
	}

	// HEAD 请求只返回元数据，不得触发完整文件读取，也不消耗使用次数和 4G 流量额度。
	// 当前架构不额外查询文件大小，因此不伪造 Content-Length。
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	rel, ok := g.acquireTransferForNode(w, capEntry.NodeID)
	if !ok {
		return
	}
	defer rel()

	maxSize := capEntry.MaxSize
	if maxSize <= 0 || maxSize > g.opt.MaxUploadBytes {
		maxSize = g.opt.MaxUploadBytes
	}
	metered := g.backend.IsMeteredNode(capEntry.NodeID)

	// 原子预占一次下载使用次数，防止并发请求突破 max_uses。
	capEntry, err = g.store.UseMCPFileCap(r.Context(), tokenHash, "download")
	if err != nil {
		http.Error(w, "下载会话无效、已过期或已达使用次数上限", http.StatusForbidden)
		return
	}
	useCommitted := false
	defer func() {
		if !useCommitted {
			_ = g.store.ReleaseMCPFileCapUse(context.Background(), capEntry.ID)
		}
	}()

	// 客户端方向的下载会话字节额度预占上限（Range 有界时取 min(rangeLen, maxSize)）。
	rangeHdr := r.Header.Get("Range")
	capReserveAmt := maxSize
	if boundedLen, isBounded := parseBoundedRangeLen(rangeHdr); isBounded && boundedLen < capReserveAmt {
		capReserveAmt = boundedLen
	}

	var capRes, quotaRes byteReservation
	var dayKey, monthKey string

	// 1. 读取前原子预占下载会话字节额度（Hub→Client）。
	if err := g.store.ReserveMCPFileCapBytes(r.Context(), capEntry.ID, capReserveAmt); err != nil {
		if errors.Is(err, storage.ErrCapLimit) {
			http.Error(w, "下载会话字节额度不足", http.StatusTooManyRequests)
			return
		}
		http.Error(w, "下载会话无效或已过期", http.StatusForbidden)
		return
	}
	capRes.reserve(capReserveAmt, func(reserved, actual int64) {
		_ = g.store.CommitMCPFileCapBytes(context.Background(), capEntry.ID, reserved, actual)
	})
	defer capRes.release()

	// 2. 4G 计费节点：由于 WorkspaceCall(WsReadFile) 始终返回完整文件，
	// 必须在调用前按单文件安全上限（maxSize）保守预占 Agent→Hub 流量，
	// 不得用 1 字节或 Range 长度代替。
	if metered {
		dayKey, monthKey, err = g.tryReserveTransfer(r.Context(), capEntry.NodeID, maxSize)
		if err != nil {
			http.Error(w, "4G 计费节点流量配额不足", http.StatusTooManyRequests)
			return
		}
		quotaRes.reserve(maxSize, func(reserved, actual int64) {
			if delta := actual - reserved; delta != 0 {
				_ = g.store.AdjustTransferBytes(context.Background(), capEntry.NodeID, dayKey, monthKey, delta)
			}
		})
	}
	defer quotaRes.release()

	dlTimeout := transferTimeout(maxSize)
	// 动态放宽当前下载连接的 HTTP 写超时，避免大文件被服务器默认 120s 写超时提前中断。
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(dlTimeout))

	wsCtx, wsCancel := context.WithTimeout(r.Context(), dlTimeout)
	defer wsCancel()

	resp, err := g.backend.WorkspaceCall(wsCtx, capEntry.NodeID, protocol.WorkspaceRequest{
		RequestID:    newRandomToken(8),
		Operation:    protocol.WsReadFile,
		WorkspaceID:  capEntry.WorkspaceID,
		RelativePath: capEntry.RelativePath,
		Deadline:     time.Now().Add(dlTimeout),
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

	// Agent→Hub 流量已实际发生：立即按完整文件字节数结算 4G 主额度并记录 :w2h 方向指标（不重复统计）。
	if metered {
		g.recordLegBytes(context.Background(), capEntry.NodeID, "w2h", w2hBytes)
		quotaRes.commit(w2hBytes)
	}

	// 单文件大小最终校验：超过 MaxSize 拒绝返回文件（客户端字节额度由 defer 释放）。
	if maxSize > 0 && w2hBytes > maxSize {
		http.Error(w, fmt.Sprintf("目标文件超过单文件大小上限 %d 字节", maxSize), http.StatusRequestEntityTooLarge)
		return
	}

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

	cw := &countingResponseWriter{ResponseWriter: w}
	http.ServeContent(cw, r, path.Base(capEntry.RelativePath), time.Now(), bytes.NewReader(data))

	// 响应已写出，提交使用次数并按实际发送给客户端的字节结算下载会话额度（多退少补）。
	useCommitted = true
	if metered {
		g.recordLegBytes(context.Background(), capEntry.NodeID, "h2c", cw.written)
	}
	capRes.commit(cw.written)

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
	limit := capEntry.MaxSize
	if limit <= 0 || limit > g.opt.MaxUploadBytes {
		limit = g.opt.MaxUploadBytes
	}
	// 根据 Content-Length 提前拒绝超大请求，不占用并发名额、不消耗授权。
	if r.ContentLength > limit {
		http.Error(w, fmt.Sprintf("文件超过上传上限 %d 字节", limit), http.StatusRequestEntityTooLarge)
		return
	}
	rel, ok := g.acquireTransferForNode(w, capEntry.NodeID)
	if !ok {
		return
	}
	defer rel()
	// 获取并发名额后原子预占一次性授权，防止并发重复使用；
	// 仅在真正写入成功后提交，预检或写入失败时释放预占以允许重试。
	capEntry, err = g.store.UseMCPFileCap(r.Context(), tokenHash, "upload")
	if err != nil {
		http.Error(w, "上传链接无效、已过期或已使用", http.StatusForbidden)
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = g.store.ReleaseMCPFileCapUse(context.Background(), capEntry.ID)
		}
	}()
	// 动态放宽当前上传连接的 HTTP 读超时，避免大文件被服务器默认 60s 读超时提前中断。
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(transferTimeout(limit)))

	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		http.Error(w, "读取上传内容失败", http.StatusBadRequest)
		return
	}
	if int64(len(data)) > limit {
		http.Error(w, fmt.Sprintf("文件超过上传上限 %d 字节", limit), http.StatusRequestEntityTooLarge)
		return
	}
	metered := g.backend.IsMeteredNode(capEntry.NodeID)
	var dayKey, monthKey string
	var quotaRes byteReservation
	if metered {
		dayKey, monthKey, err = g.tryReserveTransfer(r.Context(), capEntry.NodeID, int64(len(data)))
		if err != nil {
			http.Error(w, "4G 计费节点流量配额不足", http.StatusTooManyRequests)
			return
		}
		quotaRes.reserve(int64(len(data)), func(reserved, actual int64) {
			if delta := actual - reserved; delta != 0 {
				_ = g.store.AdjustTransferBytes(context.Background(), capEntry.NodeID, dayKey, monthKey, delta)
			}
		})
	}
	defer quotaRes.release()

	ulTimeout := transferTimeout(int64(len(data)))
	wsCtx, wsCancel := context.WithTimeout(r.Context(), ulTimeout)
	defer wsCancel()
	argsBytes, _ := json.Marshal(map[string]any{"content": string(data)})
	resp, err := g.backend.WorkspaceCall(wsCtx, capEntry.NodeID, protocol.WorkspaceRequest{
		RequestID:    newRandomToken(8),
		Operation:    protocol.WsWriteFile,
		WorkspaceID:  capEntry.WorkspaceID,
		RelativePath: capEntry.RelativePath,
		Args:         argsBytes,
		Deadline:     time.Now().Add(ulTimeout),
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
	committed = true
	if metered {
		g.recordLegBytes(context.Background(), capEntry.NodeID, "h2w", int64(len(data)))
		quotaRes.commit(int64(len(data)))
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

	pvTimeout := transferTimeout(capEntry.MaxSize)
	wsCtx, wsCancel := context.WithTimeout(r.Context(), pvTimeout)
	defer wsCancel()
	resp, err := g.backend.WorkspaceCall(wsCtx, capEntry.NodeID, protocol.WorkspaceRequest{
		RequestID:    newRandomToken(8),
		Operation:    protocol.WsReadFile,
		WorkspaceID:  capEntry.WorkspaceID,
		RelativePath: capEntry.RelativePath,
		Deadline:     time.Now().Add(pvTimeout),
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
