package hub

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

// metricsResponse 是 /v1/metrics 的响应。字段只增不改，方便外部直接吃 JSON。
type metricsResponse struct {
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

// handleMetrics 汇总 hub 自身的运行指标：任务分布、节点在线数、库大小、磁盘余量。
// 不引入 Prometheus 依赖，JSON 足够 `farm metrics` 和外部探针消费。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	jobs, err := s.store.CountJobsByStatus(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	online := 0
	for _, n := range nodes {
		if n.ConnStatus == protocol.Online {
			online++
		}
	}
	auditRows, _ := s.store.CountAudit(ctx)
	var dbSize int64
	if fi, err := os.Stat(filepath.Join(s.config().StateDir, "farm.db")); err == nil {
		dbSize = fi.Size()
	}
	free, _ := freeDiskMB(s.config().StateDir)

	writeJSON(w, http.StatusOK, metricsResponse{
		Hub:         r.Host,
		UptimeSec:   int64(time.Since(s.started).Seconds()),
		Goroutines:  runtime.NumGoroutine(),
		NodesTotal:  len(nodes),
		NodesOnline: online,
		Jobs:        jobs,
		AuditRows:   auditRows,
		DBSizeBytes: dbSize,
		DiskFreeMB:  free,
	})
}

type auditResponse struct {
	Rows       []storage.AuditRecord `json:"rows"`
	NextBefore int64                 `json:"next_before,omitempty"`
}

// handleAudit 分页读审计。游标是 id（倒序），不用 offset，翻页期间新写入不会导致重复/漏行。
func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := storage.AuditFilter{
		Caller: q.Get("caller"),
		NodeID: q.Get("node"),
		Action: q.Get("action"),
	}
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			f.Limit = n
		}
	}
	if v := q.Get("before"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			f.BeforeID = n
		}
	}
	for _, kv := range []struct {
		key string
		dst *time.Time
	}{{"since", &f.Since}, {"until", &f.Until}} {
		if v := q.Get(kv.key); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: kv.key + " 必须是 RFC3339 时间"})
				return
			}
			*kv.dst = t
		}
	}
	rows, err := s.store.ListAudit(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	resp := auditResponse{Rows: rows}
	if len(rows) > 0 {
		resp.NextBefore = rows[len(rows)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}
