package hub

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
	"github.com/spengdada/farm/internal/storage"
)

// jsonDecode 读请求体，限制大小并拒绝未知字段。
func jsonDecode(w http.ResponseWriter, r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.store.ListNodes(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	now := time.Now()
	cfg := s.config()
	seen := make(map[string]struct{}, len(nodes))
	// 权限字段来自 nodes.yaml，DB 里不存 token。
	// 配置里已经没有的节点直接跳过：node rm 之后 DB 旧行不该继续挂在列表上。
	kept := nodes[:0]
	for i := range nodes {
		nc, ok := cfg.Node(nodes[i].NodeID)
		if !ok {
			continue
		}
		s.applyLive(&nodes[i])
		seen[nodes[i].NodeID] = struct{}{}
		nodes[i].Alias = nc.Alias
		nodes[i].Pools = nc.Pools
		nodes[i].Metered = nc.Metered
		nodes[i].MaxSlots = nc.MaxSlots
		nodes[i].AllowOverflow = nc.AllowOverflow
		nodes[i].Weight = nc.Weight
		nodes[i].DispatchStrength = nc.DispatchStrength
		nodes[i].EffectiveWeight = EffectiveWeight(nc, nodes[i])
		nodes[i].AllowedDirs = nc.AllowedDirs
		nodes[i].Note = nc.Note
		nodes[i].VIP = nc.VIP
		if nodes[i].ConnStatus == protocol.Online && stale(nodes[i], now, cfg.Thresholds()) {
			nodes[i].Stale = true
		}
		kept = append(kept, nodes[i])
	}
	nodes = kept
	// nodes 表那一行只在 agent 第一次 Hello 时才写。只按表列的话，刚登记、还没装
	// agent 的机器在 farm ls 里根本不存在——人会以为登记失败，于是重复 add。
	for _, id := range cfg.NodeIDs() {
		if _, ok := seen[id]; ok {
			continue
		}
		nv := protocol.NodeView{NodeID: id, ConnStatus: protocol.Offline, AdminState: protocol.AdminEnabled}
		if nc, ok := cfg.Node(id); ok {
			nv.Alias, nv.Pools, nv.Metered = nc.Alias, nc.Pools, nc.Metered
			nv.MaxSlots, nv.AllowOverflow = nc.MaxSlots, nc.AllowOverflow
			nv.Weight = nc.Weight
			nv.DispatchStrength = nc.DispatchStrength
			nv.EffectiveWeight = EffectiveWeight(nc, nv)
			nv.AllowedDirs, nv.Note = nc.AllowedDirs, nc.Note
			nv.VIP = nc.VIP
			nv.PendingSince = nc.CreatedAt
		}
		nodes = append(nodes, nv)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].NodeID < nodes[j].NodeID })
	writeJSON(w, http.StatusOK, nodes)
}

func (s *Server) handleDrain(w http.ResponseWriter, r *http.Request) {
	s.setAdmin(w, r, protocol.AdminDraining)
}
func (s *Server) handleUndrain(w http.ResponseWriter, r *http.Request) {
	s.setAdmin(w, r, protocol.AdminEnabled)
}
func (s *Server) handleDisable(w http.ResponseWriter, r *http.Request) {
	s.setAdmin(w, r, protocol.AdminDisabled)
}
func (s *Server) handleEnable(w http.ResponseWriter, r *http.Request) {
	s.setAdmin(w, r, protocol.AdminEnabled)
}

// setAdmin 只改管理意图。心跳不会覆盖它，正在跑的任务也不会被打断。
func (s *Server) setAdmin(w http.ResponseWriter, r *http.Request, st protocol.AdminState) {
	id := r.PathValue("id")
	if _, ok := s.config().Node(id); !ok {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "unknown node"})
		return
	}
	if err := s.store.SetAdminState(r.Context(), id, st); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.store.Audit(r.Context(), "cli", id, "admin_state", string(st), "ok")
	// undrain / enable 必须立刻把已经排队的任务放出去。
	// 没有这一下，队列要等下一次提交或下一条结果才动 —— 而这时根本不该有人提交。
	if st == protocol.AdminEnabled {
		go s.dispatch(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"node_id": id, "admin_state": string(st)})
}

