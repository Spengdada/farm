package hub

import (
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

	n, err := s.blob.PutFrom(jobID, r.Body, maxBlobBytes)
	if err != nil {
		if err == ErrBlobQuota {
			blobErr(w, http.StatusInsufficientStorage, err.Error())
			return
		}
		blobErr(w, http.StatusBadRequest, "写入失败: "+err.Error())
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
	r.Body = http.MaxBytesReader(w, r.Body, maxBlobBytes)
	n, err := s.blob.PutFrom(jobID, r.Body, maxBlobBytes)
	if err != nil {
		if err == ErrBlobQuota {
			blobErr(w, http.StatusInsufficientStorage, err.Error())
			return
		}
		blobErr(w, http.StatusBadRequest, "写入失败: "+err.Error())
		return
	}
	s.log.Info("HTTP 数据面上传", "node", nodeID, "job", jobID, "bytes", n)
	writeJSON(w, http.StatusOK, map[string]any{"job_id": jobID, "bytes": n})
}
