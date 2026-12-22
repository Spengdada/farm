package hub

import (
	"context"
	"math"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// 心跳仍然 15 秒一次，但数据库里的动态指标不需要每次都落盘：
//   - seen 留在内存里，调度判定和节点列表用「内存 seen 与 DB last_seen 的较大值」；
//   - 只有指标明显变化、eligible 变化，或距离上次落库已过 heartbeatDBInterval 才写 DB。
//
// 这样 14 台节点从每分钟 56 次 UPDATE 降到约 14 次，同时在线判断不会变得迟钝。
const heartbeatDBInterval = 60 * time.Second

type agentLiveness struct {
	seen     time.Time
	metrics  protocol.Metrics
	eligible bool
	wrote    time.Time
}

func metricsSignificantChange(a, b protocol.Metrics) bool {
	if math.Abs(a.CPUPct-b.CPUPct) >= 10 {
		return true
	}
	if absInt64(a.RAMAvailM-b.RAMAvailM) >= 64 {
		return true
	}
	return absInt64(a.DiskAvailM-b.DiskAvailM) >= 256
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// noteHeartbeat 记录一次心跳，并按需落库。调用方是连接的读循环，不能阻塞太久。
func (s *Server) noteHeartbeat(ctx context.Context, nodeID string, m protocol.Metrics, elig bool) error {
	now := time.Now()
	s.liveMu.Lock()
	st := s.live[nodeID]
	if st == nil {
		st = &agentLiveness{}
		s.live[nodeID] = st
	}
	write := st.wrote.IsZero() || st.eligible != elig || metricsSignificantChange(st.metrics, m) ||
		now.Sub(st.wrote) >= heartbeatDBInterval
	st.seen = now
	st.metrics = m
	st.eligible = elig
	s.liveMu.Unlock()
	if !write {
		return nil
	}
	if err := s.store.UpdateMetrics(ctx, nodeID, m, elig); err != nil {
		return err
	}
	s.liveMu.Lock()
	if cur := s.live[nodeID]; cur == st {
		cur.wrote = now
	}
	s.liveMu.Unlock()
	return nil
}

// applyLive 用内存中的最新心跳补全 DB 读出的节点视图。
// 调度判断（stale / CPU / RAM）和 /v1/nodes 的展示都用得到。
func (s *Server) applyLive(v *protocol.NodeView) {
	s.liveMu.Lock()
	st := s.live[v.NodeID]
	if st != nil {
		if st.seen.After(v.LastSeenAt) {
			v.LastSeenAt = st.seen
		}
		v.CPUPct = st.metrics.CPUPct
		v.RAMAvailM = st.metrics.RAMAvailM
		v.DiskAvailM = st.metrics.DiskAvailM
		v.Eligible = st.eligible
	}
	s.liveMu.Unlock()
}

func (s *Server) forgetLive(nodeID string) {
	s.liveMu.Lock()
	delete(s.live, nodeID)
	s.liveMu.Unlock()
}

func (s *Server) getNodeView(ctx context.Context, nodeID string) (protocol.NodeView, error) {
	v, err := s.store.GetNode(ctx, nodeID)
	if err == nil {
		s.applyLive(&v)
	}
	return v, err
}