// defaultTimeout 按任务类型给默认值。CLI 传了就以 CLI 为准。
func defaultTimeout(k protocol.JobKind) int {
	switch k {
	case protocol.KindTail:
		return 120
	case protocol.KindGet, protocol.KindPut, protocol.KindDirect:
		return 600
	default:
		return 300
	}
}

// validKind 是白名单。新增 kind 必须同时加能力标签，否则老 agent 会误执行。
func validKind(k protocol.JobKind) bool {
	switch k {
	case protocol.KindShell, protocol.KindTail, protocol.KindGet, protocol.KindPut, protocol.KindDirect:
		return true
	}
	return false
}

// validHex64 校验 64 位十六进制摘要/指纹（允许冒号与空格分隔）。
func validHex64(s string) bool {
	s = strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(s))
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// validateDirectSpec 校验结构化直连参数。传输端点必须是带证书指纹的临时 HTTPS，
// 不接受明文 HTTP 或缺失指纹的降级。
func validateDirectSpec(d *protocol.DirectSpec, remotePath string) error {
	if strings.TrimSpace(remotePath) == "" {
		return errors.New("direct 任务缺少 remote_path")
	}
	if d == nil {
		return errors.New("direct 任务缺少 direct 参数")
	}
	switch d.Op {
	case protocol.DirectStat:
		if d.URL != "" {
			return errors.New("direct stat 操作不应携带 url")
		}
	case protocol.DirectFetch, protocol.DirectSend:
		u, err := url.Parse(d.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return errors.New("direct 传输只接受 https:// 临时端点")
		}
		if !validHex64(d.TLSFingerprint) {
			return errors.New("direct 传输必须携带合法的 TLS 证书指纹")
		}
		if d.Size < 0 {
			return errors.New("direct size 非法")
		}
		if d.Size > protocol.DirectMaxBytes {
			return fmt.Errorf("direct 文件超过大小上限 %d 字节", protocol.DirectMaxBytes)
		}
		if d.SHA256 != "" && !validHex64(d.SHA256) {
			return errors.New("direct sha256 非法")
		}
	default:
		return fmt.Errorf("不支持的 direct 操作 %q", d.Op)
	}
	return nil
}

// submitAuditTarget 是提交类审计的摘要字段：direct 用远端路径，避免把含一次性
// 令牌的 URL 写进审计；其他类型沿用 cmd。
func submitAuditTarget(req protocol.SubmitRequest) string {
	if req.Kind == protocol.KindDirect {
		return TrimForAudit(req.RemotePath, 200)
	}
	return TrimForAudit(req.Cmd, 200)
}

