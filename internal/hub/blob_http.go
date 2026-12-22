package hub

import (
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
	"github.com/spengdada/farm/internal/secure"
)

// maxBlobBytes 是单个文件上限。2 GiB 与旧行为一致；
// 再大的东西属于 V2 的 zst + HTTP Range 范畴，不在 V1 硬撑。
const maxBlobBytes = 2 << 30

func blobErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, protocol.ErrorResponse{Error: msg})
}

// blobPutErr 把 blobStore.PutFrom 的错误映射成 HTTP 状态码。
func blobPutErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrBlobQuota):
		blobErr(w, http.StatusInsufficientStorage, err.Error())
	case errors.Is(err, ErrBlobTooLarge):
		blobErr(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, ErrBlobDigest):
		blobErr(w, http.StatusBadRequest, err.Error())
	default:
		blobErr(w, http.StatusBadRequest, "写入失败: "+err.Error())
	}
}

// declaredSHA 读取并校验 X-Farm-Sha256 头：空表示老客户端没带，非空必须是 64 位十六进制。
func declaredSHA(r *http.Request) (string, bool) {
	v := strings.TrimSpace(r.Header.Get("X-Farm-Sha256"))
	if v == "" {
		return "", true
	}
	if len(v) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(v); err != nil {
		return "", false
	}
	return v, true
}

// handleBlobPut 接收 CLI 上传的待推文件（fs put）。
func (s *Server) handleBlobPut(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	if !validJobID(jobID) {
		blobErr(w, http.StatusBadRequest, "job id 非法")
		return
	}
	if err := s.ensureDiskRoom(s.config().StateDir); err != nil {
		blobErr(w, http.StatusInsufficientStorage, err.Error())
		return
	}
	if r.ContentLength > maxBlobBytes {
		blobErr(w, http.StatusRequestEntityTooLarge, ErrBlobTooLarge.Error())
		return
	}
	wantSHA, ok := declaredSHA(r)
	if !ok {
		blobErr(w, http.StatusBadRequest, "X-Farm-Sha256 必须是 64 位十六进制 SHA-256")
		return
	}

	n, err := s.blob.PutFrom(jobID, r.Body, maxBlobBytes, wantSHA)
	if err != nil {
		blobPutErr(w, err)
		return
	}
	if j, jerr := s.store.GetJob(r.Context(), jobID); jerr == nil {
		go s.dispatch(j.TargetNode)
	}
	writeJSON(w, http.StatusOK, map[string]any{"job_id": jobID, "bytes": n})
}

// handleBlobGet 把 agent 上传的结果交给 CLI（fs get）。
func (s *Server) handleBlobGet(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	if !validJobID(jobID) {
		blobErr(w, http.StatusBadRequest, "job id 非法")
		return
	}
	f, err := os.Open(s.blob.Path(jobID))
	if err != nil {
		blobErr(w, http.StatusNotFound, "hub 上没有这个文件，任务可能还没跑完")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		blobErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	if _, err := io.Copy(w, f); err != nil {
		s.log.Warn("下发文件中断", "job", jobID, "err", err)
	}
}

// handleJobLog 返回任务的完整输出。
func (s *Server) handleJobLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validJobID(id) {
		blobErr(w, http.StatusBadRequest, "job id 非法")
		return
	}
	f, err := os.Open(s.OutputPath(id))
	if err != nil {
		blobErr(w, http.StatusNotFound, "这个任务没有输出文件")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err := redact.Copy(w, f); err != nil {
		s.log.Warn("下发任务日志中断", "job", id, "err", err)
	}
}

// handleAgentBlobPut 是 agent→hub 的数据面：`fs get` 的结果文件直接走 HTTP，
// 不再塞进 WebSocket 的 file_chunk 帧里。控制帧和心跳因此不会被大文件堵住。
// 认证用节点令牌（Authorization）+ 节点 id（X-Farm-Node），并要求该节点当前在线。
func (s *Server) handleAgentBlobPut(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	if !validJobID(jobID) {
		blobErr(w, http.StatusBadRequest, "job id 非法")
		return
	}
	nodeID := strings.TrimSpace(r.Header.Get("X-Farm-Node"))
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), protocol.BearerPrefix)
	nc, ok := s.config().Node(nodeID)
	if !ok || nc.Token == "" || !secure.Equal(nc.Token, tok) {
		blobErr(w, http.StatusUnauthorized, "节点令牌不对")
		return
	}
	s.mu.RLock()
	_, live := s.agents[nodeID]
	s.mu.RUnlock()
	if !live {
		blobErr(w, http.StatusConflict, "节点不在线，拒绝写盘")
		return
	}
	j, err := s.store.GetJob(r.Context(), jobID)
	if err != nil || j.TargetNode != nodeID || j.Kind != protocol.KindGet {
		blobErr(w, http.StatusNotFound, "没有这个取文件任务")
		return
	}
	if err := s.ensureDiskRoom(s.config().StateDir); err != nil {
		blobErr(w, http.StatusInsufficientStorage, err.Error())
		return
	}
	if r.ContentLength > maxBlobBytes {
		blobErr(w, http.StatusRequestEntityTooLarge, ErrBlobTooLarge.Error())
		return
	}
	wantSHA, ok := declaredSHA(r)
	if !ok {
		blobErr(w, http.StatusBadRequest, "X-Farm-Sha256 必须是 64 位十六进制 SHA-256")
		return
	}
	// 多放 1 字节：让 PutFrom 能区分「刚好到上限」和「超限」，而不是被悄悄截断。
	r.Body = http.MaxBytesReader(w, r.Body, maxBlobBytes+1)
	n, err := s.blob.PutFrom(jobID, r.Body, maxBlobBytes, wantSHA)
	if err != nil {
		blobPutErr(w, err)
		return
	}
	s.log.Info("HTTP 数据面上传", "node", nodeID, "job", jobID, "bytes", n)
	writeJSON(w, http.StatusOK, map[string]any{"job_id": jobID, "bytes": n})
}
