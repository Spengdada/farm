// Package protocol 定义 farm 的控制面消息与数据结构。
// 传输层：agent 侧 wss 长连接，cli 侧 HTTPS REST。两边都用同一套 Envelope。
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Version 是线协议版本。任何不兼容变更都必须自增。
const Version = 1

// MaxEnvelopeBytes 单条消息上限。超过即视为异常并断开，防止内存打爆。
const MaxEnvelopeBytes = 8 << 20 // 8 MiB

// MsgType 是 Envelope.Type 的取值。
type MsgType string

const (
	// agent -> hub
	TypeHello     MsgType = "hello"      // 上线自我介绍，附带硬件画像
	TypeHeartbeat MsgType = "heartbeat"  // 每 15s 一次，带动态指标
	TypeOutput    MsgType = "output"     // 运行中的输出片段
	TypeResult    MsgType = "job_result" // 任务终态

	// hub -> agent
	TypeWelcome MsgType = "welcome" // hello 的应答，可能携带待对账任务
	TypeJob     MsgType = "job"     // 派活
	TypeCancel  MsgType = "cancel"  // 撤销
	TypePong    MsgType = "pong"

	// 双向：文件分片。V1 走 base64 文本帧，V2 换 .zst + HTTP Range。
	TypeFileChunk MsgType = "file_chunk"

	// hub -> agent：结果已入库，可以删本地 pending 文件。
	TypeAck MsgType = "ack"

	// 双向：结构化工作区请求与响应（MCP Gateway → Hub → Worker）。
	// 不走 shell，不传任意磁盘路径，由 Worker 二次校验。
	TypeWorkspaceReq  MsgType = "workspace_req"
	TypeWorkspaceResp MsgType = "workspace_resp"
)

// Ack 告诉 agent 某条结果已被 hub 落库。
type Ack struct {
	JobID   string `json:"job_id"`
	Attempt int    `json:"attempt"`
}

// FileChunk 是文件传输的一段。Dir 取 in（hub→agent）或 out（agent→hub）。
type FileChunk struct {
	JobID string `json:"job_id"`
	Seq   int64  `json:"seq"`
	Dir   string `json:"dir"`
	Data  string `json:"data,omitempty"`
	EOF   bool   `json:"eof"`
	Err   string `json:"err,omitempty"`
}

// 文件分片的长度上限，base64 膨胀后仍要留在 MaxEnvelopeBytes 以内。
const FileChunkBytes = 256 << 10