func (s *Server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var req protocol.SubmitRequest
	if err := jsonDecode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "bad json: " + err.Error()})
		return
	}
	if req.Kind == "" {
		req.Kind = protocol.KindShell
	}
	if !validKind(req.Kind) {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			Error: fmt.Sprintf("不支持的任务类型 %q（只接受 shell / tail / get / put / direct）", req.Kind)})
		return
	}
	if req.Kind == protocol.KindDirect {
		if err := validateDirectSpec(req.Direct, req.RemotePath); err != nil {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
			return
		}
	} else if req.Direct != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "只有 direct 任务可以携带 direct 参数"})
		return
	}
	if req.TimeoutSec <= 0 {
		req.TimeoutSec = defaultTimeout(req.Kind)
	}
	if req.Priority == 0 {
		req.Priority = 3
	}
	if req.Priority < 1 || req.Priority > 5 {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "priority 必须在 1..5（3 是普通）"})
		return
	}
	if req.Pool != "" && strings.TrimSpace(req.ClientOS) == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			Error: "池派发必须带 client_os（当前 CLI 会自动填 windows/linux；旧客户端请升级）"})
		return
	}
	switch req.Size {
	case "":
	case "auto":
		// auto 是 CLI 的语义；hub 侧按 large 处理，兼容直接调 REST 的调用方。
		req.Size = "large"
	case "small", "large":
	default:
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "size 只能是 small / large / auto"})
		return
	}
	if req.Pool != "" {
		if blocked, msg := s.poolDispatchBlocked(r.Context()); blocked {
			s.store.Audit(r.Context(), "cli", req.TargetNode, "submit_rejected", TrimForAudit(req.Cmd, 200), "dispatch_off")
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: msg})
			return
		}
	}

	// 高危命令门。shell 是完整远程权限，不是沙箱。
	if req.Kind == protocol.KindShell {
		if label := CheckDangerous(req.Cmd); label != "" && !req.ConfirmDanger {
			s.store.Audit(r.Context(), "cli", req.TargetNode, "danger_blocked", TrimForAudit(req.Cmd, 200), label)
			writeJSON(w, http.StatusForbidden, protocol.ErrorResponse{
				Error: fmt.Sprintf("命令命中了高危规则「%s」，确认执行请加 --yes", label)})
			return
		}
	}

	target, nc, errMsg := s.pickTarget(r, req)
	if errMsg != "" {
		s.store.Audit(r.Context(), "cli", req.TargetNode, "submit_rejected", TrimForAudit(req.Cmd, 200), errMsg)
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: errMsg})
		return
	}

	// 节点可能还没上过线（没有 DB 行）：那是「预排任务」，按基线能力处理。
	// 真正的派发要等 agent 连上来，dispatch 会再查一次。
	caps := protocol.BaselineCaps()
	version := ""
	view, verr := s.getNodeView(r.Context(), target)
	switch {
	case verr == nil:
		if len(view.Caps) > 0 {
			caps = view.Caps
		}
		version = view.AgentVersion
	case errors.Is(verr, storage.ErrNotFound):
		version = "未上线"
	default:
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: verr.Error()})
		return
	}
	need := protocol.CapsForKind(req.Kind)
	if req.Cwd != "" {
		need = append(need, protocol.CapCwd)
	}
	if missing := protocol.MissingCaps(caps, need); missing != "" {
		s.store.Audit(r.Context(), "cli", target, "submit_rejected", TrimForAudit(req.Cmd, 200), "missing_cap")
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: fmt.Sprintf("节点 %s 的 agent 不支持 %s（当前版本 %s），先升级 agent",
				target, missing, orDash(version))})
		return
	}

	// 文件类任务必须先过目录白名单；agent 侧还会再做一次真实路径校验。
	if req.Kind == protocol.KindGet || req.Kind == protocol.KindPut || req.Kind == protocol.KindTail || req.Kind == protocol.KindDirect {
		if !nc.DirAllowed(req.RemotePath) {
			writeJSON(w, http.StatusForbidden, protocol.ErrorResponse{
				Error: fmt.Sprintf("节点 %s 的目录白名单不接受路径 %s（补目录：farm node set %s --dirs \"...\"）",
					target, req.RemotePath, target)})
			return
		}
	}
	if req.Cwd != "" && !nc.DirAllowed(req.Cwd) {
		writeJSON(w, http.StatusForbidden, protocol.ErrorResponse{
			Error: fmt.Sprintf("工作目录 %s 不在节点 %s 的受管目录内", req.Cwd, target)})
		return
	}

	jobID := newJobID()
	rec := storage.JobRecord{
		JobID:         jobID,
		TargetNode:    target,
		Pool:          req.Pool,
		Kind:          req.Kind,
		Cmd:           req.Cmd,
		RemotePath:    req.RemotePath,
		LocalPath:     req.LocalPath,
		Grep:          req.Grep,
		Lines:         req.Lines,
		TimeoutSec:    req.TimeoutSec,
		Priority:      req.Priority,
		Cwd:           req.Cwd,
		Direct:        req.Direct,
		RequestID:     strings.TrimSpace(req.RequestID),
		Retryable:     req.Retryable,
		AllowDraining: req.AllowDraining,
	}
	dup, err := s.store.CreateJob(r.Context(), rec)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if dup != "" {
		old, gerr := s.store.GetJob(r.Context(), dup)
		if gerr == nil && (old.Cmd != req.Cmd || old.Kind != req.Kind || old.TargetNode != target || old.Priority != req.Priority) {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
				Error: "request_id 已被另一条不同内容的命令占用：" + dup})
			return
		}
		writeJSON(w, http.StatusOK, protocol.SubmitResponse{JobID: dup, NodeID: target, Deduped: true})
		return
	}

	s.store.Audit(r.Context(), "cli", target, "submit", submitAuditTarget(req), "queued")
	s.log.Info("已入队", "job", jobID, "node", target, "kind", req.Kind, "timeout", req.TimeoutSec)
	go s.dispatch(target)

	writeJSON(w, http.StatusOK, protocol.SubmitResponse{JobID: jobID, NodeID: target})
}

