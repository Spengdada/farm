// Package storage 封装 SQLite：WAL 模式、单写协程串行提交、版本化迁移、每小时在线备份。
//
// 为什么单写协程：modernc.org/sqlite 是纯 Go 实现，WAL 下读写可以并发，
// 但多个写事务并发时仍会相互 SQLITE_BUSY 重试。把所有写操作收敛到一个
// goroutine 上串行执行，可以彻底消掉这类抖动，代价只有队列上的一次 channel 传递。
//
// 槽位的唯一真相也在库里：nodes.active_slots 是实时子查询，不是缓存。
// hub 重启后不需要重建任何内存计数，读出来就是对的。
package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
)

// 类型别名：storage 只做持久化，不认识业务语义，但对外签名要跟 protocol 一致，
// 免得调用方来回转换。
type (
	ConnStatus = protocol.ConnStatus
	JobStatus  = protocol.JobStatus
	JobKind    = protocol.JobKind
	NodeView   = protocol.NodeView
	Metrics    = protocol.Metrics
	AdminState = protocol.AdminState
	TermReason = protocol.TermReason
)

const (
	Online  = protocol.Online
	Offline = protocol.Offline
	Queued  = protocol.Queued
	Running = protocol.Running
	Done    = protocol.Done
	Failed  = protocol.Failed
	Unknown = protocol.Unknown

	AdminEnabled  = protocol.AdminEnabled
	AdminDraining = protocol.AdminDraining
	AdminDisabled = protocol.AdminDisabled
)

// ErrNotFound 表示查无此记录。
var ErrNotFound = errors.New("storage: not found")

// ErrLeaseRejected 表示上报的 attempt/lease_token 已过期，属于断线恢复的旧结果。
var ErrLeaseRejected = errors.New("storage: stale lease")

// ErrNoSlot 表示任务排着队，但节点槽位已满。
var ErrNoSlot = errors.New("storage: no free slot")

// JobRecord 是 jobs 表的完整行。
type JobRecord struct {
	JobID      string
	BatchID    string
	TargetNode string
	Pool       string
	Kind       JobKind
	Cmd        string
	RemotePath string
	LocalPath  string
	Grep       string
	Lines      int
	TimeoutSec int
	Priority   int
	Cwd        string
	// Direct 是 KindDirect 任务的结构化参数；nil 表示其他类型任务。
	Direct        *protocol.DirectSpec
	RequestID     string
	Status        JobStatus
	TermReason    TermReason
	Retryable     bool
	AllowDraining bool
	Attempt       int
	LeaseToken    string
	ExitCode      int
	Summary       string
	LogPath       string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// FinishedAt 是第一次进入终态（done/failed/unknown）的时刻。
	// 之后的人工处置、补写结果都不许再动它，否则耗时会被改写成假的。
	FinishedAt time.Time
}

// JobFilter 是任务列表的查询条件；空字段表示不过滤。
type JobFilter struct {
	NodeID string
	// Status 是单状态兼容字段；Statuses 非空时优先，按 IN 匹配。
	Status   JobStatus
	Statuses []JobStatus
	Limit    int
	// Offset 用于分页；配合 CountJobsFiltered 才能算 has_more。
	Offset int
}

// Store 是全局唯一的数据入口。
type Store struct {
	db   *sql.DB
	wq   chan writeOp
	done chan struct{}
	once sync.Once
	wg   sync.WaitGroup
}

type writeOp struct {
	fn   func(context.Context, *sql.DB) error
	errc chan error
}

// ---------------------------------------------------------------------------
// 打开与迁移
// ---------------------------------------------------------------------------

// Open 打开（或创建）数据库，跑完迁移后启动单写协程。
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("storage: mkdir: %w", err)
	}
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: open: %w", err)
	}
	// 单写协程已经保证串行，这里限制连接数避免意外并发写。
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}

	s := &Store{
		db:   db,
		wq:   make(chan writeOp, 256),
		done: make(chan struct{}),
	}
	s.wg.Add(1)
	go s.writeLoop()
	return s, nil
}

func (s *Store) writeLoop() {
	defer s.wg.Done()
	for {
		select {
		case op := <-s.wq:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := op.fn(ctx, s.db)
			cancel()
			op.errc <- err
		case <-s.done:
			// 撤离前把队列里剩下的写完，避免正常关闭时丢审计记录。
			for {
				select {
				case op := <-s.wq:
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					err := op.fn(ctx, s.db)
					cancel()
					op.errc <- err
				default:
					return
				}
			}
		}
	}
}

