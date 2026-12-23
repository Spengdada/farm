package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migration 是一次版本跃迁。stmts 按顺序执行，整条迁移在一个事务里，
// 失败就整条回滚，不会留下半截 schema。
//
// 纪律：只追加，不改历史项。历史库的形态已经被写进备份里了。
type migration struct {
	version int
	name    string
	stmts   []string
}

var migrations = []migration{
	{version: 1, name: "baseline", stmts: []string{
		`CREATE TABLE IF NOT EXISTS nodes (
  node_id       TEXT PRIMARY KEY,
  hostname      TEXT NOT NULL DEFAULT '',
  os            TEXT NOT NULL DEFAULT '',
  arch          TEXT NOT NULL DEFAULT '',
  cpu_model     TEXT NOT NULL DEFAULT '',
  cpu_cores     INTEGER NOT NULL DEFAULT 0,
  ram_total_mb  INTEGER NOT NULL DEFAULT 0,
  runtimes_json TEXT NOT NULL DEFAULT '{}',
  extra_json    TEXT NOT NULL DEFAULT '{}',
  conn_status   TEXT NOT NULL DEFAULT 'OFFLINE',
  eligible      INTEGER NOT NULL DEFAULT 0,
  active_slots  INTEGER NOT NULL DEFAULT 0,
  cpu_pct       REAL NOT NULL DEFAULT 0,
  ram_avail_mb  INTEGER NOT NULL DEFAULT 0,
  disk_avail_mb INTEGER NOT NULL DEFAULT 0,
  last_seen_at  INTEGER NOT NULL DEFAULT 0,
  updated_at    INTEGER NOT NULL DEFAULT 0
)`,
		`CREATE TABLE IF NOT EXISTS jobs (
  job_id         TEXT PRIMARY KEY,
  batch_id       TEXT NOT NULL DEFAULT '',
  target_node    TEXT NOT NULL DEFAULT '',
  pool           TEXT NOT NULL DEFAULT '',
  kind           TEXT NOT NULL DEFAULT 'shell',
  cmd            TEXT NOT NULL DEFAULT '',
  remote_path    TEXT NOT NULL DEFAULT '',
  local_path     TEXT NOT NULL DEFAULT '',
  grep           TEXT NOT NULL DEFAULT '',
  lines          INTEGER NOT NULL DEFAULT 0,
  status         TEXT NOT NULL DEFAULT 'queued',
  retryable      INTEGER NOT NULL DEFAULT 0,
  attempt        INTEGER NOT NULL DEFAULT 0,
  lease_token    TEXT NOT NULL DEFAULT '',
  exit_code      INTEGER NOT NULL DEFAULT -1,
  output_summary TEXT NOT NULL DEFAULT '',
  output_path    TEXT NOT NULL DEFAULT '',
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_status ON jobs(status)`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_batch  ON jobs(batch_id)`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_node   ON jobs(target_node)`,
		`CREATE TABLE IF NOT EXISTS audit_logs (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  caller          TEXT NOT NULL DEFAULT '',
  node_id         TEXT NOT NULL DEFAULT '',
  action          TEXT NOT NULL DEFAULT '',
  command_or_path TEXT NOT NULL DEFAULT '',
  status          TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_time ON audit_logs(created_at)`,
	}},

	{version: 2, name: "v0.1.3-调度与可靠性", stmts: []string{
		// 任务：真实超时、结束原因、幂等键、执行目录
		`ALTER TABLE jobs  ADD COLUMN timeout_sec  INTEGER NOT NULL DEFAULT 300`,
		`ALTER TABLE jobs  ADD COLUMN term_reason  TEXT    NOT NULL DEFAULT ''`,
		`ALTER TABLE jobs  ADD COLUMN request_id   TEXT    NOT NULL DEFAULT ''`,
		`ALTER TABLE jobs  ADD COLUMN cwd          TEXT    NOT NULL DEFAULT ''`,
		// 节点：管理意图与能力画像和连接状态彻底分开
		`ALTER TABLE nodes ADD COLUMN admin_state   TEXT    NOT NULL DEFAULT 'ENABLED'`,
		`ALTER TABLE nodes ADD COLUMN caps_json     TEXT    NOT NULL DEFAULT '[]'`,
		`ALTER TABLE nodes ADD COLUMN agent_version TEXT    NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN proto_version INTEGER NOT NULL DEFAULT 0`,
		// 历史 DRAINING 从连接状态里搬进管理状态
		`UPDATE nodes SET admin_state='DRAINING' WHERE conn_status='DRAINING'`,
		`UPDATE nodes SET conn_status='OFFLINE' WHERE conn_status NOT IN ('ONLINE','OFFLINE')`,
		// 幂等键只在非空时唯一
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_request ON jobs(request_id) WHERE request_id <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_claim ON jobs(target_node, status, created_at)`,
	}},

	{version: 3, name: "v0.1.4-结束时刻", stmts: []string{
		// 结束时冻结一次时间戳。没有它，「人工处置 unknown」会把 updated_at 往后推，
		// 一条跑了 16ms 的任务在 job inspect 里能显示成 3 分 26 秒。
		`ALTER TABLE jobs ADD COLUMN finished_at INTEGER NOT NULL DEFAULT 0`,
		`UPDATE jobs SET finished_at = updated_at WHERE status IN ('done','failed','unknown')`,
	}},

	{version: 4, name: "v0.2.2-调度权重与任务优先级", stmts: []string{
		// 3 = 普通。历史任务按普通优先级补齐，不改变已有队列的相对顺序。
		`ALTER TABLE jobs ADD COLUMN priority INTEGER NOT NULL DEFAULT 3`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_claim_priority ON jobs(target_node, status, priority DESC, created_at)`,
	}},

	{version: 5, name: "v0.2.9-维护任务可穿透排水", stmts: []string{
		// 升级流程：先 drain 节点，等存量任务归零，再投一条 allow_draining 的部署任务。
		// 没有这列，排水会把自己也拒之门外。
		`ALTER TABLE jobs ADD COLUMN allow_draining INTEGER NOT NULL DEFAULT 0`,
	}},

	{version: 6, name: "v1.0.1-结构化直连传输", stmts: []string{
		// direct 任务的结构化参数（op / url / tls_fingerprint / sha256 / size）。
		// 路径仍在 remote_path；URL 含一次性令牌，不写进 cmd，避免进审计与日志。
		`ALTER TABLE jobs ADD COLUMN direct_json TEXT NOT NULL DEFAULT ''`,
	}},

	{version: 7, name: "v1.0.4-公网MCP与OAuth", stmts: []string{
		`CREATE TABLE IF NOT EXISTS mcp_clients (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  client_id     TEXT NOT NULL UNIQUE,
  client_name   TEXT NOT NULL DEFAULT '',
  redirect_uris TEXT NOT NULL DEFAULT '[]',
  disabled      INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS mcp_auth_codes (
  id                    INTEGER PRIMARY KEY AUTOINCREMENT,
  code_hash             TEXT NOT NULL UNIQUE,
  client_id             TEXT NOT NULL,
  user_id               TEXT NOT NULL,
  redirect_uri          TEXT NOT NULL,
  code_challenge        TEXT NOT NULL,
  code_challenge_method TEXT NOT NULL,
  scope                 TEXT NOT NULL DEFAULT '',
  expires_at            INTEGER NOT NULL,
  used_at               INTEGER NOT NULL DEFAULT 0
)`,
		`CREATE TABLE IF NOT EXISTS mcp_tokens (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  token_hash   TEXT NOT NULL UNIQUE,
  token_type   TEXT NOT NULL,
  client_id    TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  scope        TEXT NOT NULL DEFAULT '',
  expires_at   INTEGER NOT NULL,
  revoked_at   INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL,
  rotated_from TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_tokens_client ON mcp_tokens(client_id)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_tokens_rotated ON mcp_tokens(rotated_from) WHERE rotated_from <> ''`,
		`CREATE TABLE IF NOT EXISTS mcp_grants (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  client_id    TEXT NOT NULL,
  user_id      TEXT NOT NULL,
  node_id      TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  scope        TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  revoked_at   INTEGER NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_grants_client ON mcp_grants(client_id, user_id)`,
		`CREATE TABLE IF NOT EXISTS mcp_file_capabilities (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  token_hash    TEXT NOT NULL UNIQUE,
  client_id     TEXT NOT NULL,
  user_id       TEXT NOT NULL,
  node_id       TEXT NOT NULL,
  workspace_id  TEXT NOT NULL,
  operation     TEXT NOT NULL,
  relative_path TEXT NOT NULL,
  max_size      INTEGER NOT NULL DEFAULT 0,
  file_hash     TEXT NOT NULL DEFAULT '',
  expires_at    INTEGER NOT NULL,
  max_uses      INTEGER NOT NULL DEFAULT 1,
  used_count    INTEGER NOT NULL DEFAULT 0,
  revoked_at    INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS mcp_audit_logs (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  request_id       TEXT NOT NULL DEFAULT '',
  user_id          TEXT NOT NULL DEFAULT '',
  client_id        TEXT NOT NULL DEFAULT '',
  node_id          TEXT NOT NULL DEFAULT '',
  workspace_id     TEXT NOT NULL DEFAULT '',
  tool_name        TEXT NOT NULL DEFAULT '',
  operation        TEXT NOT NULL DEFAULT '',
  target_path_hash TEXT NOT NULL DEFAULT '',
  result           TEXT NOT NULL DEFAULT '',
  error_code       TEXT NOT NULL DEFAULT '',
  duration_ms      INTEGER NOT NULL DEFAULT 0,
  created_at       INTEGER NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_audit_time ON mcp_audit_logs(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_audit_client ON mcp_audit_logs(client_id)`,
		`CREATE TABLE IF NOT EXISTS mcp_transfer_usage (
  node_id  TEXT NOT NULL,
  period   TEXT NOT NULL,
  bytes    INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (node_id, period)
)`,
	}},

	{version: 8, name: "v1.0.5-MCP下载次数与字节额度分离", stmts: []string{
		`ALTER TABLE mcp_file_capabilities ADD COLUMN max_bytes  INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE mcp_file_capabilities ADD COLUMN used_bytes INTEGER NOT NULL DEFAULT 0`,
	}},
}

// migrate 把库推到最新版本。
// user_version=0 但三张表齐全的老库（v0.1.2 及更早）识别为基线 v1，不重建。
func migrate(ctx context.Context, db *sql.DB) error {
	var cur int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&cur); err != nil {
		return fmt.Errorf("storage: 读 schema 版本失败: %w", err)
	}

	if cur == 0 {
		var n int
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('nodes','jobs','audit_logs')`).Scan(&n); err != nil {
			return fmt.Errorf("storage: 检查基线失败: %w", err)
		}
		if n == 3 {
			if _, err := db.ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
				return fmt.Errorf("storage: 标记基线失败: %w", err)
			}
			cur = 1
		}
	}

	for _, m := range migrations {
		if m.version <= cur {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("storage: 迁移 v%d 开启事务失败: %w", m.version, err)
		}
		for _, stmt := range m.stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("storage: 迁移 v%d(%s) 失败: %w", m.version, m.name, err)
			}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, m.version)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("storage: 迁移 v%d 写版本失败: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("storage: 迁移 v%d 提交失败: %w", m.version, err)
		}
	}
	return nil
}