// pickTarget 选出目标节点：定点直接认，池按 CanDispatchPool 过滤后取最闲。
func (s *Server) pickTarget(r *http.Request, req protocol.SubmitRequest) (string, *NodeConfig, string) {
	if req.TargetNode != "" {
		nc, ok := s.config().Node(req.TargetNode)
		if !ok {
			return "", nil, "未知节点 " + req.TargetNode
		}
		view, err := s.getNodeView(r.Context(), req.TargetNode)
		if err == nil {
			switch view.AdminState.OrDefault() {
			case protocol.AdminDisabled:
				return "", nil, "节点 " + req.TargetNode + " 已停用，先 farm node --enable"
			case protocol.AdminDraining:
				if !req.AllowDraining {
					return "", nil, "节点 " + req.TargetNode + " 正在排水，先 farm node --undrain"
				}
			}
			if view.ConnStatus != protocol.Online {
				return "", nil, "节点 " + req.TargetNode + " 离线，任务未提交；等它上线或换 --node"
			}
			if stale(view, time.Now(), s.config().Thresholds()) {
				return "", nil, "节点 " + req.TargetNode + " 心跳过期（假在线），任务未提交；先 farm health 看一下"
			}
		}
		return nc.ID, nc, ""
	}
	if req.Pool == "" {
		return "", nil, "target_node 或 pool 必填"
	}
	members := s.poolMembers(req.Pool)
	if len(members) == 0 {
		if req.Pool == "*" {
			return "", nil, "当前没有空闲的 " + osDisplay(req.ClientOS) + " 设备（还没有设备加入任务池）"
		}
		return "", nil, "池 " + req.Pool + " 没有成员"
	}
	now := time.Now()
	type candidate struct {
		id     string
		nc     *NodeConfig
		load   int
		weight int
	}
	var cands []candidate
	var reasons []string
	for _, m := range members {
		nc, ok := s.config().Node(m)
		if !ok {
			continue
		}
		view, err := s.getNodeView(r.Context(), m)
		if err != nil {
			reasons = append(reasons, m+":未上报")
			continue
		}
		if ok, reason := CanDispatchPoolForClient(nc, view, req.Pool, view.ActiveJobs, now, s.config().Thresholds(), req.ClientOS); !ok {
			reasons = append(reasons, m+":"+reason)
			continue
		}
		weight := EffectiveWeight(nc, view)
		cands = append(cands, candidate{id: m, nc: nc, load: view.ActiveJobs + view.QueuedJobs, weight: weight})
	}
	if len(cands) == 0 {
		if req.Pool == "*" {
			return "", nil, fmt.Sprintf("当前没有空闲的 %s 设备（%s）",
				osDisplay(req.ClientOS), strings.Join(reasons, "，"))
		}
		return "", nil, fmt.Sprintf("池 %s 里没有可派发的节点（%s）；池派发只选与提交端同系统（%s）的节点",
			req.Pool, strings.Join(reasons, "，"), req.ClientOS)
	}
	// 小任务只挑权重最高的一档快节点：少跨机、少尾延迟。
	// 没有任何 >=3 的节点时退回全池，避免小机器上跑不了。
	if req.Size == "small" {
		maxWeight := 0
		for _, c := range cands {
			if c.weight > maxWeight {
				maxWeight = c.weight
			}
		}
		if maxWeight >= 3 {
			filtered := cands[:0]
			for _, c := range cands {
				if c.weight == maxWeight {
					filtered = append(filtered, c)
				}
			}
			cands = filtered
		}
	}
	best := cands[0]
	for _, c := range cands[1:] {
		// 权重越高，同样的排队量算出的负荷越低，因此更容易被选中。
		// 用交叉相乘比较分数，避免浮点误差：load/weight < best.load/best.weight。
		if c.load*best.weight < best.load*c.weight ||
			(c.load*best.weight == best.load*c.weight && c.load < best.load) {
			best = c
		}
	}
	return best.id, best.nc, ""
}