// write 把一次写操作排进单写协程。
func (s *Store) write(ctx context.Context, fn func(context.Context, *sql.DB) error) error {
	op := writeOp{fn: fn, errc: make(chan error, 1)}
	select {
	case s.wq <- op:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return errors.New("storage: closed")
	}
	select {
	case err := <-op.errc:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close 关库。
func (s *Store) Close() error {
	s.once.Do(func() { close(s.done) })
	s.wg.Wait()
	return s.db.Close()
}

// DB 暴露底层连接，仅供备份等只读操作使用。
func (s *Store) DB() *sql.DB { return s.db }

// SchemaVersion 返回当前库版本，供启动日志与排查使用。
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v)
	return v, err
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMS(v int64) time.Time { return time.UnixMilli(v) }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// 节点
// ---------------------------------------------------------------------------

// UpsertNode 在 hello 时写入硬件画像与能力。
// 不碰 admin_state —— 那是管理意图，只有管理端点能改。
func (s *Store) UpsertNode(ctx context.Context, n NodeView) error {
	rj, _ := json.Marshal(n.Runtimes)
	caps := n.Caps
	if len(caps) == 0 {
		caps = protocol.BaselineCaps()
	}
	cj, _ := json.Marshal(caps)
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := ms(time.Now())
		_, err := db.ExecContext(ctx, `
INSERT INTO nodes (node_id, hostname, os, arch, cpu_model, cpu_cores, ram_total_mb,
                   runtimes_json, caps_json, agent_version, proto_version,
                   conn_status, last_seen_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(node_id) DO UPDATE SET
  hostname=excluded.hostname,
  os=excluded.os,
  arch=excluded.arch,
  cpu_model=excluded.cpu_model,
  cpu_cores=excluded.cpu_cores,
  ram_total_mb=excluded.ram_total_mb,
  runtimes_json=excluded.runtimes_json,
  caps_json=excluded.caps_json,
  agent_version=excluded.agent_version,
  proto_version=excluded.proto_version,
  conn_status=excluded.conn_status,
  last_seen_at=excluded.last_seen_at,
  updated_at=excluded.updated_at`,
			n.NodeID, n.Hostname, n.OS, n.Arch, n.CPUModel, n.CPUCores, n.RAMTotalM,
			string(rj), string(cj), n.AgentVersion, n.ProtoVersion,
			string(Online), now, now)
		return err
	})
}

// SetConn 只改连接状态。OFFLINE 时顺手清掉 eligible。
func (s *Store) SetConn(ctx context.Context, nodeID string, st ConnStatus) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := ms(time.Now())
		if st == Offline {
			_, err := db.ExecContext(ctx, `UPDATE nodes SET conn_status=?, eligible=0, updated_at=? WHERE node_id=?`,
				string(st), now, nodeID)
			return err
		}
		_, err := db.ExecContext(ctx, `UPDATE nodes SET conn_status=?, updated_at=? WHERE node_id=?`,
			string(st), now, nodeID)
		return err
	})
}

// MarkAllNodesOffline 在 hub 启动时把上次进程遗留的 ONLINE 全部改回 OFFLINE。
// conn_status 是「客观连接事实」，进程重启后旧连接已经不存在，不能继续显示在线；
// 每个 agent 重连的 Hello 会通过 UpsertNode 把状态写回 ONLINE。
func (s *Store) MarkAllNodesOffline(ctx context.Context) (int64, error) {
	var n int64
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		res, err := db.ExecContext(ctx,
			`UPDATE nodes SET conn_status=?, eligible=0, updated_at=? WHERE conn_status<>?`,
			string(Offline), ms(time.Now()), string(Offline))
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// SetAdminState 改管理意图。心跳不会碰这一列。
func (s *Store) SetAdminState(ctx context.Context, nodeID string, st AdminState) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `UPDATE nodes SET admin_state=?, updated_at=? WHERE node_id=?`,
			string(st.OrDefault()), ms(time.Now()), nodeID)
		return err
	})
}

// RenameNodeRow 把节点状态行搬到新 id 下。
//
// 为什么要搬：nodes 表那行是 agent 第一次 Hello 时写的，id 就是主键。节点改名后
// 不搬的话，旧 id 那行会一直留在库里——而列表是以配置为底再叠库的，于是列表里会多出
// 一个既不认识、也没人管的幽灵节点。搬过去顺带保住了运维指标和历史连接状态的连续性。
// 历史任务（jobs.target_node）不动，那是事实记录，本来就该留在旧 id 下。
func (s *Store) RenameNodeRow(ctx context.Context, oldID, newID string) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `UPDATE nodes SET node_id=?, updated_at=? WHERE node_id=?`,
			newID, ms(time.Now()), oldID)
		return err
	})
}