// Envelope 是所有 WS 消息的外壳。
type Envelope struct {
	V       int             `json:"v"`
	Type    MsgType         `json:"type"`
	Seq     int64           `json:"seq,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// NewEnvelope 序列化 payload 并包进外壳。
func NewEnvelope(t MsgType, payload any) (*Envelope, error) {
	e := &Envelope{V: Version, Type: t}
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("protocol: marshal %s: %w", t, err)
		}
		e.Payload = b
	}
	return e, nil
}

// Decode 把 Payload 解到 v。
func (e *Envelope) Decode(v any) error {
	if len(e.Payload) == 0 {
		return errors.New("protocol: empty payload")
	}
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return fmt.Errorf("protocol: unmarshal %s: %w", e.Type, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 节点
// ---------------------------------------------------------------------------

// ConnStatus 只有两种：连接是客观事实，不含管理意图。
// 「暂停派活」是管理动作，走 AdminState，两者的写入方也完全不同。
type ConnStatus string

const (
	Online  ConnStatus = "ONLINE"
	Offline ConnStatus = "OFFLINE"
)

// AdminState 是管理意图，只有管理端点能改，心跳绝不覆盖。
type AdminState string

const (
	AdminEnabled  AdminState = "ENABLED"  // 正常派发
	AdminDraining AdminState = "DRAINING" // 不接新活，正在跑的不动
	AdminDisabled AdminState = "DISABLED" // 连定点都拒，用于「这台在修」
)

// OrDefault 把历史空值归一成 ENABLED。
func (a AdminState) OrDefault() AdminState {
	if a == "" {
		return AdminEnabled
	}
	return a
}

// 能力标签。老 agent 不上报 caps 时按基线处理，见 BaselineCaps。
const (
	CapShell  = "shell.v1"
	CapFS     = "fs.v1"
	CapCancel = "cancel.v1"
	CapCwd    = "cwd.v1"
	// CapDirect 是结构化直连文件传输能力：路径作为独立字段下发，由 agent 在本机
	// 做路径终审并用 Go HTTP 客户端直传，不经过任何 shell 命令拼接。
	CapDirect = "direct.v1"
	// CapWorkspace 是结构化工作区操作能力（供公网 MCP Gateway 路由）。
	CapWorkspace = "workspace.v1"
)

// BaselineCaps 是 0.1.2 及更早 agent 隐含具备的能力。
// 滚动升级期间靠它继续派旧活，新能力必须显式声明。
func BaselineCaps() []string { return []string{CapShell, CapFS, CapCancel} }

// CapsForKind 返回派发该类型任务所需能力。
func CapsForKind(k JobKind) []string {
	switch k {
	case KindShell:
		return []string{CapShell}
	case KindTail, KindGet, KindPut:
		return []string{CapFS}
	case KindDirect:
		return []string{CapDirect}
	}
	return nil
}

// MissingCaps 返回 have 里缺的第一项能力，全有则返回空串。
func MissingCaps(have, need []string) string {
	set := make(map[string]bool, len(have))
	for _, c := range have {
		set[c] = true
	}
	for _, n := range need {
		if !set[n] {
			return n
		}
	}
	return ""
}

// TermReason 说明任务为什么结束。空串只出现在 done 且正常退出时。
type TermReason string

const (
	TermNone            TermReason = ""
	TermTimeout         TermReason = "timeout"
	TermCancelled       TermReason = "cancelled"
	TermExitNonzero     TermReason = "exit_nonzero"
	TermAgentLost       TermReason = "agent_lost"
	TermUnsupportedKind TermReason = "unsupported_kind"
	TermManual          TermReason = "manual"
	TermChunkOverflow   TermReason = "chunk_overflow"
	TermQuotaExceeded   TermReason = "quota_exceeded"
	// TermQueueTimeout 表示任务在 queued 停留超过 TTL，从未派发。
	TermQueueTimeout TermReason = "queue_timeout"
	// TermNoData 表示 hub 侧等不到这条任务需要的源文件（fs put 没上传成功）。
	TermNoData TermReason = "no_data"
)

// Specs 是慢变的硬件画像，只在 hello 时上报。
type Specs struct {
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Hostname  string `json:"hostname"`
	CPUModel  string `json:"cpu_model"`
	CPUCores  int    `json:"cpu_cores"`
	RAMTotalM int64  `json:"ram_total_mb"`
	// Runtimes 是运行时标签，例如 {"jdk":"17","go":"1.27","node":"22"}。
	Runtimes map[string]string `json:"runtimes,omitempty"`
	// Extra 预留给后续扩展（GPU 等），不参与调度逻辑。
	Extra map[string]string `json:"extra,omitempty"`
}

// Metrics 是快变的动态指标，心跳携带。
type Metrics struct {
	CPUPct     float64 `json:"cpu_pct"`
	RAMAvailM  int64   `json:"ram_avail_mb"`
	DiskAvailM int64   `json:"disk_avail_mb"`
	ActiveJobs int     `json:"active_jobs"`
	Load1      float64 `json:"load1,omitempty"`
}

// Hello 是 agent 连上后的第一帧。
type Hello struct {
	NodeID string            `json:"node_id"`
	Boot   time.Time         `json:"boot"`
	Specs  Specs             `json:"specs"`
	Labels map[string]string `json:"labels,omitempty"`
	// Pending 是断网期间攒下的、尚未被 hub 确认的结果数量。
	Pending int `json:"pending"`
	// Running 是当前仍在执行的 job_id 列表，用于断线重连后的对账。
	Running []string `json:"running,omitempty"`
	// Workspaces 是 Worker 本地登记并启用的工作区摘要（不含敏感凭证）。
	Workspaces []WorkspaceSummary `json:"workspaces,omitempty"`
	// Version 是 agent 二进制版本，方便灰度排查。
	Version string `json:"version"`
	// ProtocolVersion 是线协议版本。0 表示 0.1.2 及更早的 agent。
	ProtocolVersion int `json:"protocol_version"`
	// Capabilities 是能力标签。空表示只具备 BaselineCaps。
	Capabilities []string `json:"capabilities,omitempty"`
}

// Welcome 是 hub 对 hello 的应答。
type Welcome struct {
	NodeID string `json:"node_id"`
	// ServerTime 让 agent 校正本地时钟偏差。
	ServerTime time.Time `json:"server_time"`
	// Requeue 是 hub 认为「你还在跑」的任务，用来与 agent 的 Running 对账。
	Requeue []JobSpec `json:"requeue,omitempty"`
	// Cancel 是 hub 要求立刻停止且不必上报结果的任务。
	Cancel []string `json:"cancel,omitempty"`
}

// Heartbeat 每 15 秒一次。
type Heartbeat struct {
	NodeID           string             `json:"node_id"`
	Metrics          Metrics            `json:"metrics"`
	Running          []string           `json:"running,omitempty"`
	Workspaces       []WorkspaceSummary `json:"workspaces,omitempty"`
	WorkspacesSynced bool               `json:"workspaces_synced,omitempty"`
}

// ---------------------------------------------------------------------------
// 任务
// ---------------------------------------------------------------------------

// JobStatus 五态机：queued → running → done / failed / unknown。
type JobStatus string

const (
	Queued  JobStatus = "queued"
	Running JobStatus = "running"
	Done    JobStatus = "done"
	Failed  JobStatus = "failed"
	// Unknown 表示执行中途失联。与 failed 严格区分：它可能已经改了现场配置，
	// 绝不能自动重跑，只能人工确认。
	Unknown JobStatus = "unknown"
)

// Terminal 表示任务已经不会自己变化了。
func (s JobStatus) Terminal() bool { return s == Done || s == Failed || s == Unknown }

// Success 只对 done 成立。
func (s JobStatus) Success() bool { return s == Done }

// JobKind 决定 agent 走哪条执行路径。
type JobKind string

const (
	KindShell  JobKind = "shell"  // 本地命令
	KindTail   JobKind = "tail"   // 远端读日志并本地过滤
	KindGet    JobKind = "get"    // 拉文件
	KindPut    JobKind = "put"    // 推文件
	KindDirect JobKind = "direct" // 结构化直连文件操作（fetch/send/stat）
	KindSync   JobKind = "sync"   // V2：目录增量同步
)

// DirectOp 是 direct 任务的固定操作类型。路径永远走 JobSpec.RemotePath 字段，
// 不拼接进任何 shell 命令字符串。
type DirectOp string

const (
	DirectFetch DirectOp = "fetch" // 节点从 URL 拉取文件并写到 RemotePath
	DirectSend  DirectOp = "send"  // 节点把 RemotePath 推到 URL
	DirectStat  DirectOp = "stat"  // 只查询 RemotePath 的字节数
)

// DirectSpec 是直连文件传输的结构化参数。
// URL 含一次性随机令牌，不进 shell、不进审计/日志原文。
// TLSFingerprint 用于钉死本机临时 HTTPS 端点的证书身份。
type DirectSpec struct {
	Op             DirectOp `json:"op"`
	URL            string   `json:"url,omitempty"`
	TLSFingerprint string   `json:"tls_fingerprint,omitempty"`
	SHA256         string   `json:"sha256,omitempty"`
	Size           int64    `json:"size,omitempty"`
}

// DirectMaxBytes 是单次直连文件传输的硬上限（16 GiB）。
// 它只是防止异常传输占满磁盘的护栏：声明了大小就按声明值精确限制，
// 没声明大小（旧调用方/stat 失败）时最多读这么多。
const DirectMaxBytes int64 = 16 << 30

// JobSpec 是派活的全部信息。agent 收到后按 attempt + LeaseToken 做防覆盖。
type JobSpec struct {
	JobID   string  `json:"job_id"`
	BatchID string  `json:"batch_id,omitempty"`
	Kind    JobKind `json:"kind"`
	Cmd     string  `json:"cmd,omitempty"`
	// Tail/Get/Put 用到的远端路径。
	RemotePath string `json:"remote_path,omitempty"`
	LocalPath  string `json:"local_path,omitempty"`
	// Grep 是 tail 的本地过滤正则，在 agent 侧执行，避免把整份日志传回来。
	Grep       string `json:"grep,omitempty"`
	Lines      int    `json:"lines,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
	// Attempt 从 1 开始递增，每次重新派发 +1。
	Attempt int `json:"attempt"`
	// LeaseToken 本次派发的随机令牌。agent 上报时必须原样带回，
	// 与 Attempt 一起防止断线恢复的旧结果覆盖新结果。
	LeaseToken string `json:"lease_token"`
	// Cwd 是执行目录。空表示 agent 工作目录。hub 已按受管目录校验过。
	Cwd string `json:"cwd,omitempty"`
	// AllowedDirs 是受管目录清单，由 hub 从节点配置注入。
	// agent 必须在本机用它再做一次真实路径校验，不能只信 hub。
	AllowedDirs []string `json:"allowed_dirs,omitempty"`
	// Direct 是 KindDirect 任务的结构化参数。
	Direct *DirectSpec `json:"direct,omitempty"`
}