// poolMembers 返回池成员。pool="*" 是自动派发的通配池，语义是
// 「所有 pools 非空的节点」——不新增配置字段，也不依赖某个具体池名。
func (s *Server) poolMembers(pool string) []string {
	if pool != "*" {
		return s.config().PoolMembers(pool)
	}
	ids := s.config().NodeIDs()
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if nc, ok := s.config().Node(id); ok && len(nc.Pools) > 0 {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// osDisplay 把 client_os 换成给人看的系统名；未知值原样返回。
func osDisplay(osName string) string {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	default:
		return strings.TrimSpace(osName)
	}
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	node := r.URL.Query().Get("node")
	statuses, err := parseJobStatuses(r.URL.Query().Get("status"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 500 {
		limit = 500
	}
	offset := 0
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			offset = n
		}
	}
	f := storage.JobFilter{NodeID: node, Statuses: statuses, Limit: limit, Offset: offset}
	jobs, err := s.store.ListJobsFiltered(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	total, err := s.store.CountJobsFiltered(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	// 总数放响应头，body 仍是纯数组，老客户端不用改解析。
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, jobViews(jobs))
}

// parseJobStatuses 解析逗号分隔的状态过滤；空串表示不过滤。
func parseJobStatuses(raw string) ([]storage.JobStatus, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]storage.JobStatus, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, fmt.Errorf("status 里有空值；多个状态用逗号分隔")
		}
		if !validJobStatus(p) {
			return nil, fmt.Errorf("status 只能是 queued / running / done / failed / unknown，可用逗号分隔多个")
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, storage.JobStatus(p))
	}
	return out, nil
}

func validJobStatus(s string) bool {
	switch protocol.JobStatus(s) {
	case protocol.Queued, protocol.Running, protocol.Done, protocol.Failed, protocol.Unknown:
		return true
	}
	return false
}

// handleGCJobs 清理终态历史任务。默认 dry-run，实际删除必须 confirm=true；
// unknown 永不自动清理，必须人工 resolve。
func (s *Server) handleGCJobs(w http.ResponseWriter, r *http.Request) {
	var in protocol.JobGCRequest
	if err := jsonDecode(w, r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "bad json: " + err.Error()})
		return
	}
	if !in.All {
		if in.OlderThanMinutes <= 0 {
			in.OlderThanMinutes = 7 * 24 * 60
		}
		if in.OlderThanMinutes > 5*365*24*60 {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "older_than_minutes 过大"})
			return
		}
	}
	if len(in.Statuses) == 0 {
		in.Statuses = []string{string(protocol.Done), string(protocol.Failed)}
	}
	statuses := make([]storage.JobStatus, 0, len(in.Statuses))
	for _, raw := range in.Statuses {
		st := protocol.JobStatus(raw)
		if st != protocol.Done && st != protocol.Failed {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
				Error: "gc 只允许 done / failed；unknown 必须人工 resolve"})
			return
		}
		statuses = append(statuses, st)
	}
	if !in.DryRun && !in.Confirm {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{
			Error: "实际删除必须显式 confirm=true；先用 dry_run=true 查看命中数"})
		return
	}
	var cutoff time.Time
	if !in.All {
		cutoff = time.Now().Add(-time.Duration(in.OlderThanMinutes) * time.Minute)
	}
	ids, err := s.store.GCJobs(r.Context(), cutoff, statuses, in.DryRun)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if !in.DryRun {
		for _, id := range ids {
			s.dropOutput(id)
			_ = os.Remove(s.OutputPath(id))
		}
	}
	deleted := 0
	if !in.DryRun {
		deleted = len(ids)
	}
	scope := fmt.Sprintf("older=%dm", in.OlderThanMinutes)
	if in.All {
		scope = "all"
	}
	s.store.Audit(r.Context(), "admin", "", "job_gc", fmt.Sprintf("%s statuses=%v dry=%v",
		scope, in.Statuses, in.DryRun), fmt.Sprintf("candidates=%d", len(ids)))
	writeJSON(w, http.StatusOK, protocol.JobGCResponse{
		Candidates: len(ids), Deleted: deleted, DryRun: in.DryRun,
	})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j, err := s.store.GetJob(r.Context(), id)
	if errors.Is(err, storage.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, jobView(j))
}