// UpdateMetrics 处理心跳：只写指标与在线时间，绝不写状态列。
func (s *Store) UpdateMetrics(ctx context.Context, nodeID string, m Metrics, elig bool) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := ms(time.Now())
		_, err := db.ExecContext(ctx, `
UPDATE nodes SET cpu_pct=?, ram_avail_mb=?, disk_avail_mb=?,
                 eligible=?, last_seen_at=?, updated_at=?
WHERE node_id=?`,
			m.CPUPct, m.RAMAvailM, m.DiskAvailM, boolInt(elig), now, now, nodeID)
		return err
	})
}

// GetNode 查单个节点。
func (s *Store) GetNode(ctx context.Context, nodeID string) (NodeView, error) {
	row := s.db.QueryRowContext(ctx, selectNodeSQL+` WHERE node_id=?`, nodeID)
	return scanNode(row)
}

// ListNodes 列出全部节点。槽位实时算，不读缓存列。
func (s *Store) ListNodes(ctx context.Context) ([]NodeView, error) {
	rows, err := s.db.QueryContext(ctx, selectNodeSQL+` ORDER BY node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NodeView
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

const selectNodeSQL = `
SELECT n.node_id, n.hostname, n.os, n.arch, n.cpu_model, n.cpu_cores, n.ram_total_mb,
       n.runtimes_json, n.conn_status, n.admin_state, n.eligible,
       (SELECT COUNT(*) FROM jobs j WHERE j.target_node = n.node_id AND j.status='running') AS running_now,
       (SELECT COUNT(*) FROM jobs j WHERE j.target_node = n.node_id AND j.status='queued') AS queued_now,
       n.cpu_pct, n.ram_avail_mb, n.disk_avail_mb, n.last_seen_at,
       n.caps_json, n.agent_version, n.proto_version
FROM nodes n`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanNode(r rowScanner) (NodeView, error) {
	var n NodeView
	var runtimes, conn, admin, caps string
	var elig int
	var lastSeen int64
	err := r.Scan(&n.NodeID, &n.Hostname, &n.OS, &n.Arch, &n.CPUModel, &n.CPUCores,
		&n.RAMTotalM, &runtimes, &conn, &admin, &elig, &n.ActiveJobs, &n.QueuedJobs, &n.CPUPct,
		&n.RAMAvailM, &n.DiskAvailM, &lastSeen, &caps, &n.AgentVersion, &n.ProtoVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return n, ErrNotFound
	}
	if err != nil {
		return n, err
	}
	n.ConnStatus = ConnStatus(conn)
	n.AdminState = AdminState(admin).OrDefault()
	n.Eligible = elig != 0
	n.LastSeenAt = fromMS(lastSeen)
	_ = json.Unmarshal([]byte(runtimes), &n.Runtimes)
	_ = json.Unmarshal([]byte(caps), &n.Caps)
	return n, nil
}

// MarkNodeOfflineIfCurrent 只在「这条连接仍是当前连接」时标离线。
// 旧会话退出时若无条件写 OFFLINE，会把刚重连成功的新会话标掉。
func (s *Store) MarkNodeOfflineIfCurrent(ctx context.Context, nodeID string, current bool) (bool, error) {
	if !current {
		return false, nil
	}
	return true, s.SetConn(ctx, nodeID, Offline)
}

// ---------------------------------------------------------------------------
// 任务
// ---------------------------------------------------------------------------

// CreateJob 落一条 queued 记录。
// 带 RequestID 且已存在时返回已存在的 job_id（不新建），调用方据此做幂等回放。
func (s *Store) CreateJob(ctx context.Context, j JobRecord) (string, error) {
	var dup string
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		if j.RequestID != "" {
			var existing string
			serr := db.QueryRowContext(ctx, `SELECT job_id FROM jobs WHERE request_id=?`, j.RequestID).Scan(&existing)
			switch {
			case serr == nil:
				dup = existing
				return nil
			case errors.Is(serr, sql.ErrNoRows):
				// 继续插入
			default:
				return serr
			}
		}
		now := ms(time.Now())
		timeout := j.TimeoutSec
		if timeout <= 0 {
			timeout = 300
		}
		priority := j.Priority
		if priority < 1 {
			priority = 3
		}
		if priority > 5 {
			priority = 5
		}
		directJSON := ""
		if j.Direct != nil {
			b, merr := json.Marshal(j.Direct)
			if merr != nil {
				return merr
			}
			directJSON = string(b)
		}
		_, err := db.ExecContext(ctx, `
INSERT INTO jobs (job_id, batch_id, target_node, pool, kind, cmd, remote_path, local_path,
                  grep, lines, timeout_sec, priority, cwd, direct_json, request_id, status, term_reason,
                  retryable, allow_draining, attempt, lease_token, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			j.JobID, j.BatchID, j.TargetNode, j.Pool, string(j.Kind), j.Cmd, j.RemotePath, j.LocalPath,
			j.Grep, j.Lines, timeout, priority, j.Cwd, directJSON, j.RequestID, string(Queued), string(protocol.TermNone),
			boolInt(j.Retryable), boolInt(j.AllowDraining), 0, "", now, now)
		return err
	})
	return dup, err
}

