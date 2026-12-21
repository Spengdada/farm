package hub

import (
	"context"
	"fmt"
	"net/http"

	"github.com/spengdada/farm/internal/protocol"
)

// DispatchStatus 是 /v1/dispatch 的返回，也嵌进 UI 的 overview。
type DispatchStatus struct {
	State   string `json:"state"`
	Queued  int    `json:"queued"`
	Running int    `json:"running"`
}

func (s *Server) dispatchStatus(ctx context.Context) (DispatchStatus, error) {
	q, r, err := s.store.PoolBacklog(ctx)
	if err != nil {
		return DispatchStatus{}, err
	}
	return DispatchStatus{State: s.config().DispatchState, Queued: q, Running: r}, nil
}

func (s *Server) handleDispatchStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.dispatchStatus(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// dispatchActionReq 的 action 只接受 on / off。
// off 不是立刻停：先进入 draining，存量池任务跑完后由 maybeFinishDrain 转到 off。
type dispatchActionReq struct {
	Action string `json:"action"`
}

func (s *Server) handleDispatchAction(w http.ResponseWriter, r *http.Request) {
	var req dispatchActionReq
	if err := jsonDecode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "bad json: " + err.Error()})
		return
	}
	switch req.Action {
	case "on", "off":
	default:
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "action 只能是 on / off"})
		return
	}
	target := req.Action
	if req.Action == "off" {
		target = DispatchDraining
	}
	if err := s.setDispatchState(r.Context(), target); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	// 没有存量池任务时，draining 可以直接落到 off。
	s.maybeFinishDrain(r.Context())
	st, err := s.dispatchStatus(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.store.Audit(r.Context(), "cli", "", "dispatch_state", st.State, "ok")
	writeJSON(w, http.StatusOK, st)
}

// setDispatchState 落盘并热重载。调用方负责审计。
func (s *Server) setDispatchState(ctx context.Context, state string) error {
	if state != DispatchOn && state != DispatchDraining && state != DispatchOff {
		return fmt.Errorf("非法 dispatch_state %q", state)
	}
	cfg := s.config().clone()
	if cfg.DispatchState == state {
		return nil
	}
	cfg.DispatchState = state
	if err := cfg.Save(); err != nil {
		return fmt.Errorf("保存 dispatch_state 失败: %w", err)
	}
	if err := s.reload(); err != nil {
		return fmt.Errorf("重载 dispatch_state 失败: %w", err)
	}
	s.log.Info("任务分摊状态变更", "state", state)
	return nil
}

// poolDispatchBlocked 在提交入口判断：池任务是否允许现在进来。
// 定点 --node 永远不受影响；这是“分摊开关”不是“总开关”。
func (s *Server) poolDispatchBlocked(ctx context.Context) (bool, string) {
	state := s.config().DispatchState
	if state == DispatchOn {
		return false, ""
	}
	q, r, err := s.store.PoolBacklog(ctx)
	if err != nil {
		return true, "任务分摊已关闭；读取存量任务失败: " + err.Error()
	}
	if state == DispatchDraining {
		return true, fmt.Sprintf("任务分摊正在关闭：剩余 %d 个池任务跑完后自动关闭；定点 --node 不受影响", q+r)
	}
	return true, "任务分摊已关闭；定点 --node 仍可执行"
}

// maybeFinishDrain 在每次任务终态和 dispatchLoop 里调用。
// 只有 draining 且池任务归零时才转 off，保证“原先分摊任务完成后才关闭”。
func (s *Server) maybeFinishDrain(ctx context.Context) {
	if s.config().DispatchState != DispatchDraining {
		return
	}
	q, r, err := s.store.PoolBacklog(ctx)
	if err != nil || q+r > 0 {
		return
	}
	if err := s.setDispatchState(ctx, DispatchOff); err != nil {
		s.log.Warn("关闭任务分摊失败", "error", err)
		return
	}
	s.store.Audit(ctx, "hub", "", "dispatch_state", DispatchOff, "ok")
}