// handleInspectJob 给人工排查 UNKNOWN 用：完整记录 + lease 前缀 + 输出尾巴。
func (s *Server) handleInspectJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j, err := s.store.GetJob(r.Context(), id)
	if errors.Is(err, storage.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	lease := j.LeaseToken
	if len(lease) > 12 {
		lease = lease[:12]
	}
	out := map[string]any{
		"job":          jobView(j),
		"lease_prefix": lease,
		"retryable":    j.Retryable,
		"request_id":   j.RequestID,
	}
	if tail, terr := tailFile(s.OutputPath(id), 8<<10); terr == nil {
		out["output_tail"] = Redact(string(tail))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleResolveJob 只处理 unknown：判 done / 判 failed / 重新入队。
// 绝不自动清理、绝不自动重跑。
func (s *Server) handleResolveJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if err := jsonDecode(w, r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	j, err := s.store.GetJob(r.Context(), id)
	if errors.Is(err, storage.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if j.Status != protocol.Unknown {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: "只有 unknown 任务需要人工判定，当前状态 " + string(j.Status)})
		return
	}
	switch in.Action {
	case "done", "failed":
		st := protocol.Done
		if in.Action == "failed" {
			st = protocol.Failed
		}
		if err := s.store.ResolveJob(r.Context(), id, st, in.Note); err != nil {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: err.Error()})
			return
		}
	case "retry":
		if err := s.store.RequeueUnknown(r.Context(), id, in.Note); err != nil {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: err.Error()})
			return
		}
	default:
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "action 只能是 done / failed / retry"})
		return
	}
	s.store.Audit(r.Context(), "cli", j.TargetNode, "job_resolve", id, in.Action)
	if in.Action == "retry" {
		go s.dispatch(j.TargetNode)
	}
	writeJSON(w, http.StatusOK, map[string]any{"job_id": id, "action": in.Action})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j, err := s.store.GetJob(r.Context(), id)
	if errors.Is(err, storage.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	switch j.Status {
	case protocol.Queued:
		// 还没派出去，直接判废。别走 FinishJob：那条只认 running / unknown，
		// queued 永远 0 行，调用方会收到一个莫名其妙的「租约冲突」。
		if err := s.store.CancelQueued(r.Context(), j.JobID, "调用方取消（未派发）"); err != nil {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: err.Error()})
			return
		}
		s.dropOutput(j.JobID)
	case protocol.Running:
		if a := s.agent(j.TargetNode); a != nil {
			env, _ := protocol.NewEnvelope(protocol.TypeCancel, protocol.Cancel{JobID: j.JobID, Force: true})
			if err := a.push(env); err != nil {
				writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
				return
			}
		}
	case protocol.Unknown:
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: "任务已是 unknown，不会自动撤销；用 farm job resolve 人工处置"})
		return
	default:
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: "任务已是终态 " + string(j.Status)})
		return
	}
	s.store.Audit(r.Context(), "cli", j.TargetNode, "cancel", j.JobID, "ok")
	writeJSON(w, http.StatusOK, map[string]any{"job_id": id, "cancelled": true})
}

// appendOutput 把 agent 推来的输出片段脱敏后落到 state/output/<job>.log。
// 分片可能把 token 切成两半，所以脱敏是有状态的（每任务一个 redact.Stream）。
func (s *Server) appendOutput(nodeID string, oc protocol.OutputChunk) error {
	if !validJobID(oc.JobID) {
		return errors.New("hub: 非法 job_id")
	}
	data := oc.Data
	if oc.Stream == "stderr" {
		data = "! " + data
	}
	out := s.outputRedactor(oc.JobID).Write([]byte(data))
	if len(out) == 0 {
		return nil
	}
	return s.writeOutputFile(oc.JobID, out)
}