// ClaimNext 领走该节点最早的一条 queued 任务。
// 「有空位才领取」在同一写事务内判定，所以 hub 重启后也不会超发。
func (s *Store) ClaimNext(ctx context.Context, nodeID string, maxSlots int, lease string) (JobRecord, bool, error) {
	var jobID string
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		if maxSlots <= 0 {
			maxSlots = 1
		}
		var running int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE target_node=? AND status=?`,
			nodeID, string(Running)).Scan(&running); err != nil {
			return err
		}
		if running >= maxSlots {
			return ErrNoSlot
		}
		serr := db.QueryRowContext(ctx, `
SELECT job_id FROM jobs WHERE target_node=? AND status=?
ORDER BY priority DESC, created_at LIMIT 1`,
			nodeID, string(Queued)).Scan(&jobID)
		if errors.Is(serr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if serr != nil {
			return serr
		}
		res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, attempt=attempt+1, lease_token=?, finished_at=0, updated_at=?
WHERE job_id=? AND status=?`,
			string(Running), lease, ms(time.Now()), jobID, string(Queued))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseRejected
		}
		return nil
	})
	switch {
	case errors.Is(err, ErrNotFound):
		return JobRecord{}, false, nil
	case errors.Is(err, ErrNoSlot):
		return JobRecord{}, false, ErrNoSlot
	case err != nil:
		return JobRecord{}, false, err
	}
	rec, err := s.GetJob(ctx, jobID)
	if err != nil {
		return JobRecord{}, false, err
	}
	return rec, true, nil
}

// FinishJob 上报终态，允许 running 或 unknown → 终态。
// attempt + lease_token 必须与当前行完全一致：新一轮 attempt 已接管时无条件拒收。
func (s *Store) FinishJob(ctx context.Context, jobID string, attempt int, lease string,
	st JobStatus, exit int, reason TermReason, summary, logPath string) error {
	summary = redact.Text(summary)
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := ms(time.Now())
		res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, exit_code=?, term_reason=?, output_summary=?, output_path=?,
                finished_at = CASE WHEN finished_at = 0 THEN ? ELSE finished_at END,
                updated_at=?
WHERE job_id=? AND attempt=? AND lease_token=? AND status IN (?,?)`,
			string(st), exit, string(reason), summary, logPath, now, now,
			jobID, attempt, lease, string(Running), string(Unknown))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseRejected
		}
		return nil
	})
}

// RequeueJobBack 退回队列并挪到队尾。
// 用在「源文件还没到」这类要等的情况：原地不动的话 ClaimNext 每次还是先取到它，
// 后面的任务永远排不上，每 3 秒空转一次。
//
// created_at 取 max(now, 当前队列最大 +1ms)：同一毫秒内先建的任务和这次 requeue
// 会撞时间戳，只按 now 排的话它可能还是队头，「退到队尾」就名不副实。
func (s *Store) RequeueJobBack(ctx context.Context, jobID string, attempt int, lease string) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := ms(time.Now())
		var maxQueued int64
		if err := db.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(created_at),0) FROM jobs WHERE target_node=(SELECT target_node FROM jobs WHERE job_id=?) AND status=?`,
			jobID, string(Queued)).Scan(&maxQueued); err != nil {
			return err
		}
		moved := now
		if maxQueued >= moved {
			moved = maxQueued + 1
		}
		res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, lease_token='', finished_at=0, created_at=?, updated_at=?