// OutputChunk 是运行中的输出片段，按 Seq 递增。
type OutputChunk struct {
	JobID  string `json:"job_id"`
	Seq    int64  `json:"seq"`
	Stream string `json:"stream"` // stdout / stderr
	Data   string `json:"data"`
}

// JobResult 是任务终态。
type JobResult struct {
	JobID      string    `json:"job_id"`
	Attempt    int       `json:"attempt"`
	LeaseToken string    `json:"lease_token"`
	Status     JobStatus `json:"status"`
	ExitCode   int       `json:"exit_code"`
	// TermReason 说明为什么结束：timeout / cancelled / exit_nonzero / ...
	TermReason TermReason `json:"term_reason,omitempty"`
	// Summary 是头尾截断后的摘要，直接进数据库。
	Summary string `json:"summary,omitempty"`
	// LogPath 是 agent 侧保留的完整日志路径。
	LogPath    string    `json:"log_path,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Err        string    `json:"err,omitempty"`
}

// Cancel 是 hub 撤销任务。
type Cancel struct {
	JobID string `json:"job_id"`
	// Force 为真时直接杀进程树。
	Force bool `json:"force"`
}

// ---------------------------------------------------------------------------
// REST 请求/响应
// ---------------------------------------------------------------------------

// SubmitRequest 是 CLI 提交任务的请求体。
type SubmitRequest struct {
	TargetNode string `json:"target_node,omitempty"`
	Pool       string `json:"pool,omitempty"`
	// Size 是任务体量提示：small 只挑高权重快节点，large 允许全池分摊。
	// 空值等同于 large，兼容旧客户端；auto 由 CLI 在提交前归一成 small/large。
	Size string `json:"size,omitempty"`
	// ClientOS 是提交端所在系统（runtime.GOOS，如 windows/linux）。
	// 池派发只在这个系统相同的节点里选；定点 --node 不受限。
	ClientOS   string  `json:"client_os,omitempty"`
	Need       string  `json:"need,omitempty"` // V2：cpu>=4,ram>=8G,tag=jdk17
	Kind       JobKind `json:"kind"`
	Cmd        string  `json:"cmd,omitempty"`
	RemotePath string  `json:"remote_path,omitempty"`
	LocalPath  string  `json:"local_path,omitempty"`
	Grep       string  `json:"grep,omitempty"`
	Lines      int     `json:"lines,omitempty"`
	TimeoutSec int     `json:"timeout_sec,omitempty"`
	Cwd        string  `json:"cwd,omitempty"`
	// Direct 是 KindDirect 任务的结构化参数（op / url / tls_fingerprint / sha256 / size）。
	Direct    *DirectSpec `json:"direct,omitempty"`
	Retryable bool        `json:"retryable,omitempty"`
	// Priority 是任务优先级 1..5，默认 3（普通）；数值越高越先执行。
	Priority int `json:"priority,omitempty"`
	// ConfirmDanger 明确表示「这条高危命令我确认执行」。CLI 由 --yes 置位。
	ConfirmDanger bool `json:"confirm_danger,omitempty"`
	// AllowDraining 允许这条任务在节点 DRAINING 时仍提交。
	// 只给升级/维护流程用：先排水、等存量归零，再靠这条任务拉起游离的部署进程。
	AllowDraining bool `json:"allow_draining,omitempty"`
	// RequestID 是调用方自己生成的幂等键。超时重试带同一个键不会重复执行。
	RequestID string `json:"request_id,omitempty"`
}

// SubmitResponse 返回 job_id（确定性派发）或 batch_id（池派发）。
type SubmitResponse struct {
	JobID   string `json:"job_id,omitempty"`
	BatchID string `json:"batch_id,omitempty"`
	NodeID  string `json:"node_id,omitempty"`
	// Deduped 为真表示命中了已有 request_id，返回的是原任务。
	Deduped bool `json:"deduped,omitempty"`
}

// NodeView 是 CLI 看节点用的视图，字段直接对应 nodes 表。
type NodeView struct {
	NodeID     string            `json:"node_id"`
	Alias      string            `json:"alias,omitempty"`
	Hostname   string            `json:"hostname"`
	OS         string            `json:"os"`
	Arch       string            `json:"arch"`
	CPUModel   string            `json:"cpu_model"`
	CPUCores   int               `json:"cpu_cores"`
	RAMTotalM  int64             `json:"ram_total_mb"`
	Runtimes   map[string]string `json:"runtimes,omitempty"`
	ConnStatus ConnStatus        `json:"conn_status"`
	AdminState AdminState        `json:"admin_state"`
	Eligible   bool              `json:"eligible"`
	ActiveJobs int               `json:"active_jobs"`
	CPUPct     float64           `json:"cpu_pct"`
	RAMAvailM  int64             `json:"ram_avail_mb"`
	DiskAvailM int64             `json:"disk_avail_mb"`
	LastSeenAt time.Time         `json:"last_seen_at"`
	Pools      []string          `json:"pools,omitempty"`
	Metered    bool              `json:"metered"`
	// 以下字段来自 nodes.yaml，供 CLI / UI 编辑节点时回显；老 hub 不返回时为零值。
	MaxSlots      int  `json:"max_slots,omitempty"`
	AllowOverflow bool `json:"allow_overflow,omitempty"`
	Weight        int  `json:"weight"`
	// DispatchStrength 是设备设置里的「任务派发强度」预设：low / default / high。
	DispatchStrength string `json:"dispatch_strength,omitempty"`
	// EffectiveWeight 是 hub 按强度和硬件算出的最终池任务权重（只读展示）。
	EffectiveWeight int      `json:"effective_weight,omitempty"`
	QueuedJobs      int      `json:"queued_jobs,omitempty"`
	AllowedDirs     []string `json:"allowed_dirs,omitempty"`
	Note            string   `json:"note,omitempty"`
	VIP             int      `json:"vip,omitempty"`
	Caps            []string `json:"capabilities,omitempty"`
	AgentVersion    string   `json:"agent_version,omitempty"`
	ProtoVersion    int      `json:"protocol_version,omitempty"`
	// Stale 表示连接还挂着但心跳已过期，此时动态指标不可信。
	Stale bool `json:"stale,omitempty"`
	// PendingSince 非零表示「已登记但一次都没连过」，值是登记时间。
	// 超过 hub 的 pending_ttl_hours 会被自动回收。
	PendingSince time.Time `json:"pending_since,omitzero"`
}

// JobView 是 CLI 看任务用的视图。
type JobView struct {
	JobID      string     `json:"job_id"`
	BatchID    string     `json:"batch_id,omitempty"`
	TargetNode string     `json:"target_node"`
	Pool       string     `json:"pool,omitempty"`
	Kind       JobKind    `json:"kind"`
	Cmd        string     `json:"cmd,omitempty"`
	Status     JobStatus  `json:"status"`
	Attempt    int        `json:"attempt"`
	ExitCode   int        `json:"exit_code"`
	TermReason TermReason `json:"term_reason,omitempty"`
	Cwd        string     `json:"cwd,omitempty"`
	TimeoutSec int        `json:"timeout_sec,omitempty"`
	Priority   int        `json:"priority"`
	Summary    string     `json:"output_summary,omitempty"`
	LogPath    string     `json:"output_path,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	// FinishedAt 第一次进终态的时刻，未知/人工处置后不再变。零值表示还没结束。
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// JobGCRequest 是 /v1/jobs/gc 的请求体。实际删除必须显式 confirm=true；
// 默认按 dry-run 处理，避免 UI/脚本误清历史。All=true 时忽略时间限制，
// 清理全部 done/failed 任务。
type JobGCRequest struct {
	OlderThanMinutes int      `json:"older_than_minutes"`
	All              bool     `json:"all,omitempty"`
	Statuses         []string `json:"statuses"`
	DryRun           bool     `json:"dry_run"`
	Confirm          bool     `json:"confirm"`
}

// JobGCResponse 的 candidates 是命中数；dry-run 时 deleted 恒为 0。
type JobGCResponse struct {
	Candidates int  `json:"candidates"`
	Deleted    int  `json:"deleted"`
	DryRun     bool `json:"dry_run"`
}

// ErrorResponse 是统一的错误体。
type ErrorResponse struct {
	Error string `json:"error"`
}