func (s *Server) outputRedactor(jobID string) *redact.Stream {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	r := s.outRedactors[jobID]
	if r == nil {
		r = &redact.Stream{}
		s.outRedactors[jobID] = r
	}
	return r
}

// flushOutput 在任务终态把最后一段没有换行的输出写完，并释放 redactor。
func (s *Server) flushOutput(jobID string) error {
	s.outMu.Lock()
	r := s.outRedactors[jobID]
	delete(s.outRedactors, jobID)
	s.outMu.Unlock()
	if r == nil {
		return nil
	}
	data := r.Flush()
	if len(data) == 0 {
		return nil
	}
	return s.writeOutputFile(jobID, data)
}

// dropOutput 只释放 redactor，不写盘。用于 queued 取消、清扫等没有输出的终态。
func (s *Server) dropOutput(jobID string) {
	s.outMu.Lock()
	delete(s.outRedactors, jobID)
	s.outMu.Unlock()
}

// writeOutputFile 执行磁盘余量检查、单任务上限截断和落盘。
func (s *Server) writeOutputFile(jobID string, data []byte) error {
	if !validJobID(jobID) {
		return errors.New("hub: 非法 job_id")
	}
	dir := filepath.Join(s.config().StateDir, "output")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := s.ensureDiskRoom(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, jobID+".log")
	const marker = "\n[输出超过单任务上限，已截断]\n"
	capBytes := s.config().Limits.JobOutputMaxMB << 20
	var size int64
	if fi, err := os.Stat(path); err == nil {
		size = fi.Size()
	}
	if size >= capBytes {
		// 已经写满：分片直接丢，但要在文件尾补一行截断标记，否则看日志的人
		// 会以为任务就输出了这么多。分片大小正好整除上限时会走到这里，
		// 所以不能只在「切了一刀」的时候补标记。
		if tailHas(path, marker) {
			return nil
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o640)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString(marker)
		return err
	}
	truncated := false
	if int64(len(data)) > capBytes-size {
		data = data[:capBytes-size]
		truncated = true
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if truncated {
		_, _ = f.WriteString(marker)
	}
	return nil
}

// tailHas 判断文件结尾是不是就是这段标记，用来避免重复写。
func tailHas(path, s string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() < int64(len(s)) {
		return false
	}
	buf := make([]byte, len(s))
	if _, err := f.ReadAt(buf, fi.Size()-int64(len(s))); err != nil {
		return false
	}
	return string(buf) == s
}

// OutputPath 给 CLI 用的完整日志路径。
func (s *Server) OutputPath(jobID string) string {
	return filepath.Join(s.config().StateDir, "output", jobID+".log")
}

// handleSetOperatorPassword 设置「运维密码」。它只认管理令牌（adminStrict），
// 防止拿到运维密码的人反过来把管理员锁在门外。
func (s *Server) handleSetOperatorPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "请求体不是合法 JSON"})
		return
	}
	hash, err := HashOperatorPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	cfg := s.config().clone()
	cfg.OperatorPasswordHash = hash
	if err := cfg.Save(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "写配置失败: " + err.Error()})
		return
	}
	if err := s.reload(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "重载配置失败: " + err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", "", "operator_password", "", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRotateAdmin 轮换管理令牌。旧令牌立即失效，CLI 自己负责写回 cli.yaml。
func (s *Server) handleRotateAdmin(w http.ResponseWriter, r *http.Request) {
	cfg := s.config().clone()
	tok := newLease()
	cfg.AdminToken = tok
	if err := cfg.Save(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "写配置失败: " + err.Error()})
		return
	}
	if err := s.reload(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "重载配置失败: " + err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", "", "admin_rotate", "", "ok")
	writeJSON(w, http.StatusOK, map[string]any{"admin_token": tok})
}

func newJobID() string {
	var b [8]byte
	_ = randRead(b[:])
	return fmt.Sprintf("%s-%s", time.Now().Format("20060102-150405"), hexOf(b[:]))
}

// tailFile 读文件尾部最多 n 字节。
func tailFile(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := fi.Size() - n
	if off < 0 {
		off = 0
	}
	if _, err := f.Seek(off, 0); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

func orDash(s string) string {
	if s == "" {
		return "未知"
	}
	return s
}