WHERE job_id=? AND attempt=? AND lease_token=? AND status=?`,
			string(Queued), moved, now, jobID, attempt, lease, string(Running))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseRejected
		}
		return nil
	})
}

// CancelQueued 撤销一条还在队列里的任务。
// 它从没派给任何 agent，直接落终态即可 —— 不要走 FinishJob：那条 SQL 只认
// running / unknown，queued 永远命中 0 行，调用方会拿到一个假的「租约冲突」。
func (s *Store) CancelQueued(ctx context.Context, jobID, note string) error {
	note = redact.Text(note)
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := ms(time.Now())
		res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, exit_code=-1, term_reason=?, output_summary=?, finished_at=?, updated_at=?
WHERE job_id=? AND status=?`,
			string(Failed), string(protocol.TermCancelled), note, now, now, jobID, string(Queued))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseRejected
		}
		return nil
	})
}

// RequeueJob 把运行中的任务退回队列（派发失败时用）。
func (s *Store) RequeueJob(ctx context.Context, jobID string, attempt int, lease string) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, lease_token='', finished_at=0, updated_at=?
WHERE job_id=? AND attempt=? AND lease_token=? AND status=?`,
			string(Queued), ms(time.Now()), jobID, attempt, lease, string(Running))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseRejected
		}
		return nil
	})
}

// RequeueUnknown 把 unknown 任务重新入队。只允许人工触发。
func (s *Store) RequeueUnknown(ctx context.Context, jobID string, note string) error {
	note = redact.Text(note)
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, lease_token='', finished_at=0, term_reason='', output_summary=?, updated_at=?
WHERE job_id=? AND status=?`,
			string(Queued), "人工重试："+note, ms(time.Now()), jobID, string(Unknown))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseRejected
		}
		return nil
	})
}

// ResolveJob 人工判定 unknown 的真实结果。不自动清理、不自动重跑。
// finished_at 保持第一次进入 unknown 的时刻，人工处置只改结论，不改历史耗时。
func (s *Store) ResolveJob(ctx context.Context, jobID string, st JobStatus, note string) error {
	note = redact.Text(note)
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := ms(time.Now())
		res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, term_reason=?, output_summary=?,
                finished_at = CASE WHEN finished_at = 0 THEN ? ELSE finished_at END,
                updated_at=?
WHERE job_id=? AND status=?`,
			string(st), string(protocol.TermManual), "人工判定："+note, now, now,
			jobID, string(Unknown))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseRejected
		}
		return nil
	})
}

// MarkNodeJobsUnknown 在节点掉线时把它的 running 任务标成 unknown。
// 非幂等任务不回队列：它们可能已经改了现场，重跑比未知更危险。
func (s *Store) MarkNodeJobsUnknown(ctx context.Context, nodeID string) ([]string, error) {
	var ids []string
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(ctx, `SELECT job_id FROM jobs WHERE target_node=? AND status=?`,
			nodeID, string(Running))
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if len(ids) == 0 {
			return nil
		}
		now := ms(time.Now())
		_, err = db.ExecContext(ctx, `
UPDATE jobs SET status=?, term_reason=?, finished_at=?, updated_at=? WHERE target_node=? AND status=?`,
			string(Unknown), string(protocol.TermAgentLost), now, now, nodeID, string(Running))
		return err
	})
	return ids, err
}

// SweepQueued 把排队超过 ttl 的任务判 failed/queue_timeout。
// 它们从未派发，不能标 unknown；unknown 只表示“可能已经执行、结果不明”。
func (s *Store) SweepQueued(ctx context.Context, ttl time.Duration) ([]string, error) {
	if ttl <= 0 {
		return nil, nil
	}
	var ids []string
	now := time.Now()
	cutoff := ms(now.Add(-ttl))
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(ctx, `SELECT job_id FROM jobs WHERE status=? AND updated_at < ?`,
			string(Queued), cutoff)
		if err != nil {
			return err
		}
		var candidates []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range candidates {
			res, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, term_reason=?, output_summary=?, finished_at=?, updated_at=?
WHERE job_id=? AND status=?`,
				string(Failed), string(protocol.TermQueueTimeout),
				fmt.Sprintf("排队超过 %s 未派发，已自动判失败", ttl),
				ms(now), ms(now), id, string(Queued))
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				ids = append(ids, id)
			}
		}
		return nil
	})
	return ids, err
}

