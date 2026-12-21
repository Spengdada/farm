package hub

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// 这一组是「设备生命周期」的管理端点。设计目标：加一台机器只要一条命令，
// 不需要手工编辑 YAML、不需要重启 hub。

// handleAddNode 追加一个节点，生成专属令牌，返回可直接粘贴的安装命令。
func (s *Server) handleAddNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID               string   `json:"id"`
		Alias            string   `json:"alias"`
		Token            string   `json:"token"`
		Pools            []string `json:"pools"`
		AllowOverflow    bool     `json:"allow_overflow"`
		MaxSlots         int      `json:"max_slots"`
		Weight           int      `json:"weight"`
		DispatchStrength string   `json:"dispatch_strength"`
		Metered          bool     `json:"metered"`
		AllowedDirs      []string `json:"allowed_dirs"`
		Note             string   `json:"note"`
		VIP              int      `json:"vip"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	in := NodeConfig{
		ID: req.ID, Alias: req.Alias, Token: req.Token,
		Pools: req.Pools, AllowOverflow: req.AllowOverflow, MaxSlots: req.MaxSlots,
		Weight: req.Weight, DispatchStrength: normalizeDispatchStrength(req.DispatchStrength),
		Metered: req.Metered, AllowedDirs: req.AllowedDirs, Note: req.Note,
		VIP: req.VIP,
		// 记下登记时间：登记之后一直没连过的节点会被 sweepPending 回收。
		CreatedAt: time.Now().UTC(),
	}
	in.ID = strings.TrimSpace(in.ID)
	if in.ID == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "id 不能为空"})
		return
	}
	if _, exists := s.config().Node(in.ID); exists {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: "节点 " + in.ID + " 已存在"})
		return
	}
	if in.Token == "" {
		in.Token = newLease()
	}
	if in.MaxSlots <= 0 {
		in.MaxSlots = 1
	}
	if in.Weight <= 0 {
		in.Weight = DefaultWeight
	}
	if in.Weight > MaxWeight {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "weight 必须在 1..10"})
		return
	}
	if !ValidDispatchStrength(in.DispatchStrength) {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "dispatch_strength 只能是 low / default / high"})
		return
	}
	// VIP 是装机包里写死的 10.144.0.x，必须全表唯一，否则两台机器会抢同一个地址。
	cur := s.config()
	if in.VIP == 0 {
		in.VIP = nextVIP(cur)
		if in.VIP == 0 {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: "网段已满：10.144.0.2..254 没有空闲地址"})
			return
		}
	} else {
		if in.VIP < 2 || in.VIP > 254 {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "vip 必须在 2..254（.1 是 hub）"})
			return
		}
		for _, n := range cur.Nodes {
			if n.VIP == in.VIP {
				writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: "vip 已被节点 " + n.ID + " 占用"})
				return
			}
		}
	}

	cfg := cur.clone()
	cfg.Nodes = append(cfg.Nodes, in)
	if err := cfg.Save(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "写配置失败: " + err.Error()})
		return
	}
	if err := s.reload(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "重载配置失败: " + err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", in.ID, "node_add", in.ID, "ok")

	// 安装命令里只放占位符。真令牌单独返回，由 CLI 决定是否打印明文、
	// 还是写进 ~/.farm/tokens/<id>.token —— 免得被贴进对话记录里。
	writeJSON(w, http.StatusOK, map[string]any{
		"id":    in.ID,
		"token": in.Token,
		"vip":   in.VIP,
		"install_windows": fmt.Sprintf(
			`farm.exe agent --hub %s --node %s --token <TOKEN> --fp %s --workdir <工作目录> --service install`,
			s.publicURL(), in.ID, s.fp),
		"install_linux": fmt.Sprintf(
			`farm agent --hub %s --node %s --token <TOKEN> --fp %s --workdir /var/lib/farm/work --service install`,
			s.publicURL(), in.ID, s.fp),
	})
}

// handleDeleteNode 移除节点。配置里删掉，正在跑的任务不受影响。
func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ok, err := s.dropNode(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "没有这个节点: " + id})
		return
	}
	s.store.Audit(r.Context(), "admin", id, "node_remove", id, "ok")
	writeJSON(w, http.StatusOK, map[string]any{"removed": id})
}

// nextVIP 返回网段里最小的空闲末段。1 永久留给 hub。
// 注意：老配置里没有 vip 字段的节点不参与占位，升级后应尽快把现有节点补上。
func nextVIP(c *Config) int {
	used := map[int]bool{1: true}
	for _, n := range c.Nodes {
		if n.VIP > 0 {
			used[n.VIP] = true
		}
	}
	for i := 2; i <= 254; i++ {
		if !used[i] {
			return i
		}
	}
	return 0
}

// dropNode 从权威配置里删掉一个节点并重载。ok=false 表示它本来就不在配置里。// 回滚保护：先 clone 再 Save，写盘失败时内存里的配置不动。
func (s *Server) dropNode(id string) (bool, error) {
	cfg := s.config().clone()
	idx := -1
	for i := range cfg.Nodes {
		if cfg.Nodes[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, nil
	}
	cfg.Nodes = append(cfg.Nodes[:idx], cfg.Nodes[idx+1:]...)
	if err := cfg.Save(); err != nil {
		return false, err
	}
	if err := s.reload(); err != nil {
		return false, err
	}
	return true, nil
}

// handlePatchNode 改别名 / 池 / 槽位 / 计费标记，不需要重装 agent。
func (s *Server) handlePatchNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Alias            *string   `json:"alias"`
		Pools            *[]string `json:"pools"`
		AllowOverflow    *bool     `json:"allow_overflow"`
		MaxSlots         *int      `json:"max_slots"`
		Weight           *int      `json:"weight"`
		DispatchStrength *string   `json:"dispatch_strength"`
		Metered          *bool     `json:"metered"`
		AllowedDirs      *[]string `json:"allowed_dirs"`
		Note             *string   `json:"note"`
		VIP              *int      `json:"vip"`
		RotateToken      bool      `json:"rotate_token"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	cfg := s.config().clone()
	var target *NodeConfig
	for i := range cfg.Nodes {
		if cfg.Nodes[i].ID == id {
			target = &cfg.Nodes[i]
			break
		}
	}
	if target == nil {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "没有这个节点: " + id})
		return
	}
	if in.Alias != nil {
		target.Alias = *in.Alias
	}
	if in.Pools != nil {
		target.Pools = *in.Pools
	}
	if in.AllowOverflow != nil {
		target.AllowOverflow = *in.AllowOverflow
	}
	if in.MaxSlots != nil && *in.MaxSlots > 0 {
		target.MaxSlots = *in.MaxSlots
	}
	if in.Weight != nil {
		if *in.Weight < 1 || *in.Weight > MaxWeight {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "weight 必须在 1..10"})
			return
		}
		target.Weight = *in.Weight
	}
	if in.DispatchStrength != nil {
		v := normalizeDispatchStrength(*in.DispatchStrength)
		if !ValidDispatchStrength(v) {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "dispatch_strength 只能是 low / default / high"})
			return
		}
		target.DispatchStrength = v
	}
	if in.Metered != nil {
		target.Metered = *in.Metered
	}
	if in.AllowedDirs != nil {
		target.AllowedDirs = *in.AllowedDirs
	}
	if in.VIP != nil {
		v := *in.VIP
		if v < 2 || v > 254 {
			writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "vip 必须在 2..254（.1 是 hub）"})
			return
		}
		for i := range cfg.Nodes {
			if cfg.Nodes[i].ID != id && cfg.Nodes[i].VIP == v {
				writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: "vip 已被节点 " + cfg.Nodes[i].ID + " 占用"})
				return
			}
		}
		target.VIP = v
	}
	var rotated string
	if in.RotateToken {
		rotated = newLease()
		target.Token = rotated
	}
	if in.Note != nil {
		target.Note = *in.Note
	}
	if err := cfg.Save(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if err := s.reload(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", id, "node_patch", id, "ok")
	resp := map[string]any{"node": *target}
	if rotated != "" {
		resp["token"] = rotated
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleRenameNode 改硬 id。改完必须在那台机器上重装 agent（--node 要跟着变）。
func (s *Server) handleRenameNode(w http.ResponseWriter, r *http.Request) {
	old := r.PathValue("id")
	var in struct {
		NewID string `json:"new_id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	in.NewID = strings.TrimSpace(in.NewID)
	if in.NewID == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "new_id 不能为空"})
		return
	}
	cfg := s.config().clone()
	if _, exists := cfg.Node(in.NewID); exists {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: "节点 " + in.NewID + " 已存在"})
		return
	}
	found := false
	for i := range cfg.Nodes {
		if cfg.Nodes[i].ID == old {
			cfg.Nodes[i].ID = in.NewID
			found = true
			break
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "没有这个节点: " + old})
		return
	}
	if err := cfg.Save(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	if err := s.reload(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	// 状态行跟着搬，否则列表里会留下一个旧 id 的幽灵节点。
	if err := s.store.RenameNodeRow(r.Context(), old, in.NewID); err != nil {
		s.log.Warn("迁移节点状态行失败", "old", old, "new", in.NewID, "error", err)
	}
	s.store.Audit(r.Context(), "admin", old, "node_rename", in.NewID, "ok")
	writeJSON(w, http.StatusOK, map[string]any{
		"old_id": old, "new_id": in.NewID,
		"reminder": "在那台机器上重装 agent：--node 改成 " + in.NewID + "，令牌不变",
	})
}

// handleReload 从磁盘重读 nodes.yaml。手工改完文件后调一下即可生效。
func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	if err := s.reload(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "nodes": len(s.config().Nodes)})
}

// sortNodesByID 让配置写回时顺序稳定，diff 好看。
func sortNodesByID(ns []NodeConfig) {
	sort.Slice(ns, func(i, j int) bool { return ns[i].ID < ns[j].ID })
}

// publicURL 从监听地址推一个 agent 能用的 hub 地址。
func (s *Server) publicURL() string {
	if u := strings.TrimRight(strings.TrimSpace(s.config().PublicURL), "/"); u != "" {
		return u
	}
	addr := s.config().Listen
	host, port, err := splitHostPort(addr)
	if err != nil {
		port = "8710"
	}
	if host == "0.0.0.0" || host == "" {
		host = guessLANAddr()
	}
	return "https://" + host + ":" + port
}

// guessLANAddr 挑一个节点能连上的本机地址：优先 mesh 网段 10.144.x，
// 其次第一个全局单播地址。
func guessLANAddr() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "127.0.0.1"
	}
	var fallback string
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLoopback() {
			continue
		}
		v4 := ipn.IP.To4()
		if v4 == nil {
			continue
		}
		if v4[0] == 10 && v4[1] == 144 {
			return v4.String()
		}
		if fallback == "" && !ipn.IP.IsLinkLocalUnicast() {
			fallback = v4.String()
		}
	}
	if fallback != "" {
		return fallback
	}
	return "127.0.0.1"
}

func splitHostPort(addr string) (string, string, error) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return "", "", fmt.Errorf("地址缺少端口: %s", addr)
	}
	return addr[:i], addr[i+1:], nil
}

// ensureDir 只是把 os 的依赖集中一下，避免各 handler 各写一遍。
func ensureDir(p string) error { return os.MkdirAll(p, 0o750) }
