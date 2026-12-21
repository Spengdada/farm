package hub

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/spengdada/farm/internal/kit"
	"github.com/spengdada/farm/internal/protocol"
)

// handleNodeKit 现场生成一台机器的安装包并直接下载。
//
// 不落盘：包里有该节点令牌，落盘就等于多一份明文副本。生成一次几毫秒，
// 需要重下就再点一次。
//
// 加 ?bare=1 时不出包，只回身份 JSON（kit.Spec）。CLI 拿到它之后用本机
// kit-assets 拼包，几十兆的二进制就不用从 hub 再走一遍网络。
func (s *Server) handleNodeKit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cfg := s.config()
	nc, ok := cfg.Node(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "没有这个节点: " + id})
		return
	}
	bare := isBareKit(r.URL.Query().Get("bare"))
	if !bare && strings.TrimSpace(cfg.KitAssets) == "" {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: "hub 没有配置 kit_assets，无法生成安装包；在 nodes.yaml 里加一行 kit_assets: <目录>",
		})
		return
	}
	osName := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("os")))
	if osName == "" {
		osName = "windows"
	}
	if osName != "windows" && osName != "linux" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "os 只能是 windows 或 linux"})
		return
	}
	if nc.VIP == 0 {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: "节点 " + id + " 没有分配 vip；老节点先执行 farm node set " + id + " --vip <N>",
		})
		return
	}

	spec := s.nodeKitSpec(cfg, nc, id, osName)
	if bare {
		// bare 只要身份，不读资产目录，所以 kit_assets 缺省也能用。
		s.store.Audit(r.Context(), "admin", id, "node_kit", "bare", "ok")
		writeJSON(w, http.StatusOK, spec)
		return
	}

	b := kit.Builder{AssetsDir: cfg.KitAssets}
	res, err := b.Build(spec)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "生成安装包失败: " + err.Error()})
		return
	}
	s.store.Audit(r.Context(), "admin", id, "node_kit", osName, "ok")

	h := w.Header()
	if osName == "linux" {
		h.Set("Content-Type", "application/gzip")
	} else {
		h.Set("Content-Type", "application/zip")
	}
	ascii := "farm-kit-" + id + ".zip"
	if osName == "linux" {
		ascii = "farm-kit-" + id + ".tar.gz"
	}
	h.Set("Content-Disposition", "attachment; filename=\""+ascii+"\"; filename*=UTF-8''"+url.PathEscape(res.Name))
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res.Data)
}

// nodeKitSpec 把 nodes.yaml 里的节点与 mesh 参数翻成 kit.Spec。
// 空列表归一成 []，别让身份 JSON 里出现 null（CLI 侧按数组处理）。
func (s *Server) nodeKitSpec(cfg *Config, nc *NodeConfig, id, osName string) kit.Spec {
	dirs := nc.AllowedDirs
	if dirs == nil {
		dirs = []string{}
	}
	peers := cfg.Mesh.Peers
	if peers == nil {
		peers = []string{}
	}
	return kit.Spec{
		NodeID: id, Alias: nc.Alias, OS: osName, VIP: nc.VIP,
		HubURL: s.publicURL(), Fingerprint: s.fp, Token: nc.Token,
		MaxSlots: nc.MaxSlots, AllowedDirs: dirs,
		WorkDir: defaultKitWorkDir(osName),
		Mesh: kit.Mesh{
			NetworkName: cfg.Mesh.NetworkName, NetworkSecret: cfg.Mesh.NetworkSecret,
			Peers: peers, MTU: cfg.Mesh.MTU, RelayWhitelist: cfg.Mesh.RelayWhitelist,
		},
	}
}

// defaultKitWorkDir 是安装脚本的默认工作目录。hub 不记录每台机器的实际
// workdir（装机时才定），bare 身份里给默认值，CLI 本地拼包本来也不读它。
func defaultKitWorkDir(osName string) string {
	if osName == "linux" {
		return "/var/lib/farm/work"
	}
	return `D:\farm-work`
}

// isBareKit 认 bare=1（也容忍 true），其余一律按全量包处理，保持旧行为。
func isBareKit(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	}
	return false
}