// SweepStaleRunning 把「执行超时后仍挂 running」的任务收成 unknown。
// 覆盖 hub 崩溃、agent 静默失联这类没人发掉线事件的情况。
func (s *Store) SweepStaleRunning(ctx context.Context, grace time.Duration) ([]string, error) {
	var ids []string
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		now := time.Now()
		rows, err := db.QueryContext(ctx, `SELECT job_id, timeout_sec, updated_at FROM jobs WHERE status=?`,
			string(Running))
		if err != nil {
			return err
		}
		type cand struct {
			id      string
			expired bool
		}
		var cands []cand
		for rows.Next() {
			var id string
			var timeout int
			var updated int64
			if err := rows.Scan(&id, &timeout, &updated); err != nil {
				rows.Close()
				return err
			}
			if timeout <= 0 {
				timeout = 300
			}
			deadline := fromMS(updated).Add(time.Duration(timeout)*time.Second + grace)
			cands = append(cands, cand{id: id, expired: now.After(deadline)})
		}
		rows.Close()
		for _, c := range cands {
			if !c.expired {
				continue
			}
			if _, err := db.ExecContext(ctx, `
UPDATE jobs SET status=?, term_reason=?, output_summary=?, finished_at=?, updated_at=?
WHERE job_id=? AND status=?`,
				string(Unknown), string(protocol.TermAgentLost),
				"执行超时未见结果，判为未知", ms(now), ms(now), c.id, string(Running)); err == nil {
				ids = append(ids, c.id)
			}
		}
		return nil
	})
	return ids, err
}

// RunningJobs 取某节点当前 running 的任务，对账专用。
// 不能用「最近 N 条再筛 running」：跑了很久的老任务会被挤出窗口，
// 于是对账看不见它，等于永远放弃它。
func (s *Store) RunningJobs(ctx context.Context, nodeID string) ([]JobRecord, error) {
	rows, err := s.db.QueryContext(ctx, selectJobSQL+` WHERE target_node=? AND status=?`,
		nodeID, string(Running))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobRecord
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// GetJob 查单条。
func (s *Store) GetJob(ctx context.Context, jobID string) (JobRecord, error) {
	row := s.db.QueryRowContext(ctx, selectJobSQL+` WHERE job_id=?`, jobID)
	return scanJob(row)
}

// ListJobs 按创建时间倒序取最近 n 条；nodeID 非空时只看该节点。
func (s *Store) ListJobs(ctx context.Context, nodeID string, limit int) ([]JobRecord, error) {
	return s.ListJobsFiltered(ctx, JobFilter{NodeID: nodeID, Limit: limit})
}

// appendJobStatus 把单状态/多状态统一成 SQL 条件。Statuses 为空时退回 Status。
func appendJobStatus(where []string, args []any, f JobFilter) ([]string, []any) {
	statuses := f.Statuses
	if len(statuses) == 0 && f.Status != "" {
		statuses = []JobStatus{f.Status}
	}
	if len(statuses) == 0 {
		return where, args
	}
	ph := make([]string, len(statuses))
	for i, st := range statuses {
		ph[i] = "?"
		args = append(args, string(st))
	}
	return append(where, "status IN ("+strings.Join(ph, ", ")+")"), args
}

// ListJobsFiltered 按节点/状态过滤，按创建时间倒序。limit 默认 50，上限 500。
func (s *Store) ListJobsFiltered(ctx context.Context, f JobFilter) ([]JobRecord, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	q := selectJobSQL
	var where []string
	var args []any
	if f.NodeID != "" {
		where = append(where, "target_node=?")
		args = append(args, f.NodeID)
	}
	where, args = appendJobStatus(where, args, f)
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += ` ORDER BY created_at DESC LIMIT ? OFFSET ?`
	args = append(args, limit, f.Offset)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobRecord
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CountJobsFiltered 数同一组过滤条件下的总行数，给分页算 has_more。
func (s *Store) CountJobsFiltered(ctx context.Context, f JobFilter) (int, error) {
	q := `SELECT COUNT(*) FROM jobs`
	var where []string
	var args []any
	if f.NodeID != "" {
		where = append(where, "target_node=?")
		args = append(args, f.NodeID)
	}
	where, args = appendJobStatus(where, args, f)
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	var n int
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// GCJobs 删除 finished_at 早于 cutoff 的终态任务，返回命中的 job_id。
// cutoff 为零值表示不限时间，清理全部终态任务。dryRun 只查不删；
// 调用方负责再删对应的 output/<job>.log。
func (s *Store) GCJobs(ctx context.Context, cutoff time.Time, statuses []JobStatus, dryRun bool) ([]string, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	marks := make([]string, len(statuses))
	args := make([]any, 0, len(statuses)+1)
	for i, st := range statuses {
		if st != Done && st != Failed {
			return nil, fmt.Errorf("storage: GC 只允许 done/failed，收到 %s", st)
		}
		marks[i] = "?"
		args = append(args, string(st))
	}
	timeCond := ""
	if !cutoff.IsZero() {
		timeCond = " AND finished_at < ?"
		args = append(args, ms(cutoff))
	}
	var ids []string
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		q := `SELECT job_id FROM jobs WHERE status IN (` + strings.Join(marks, ",") +
			`) AND finished_at > 0` + timeCond + ` ORDER BY finished_at ASC`
		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		for _, id := range ids {
			if _, err := db.ExecContext(ctx,
				`DELETE FROM jobs WHERE job_id=? AND status IN (`+strings.Join(marks, ",")+`)`,
				append([]any{id}, args[:len(statuses)]...)...); err != nil {
				return err
			}
		}
		return nil
	})
	return ids, err
}

const selectJobSQL = `
SELECT job_id, batch_id, target_node, pool, kind, cmd, remote_path, local_path, grep, lines,
       timeout_sec, priority, cwd, direct_json, request_id, status, term_reason, retryable, allow_draining,
       attempt, lease_token, exit_code, output_summary, output_path, created_at, updated_at, finished_at
FROM jobs`

func scanJob(r rowScanner) (JobRecord, error) {
	var j JobRecord
	var kind, status, reason, directJSON string
	var retry, allowDraining int
	var created, updated, finished int64
	err := r.Scan(&j.JobID, &j.BatchID, &j.TargetNode, &j.Pool, &kind, &j.Cmd, &j.RemotePath,
		&j.LocalPath, &j.Grep, &j.Lines, &j.TimeoutSec, &j.Priority, &j.Cwd, &directJSON, &j.RequestID,
		&status, &reason, &retry, &allowDraining, &j.Attempt, &j.LeaseToken,
		&j.ExitCode, &j.Summary, &j.LogPath, &created, &updated, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return j, ErrNotFound
	}
	if err != nil {
		return j, err
	}
	if directJSON != "" {
		var d protocol.DirectSpec
		if err := json.Unmarshal([]byte(directJSON), &d); err != nil {
			return j, fmt.Errorf("storage: 解析 direct_json 失败: %w", err)
		}
		j.Direct = &d
	}
	j.Kind = JobKind(kind)
	j.Status = JobStatus(status)
	j.TermReason = TermReason(reason)
	j.Retryable = retry != 0
	j.AllowDraining = allowDraining != 0
	j.CreatedAt = fromMS(created)
	j.UpdatedAt = fromMS(updated)
	if finished > 0 {
		j.FinishedAt = fromMS(finished)
	}
	return j, nil
}

// ---------------------------------------------------------------------------
// 审计
// ---------------------------------------------------------------------------

// Audit 追加一条操作记录。失败不影响主流程。调用方负责先脱敏。
func (s *Store) Audit(ctx context.Context, caller, nodeID, action, target, status string) {
	target = redact.Text(target)
	_ = s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO audit_logs (caller, node_id, action, command_or_path, status, created_at)
VALUES (?,?,?,?,?,?)`, caller, nodeID, action, target, status, ms(time.Now()))
		return err
	})
}

// AuditFilter 是审计查询的过滤条件。BeforeID 用作游标：翻页时带上上一页最后一条的 id。
type AuditFilter struct {
	Caller   string
	NodeID   string
	Action   string
	Since    time.Time
	Until    time.Time
	BeforeID int64
	Limit    int
}

// AuditRecord 是一条审计记录，时间已从毫秒还原。
type AuditRecord struct {
	ID     int64     `json:"id"`
	Caller string    `json:"caller"`
	NodeID string    `json:"node_id"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

// ListAudit 按 id 倒序返回审计记录。只读，不经过写协程。
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	q := `SELECT id, caller, node_id, action, command_or_path, status, created_at FROM audit_logs`
	var where []string
	var args []any
	if f.Caller != "" {
		where = append(where, "caller=?")
		args = append(args, f.Caller)
	}
	if f.NodeID != "" {
		where = append(where, "node_id=?")
		args = append(args, f.NodeID)
	}
	if f.Action != "" {
		where = append(where, "action=?")
		args = append(args, f.Action)
	}
	if !f.Since.IsZero() {
		where = append(where, "created_at>=?")
		args = append(args, ms(f.Since))
	}
	if !f.Until.IsZero() {
		where = append(where, "created_at<?")
		args = append(args, ms(f.Until))
	}
	if f.BeforeID > 0 {
		where = append(where, "id<?")
		args = append(args, f.BeforeID)
	}
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRecord
	for rows.Next() {
		var r AuditRecord
		var at int64
		if err := rows.Scan(&r.ID, &r.Caller, &r.NodeID, &r.Action, &r.Target, &r.Status, &at); err != nil {
			return nil, err
		}
		r.At = time.UnixMilli(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountAudit 返回审计总行数，给指标用。
func (s *Store) CountAudit(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs`).Scan(&n)
	return n, err
}

// PruneAudit 删除 cutoff 之前的审计，单次最多 max 行，返回实际删除数。
// 分批删是为了不长时间占住写协程、也不让 WAL 一次涨太多。
func (s *Store) PruneAudit(ctx context.Context, cutoff time.Time, max int) (int64, error) {
	if max <= 0 {
		max = 2000
	}
	var n int64
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		res, err := db.ExecContext(ctx, `
DELETE FROM audit_logs WHERE id IN (
  SELECT id FROM audit_logs WHERE created_at < ? ORDER BY id LIMIT ?
)`, ms(cutoff), max)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// CountJobsByStatus 返回各状态任务数，给指标用。
func (s *Store) CountJobsByStatus(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM jobs GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int64)
	for rows.Next() {
		var st string
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// PoolBacklog 返回池任务的排队/运行数量；draining 靠它判断“存量跑完没有”。
func (s *Store) PoolBacklog(ctx context.Context) (queued, running int, err error) {
	err = s.db.QueryRowContext(ctx, `
SELECT
  COALESCE(SUM(CASE WHEN status=? THEN 1 ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN status=? THEN 1 ELSE 0 END),0)
FROM jobs WHERE pool<>'' AND status IN (?,?)`,
		string(Queued), string(Running), string(Queued), string(Running)).Scan(&queued, &running)
	return queued, running, err
}

// CountQueued 返回所有排队任务数，给 dispatchLoop 做空闲短路。
func (s *Store) CountQueued(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE status=?`, string(Queued)).Scan(&n)
	return n, err
}

// HasQueuedMaintenance 表示该节点有允许穿透排水的维护任务（升级/修复）。
// dispatch 在 DRAINING 状态下只放这一类任务过去。
func (s *Store) HasQueuedMaintenance(ctx context.Context, nodeID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE target_node=? AND status=? AND allow_draining=1`,
		nodeID, string(Queued)).Scan(&n)
	return n > 0, err
}

// ---------------------------------------------------------------------------
// 备份
// ---------------------------------------------------------------------------

// Backup 用 VACUUM INTO 做在线备份，再按保留天数清理。
// 不能直接 cp 正在写的库文件——WAL 里还有没 checkpoint 的页。
func (s *Store) Backup(ctx context.Context, dir string, keepDays int) (string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	name := fmt.Sprintf("farm-%s.db", time.Now().Format("20060102-150405"))
	target := filepath.Join(dir, name)
	// 同一秒内备两次会撞名，而 VACUUM INTO 遇到已存在的文件直接失败 ——
	// 失败是被忽略的，等于这次备份凭空消失。名字撞了就加序号。
	for i := 1; ; i++ {
		if _, err := os.Stat(target); os.IsNotExist(err) {
			break
		}
		target = filepath.Join(dir, fmt.Sprintf("farm-%s-%d.db", time.Now().Format("20060102-150405"), i))
	}
	// VACUUM INTO 不接受绑定参数，路径必须先转义。
	safe := strings.ReplaceAll(target, "'", "''")
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO '`+safe+`'`); err != nil {
		return "", fmt.Errorf("storage: backup: %w", err)
	}
	if keepDays > 0 {
		entries, err := os.ReadDir(dir)
		if err == nil {
			cutoff := time.Now().AddDate(0, 0, -keepDays)
			for _, e := range entries {
				if e.IsDir() || !strings.HasPrefix(e.Name(), "farm-") || !strings.HasSuffix(e.Name(), ".db") {
					continue
				}
				if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
					_ = os.Remove(filepath.Join(dir, e.Name()))
				}
			}
		}
	}
	return target, nil
}

// BackupLoop 每小时备份一次，直到 ctx 取消。
//
// 启动时先补一次：纯 ticker 只在进程活着时走，重启比一小时更频繁就可能永远等不到那一次。
func (s *Store) BackupLoop(ctx context.Context, dir string, keepDays int) {
	if newest, ok := newestBackup(dir); !ok || time.Since(newest) > time.Hour {
		bctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		_, _ = s.Backup(bctx, dir, keepDays)
		cancel()
	}
	tk := time.NewTicker(time.Hour)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			bctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			_, _ = s.Backup(bctx, dir, keepDays)
			cancel()
		}
	}
}

// newestBackup 找目录里最新一份备份的时间；一份都没有时 ok=false。
func newestBackup(dir string) (time.Time, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, false
	}
	var newest time.Time
	found := false
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "farm-") || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !found || info.ModTime().After(newest) {
			newest = info.ModTime()
			found = true
		}
	}
	return newest, found
}
