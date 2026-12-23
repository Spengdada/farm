package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// HashMCPToken 对 Token / AuthCode / 文件能力令牌做 SHA-256，数据库绝不存明文。
func HashMCPToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

type MCPClient struct {
	ID           int64     `json:"id"`
	ClientID     string    `json:"client_id"`
	ClientName   string    `json:"client_name"`
	RedirectURIs []string  `json:"redirect_uris"`
	Disabled     bool      `json:"disabled"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type MCPAuthCode struct {
	ID                  int64
	CodeHash            string
	ClientID            string
	UserID              string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Scope               string
	ExpiresAt           time.Time
	UsedAt              time.Time
}

type MCPToken struct {
	ID          int64
	TokenHash   string
	TokenType   string // "access" | "refresh"
	ClientID    string
	UserID      string
	Scope       string
	ExpiresAt   time.Time
	RevokedAt   time.Time
	CreatedAt   time.Time
	RotatedFrom string
}

type MCPGrant struct {
	ID          int64     `json:"id"`
	ClientID    string    `json:"client_id"`
	UserID      string    `json:"user_id"`
	NodeID      string    `json:"node_id"`      // "*" 表示全部节点
	WorkspaceID string    `json:"workspace_id"` // "*" 表示该节点全部工作区
	Scope       string    `json:"scope"`
	CreatedAt   time.Time `json:"created_at"`
	RevokedAt   time.Time `json:"revoked_at,omitzero"`
}

type MCPFileCapability struct {
	ID           int64
	TokenHash    string
	ClientID     string
	UserID       string
	NodeID       string
	WorkspaceID  string
	Operation    string // "download" | "upload" | "preview"
	RelativePath string
	MaxSize      int64
	FileHash     string
	ExpiresAt    time.Time
	MaxUses      int
	UsedCount    int
	RevokedAt    time.Time
	CreatedAt    time.Time
}

type MCPAuditLog struct {
	ID             int64     `json:"id"`
	RequestID      string    `json:"request_id"`
	UserID         string    `json:"user_id"`
	ClientID       string    `json:"client_id"`
	NodeID         string    `json:"node_id"`
	WorkspaceID    string    `json:"workspace_id"`
	ToolName       string    `json:"tool_name"`
	Operation      string    `json:"operation"`
	TargetPathHash string    `json:"target_path_hash"`
	Result         string    `json:"result"`
	ErrorCode      string    `json:"error_code"`
	DurationMS     int64     `json:"duration_ms"`
	CreatedAt      time.Time `json:"created_at"`
}

type MCPAuditFilter struct {
	ClientID string
	NodeID   string
	Since    time.Time
	Limit    int
}

// ---------------------------------------------------------------------------
// Clients
// ---------------------------------------------------------------------------

func (s *Store) UpsertMCPClient(ctx context.Context, c MCPClient) error {
	now := time.Now().Unix()
	uris, _ := json.Marshal(c.RedirectURIs)
	dis := 0
	if c.Disabled {
		dis = 1
	}
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO mcp_clients (client_id, client_name, redirect_uris, disabled, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(client_id) DO UPDATE SET
  client_name=excluded.client_name,
  redirect_uris=excluded.redirect_uris,
  disabled=excluded.disabled,
  updated_at=excluded.updated_at`,
			c.ClientID, c.ClientName, string(uris), dis, now, now)
		return err
	})
}

func (s *Store) GetMCPClient(ctx context.Context, clientID string) (*MCPClient, error) {
	var c MCPClient
	var uris string
	var dis int
	var ca, ua int64
	err := s.db.QueryRowContext(ctx, `
SELECT id, client_id, client_name, redirect_uris, disabled, created_at, updated_at
FROM mcp_clients WHERE client_id=?`, clientID).
		Scan(&c.ID, &c.ClientID, &c.ClientName, &uris, &dis, &ca, &ua)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(uris), &c.RedirectURIs)
	c.Disabled = dis != 0
	c.CreatedAt = time.Unix(ca, 0)
	c.UpdatedAt = time.Unix(ua, 0)
	return &c, nil
}

func (s *Store) ListMCPClients(ctx context.Context) ([]MCPClient, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, client_id, client_name, redirect_uris, disabled, created_at, updated_at
FROM mcp_clients ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPClient
	for rows.Next() {
		var c MCPClient
		var uris string
		var dis int
		var ca, ua int64
		if err := rows.Scan(&c.ID, &c.ClientID, &c.ClientName, &uris, &dis, &ca, &ua); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(uris), &c.RedirectURIs)
		c.Disabled = dis != 0
		c.CreatedAt = time.Unix(ca, 0)
		c.UpdatedAt = time.Unix(ua, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) SetMCPClientDisabled(ctx context.Context, clientID string, disabled bool) error {
	dis := 0
	if disabled {
		dis = 1
	}
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		res, err := db.ExecContext(ctx, `UPDATE mcp_clients SET disabled=?, updated_at=? WHERE client_id=?`, dis, time.Now().Unix(), clientID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// Auth Codes (one-time use)
// ---------------------------------------------------------------------------

func (s *Store) SaveMCPAuthCode(ctx context.Context, ac MCPAuthCode) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO mcp_auth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, code_challenge_method, scope, expires_at, used_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			ac.CodeHash, ac.ClientID, ac.UserID, ac.RedirectURI, ac.CodeChallenge, ac.CodeChallengeMethod, ac.Scope, ac.ExpiresAt.Unix())
		return err
	})
}

// ConsumeMCPAuthCode 原子消费一次性授权码；已用或过期返回 ErrNotFound。
func (s *Store) ConsumeMCPAuthCode(ctx context.Context, codeHash string) (*MCPAuthCode, error) {
	var out *MCPAuthCode
	now := time.Now().Unix()
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		var ac MCPAuthCode
		var exp, used int64
		err = tx.QueryRowContext(ctx, `
SELECT id, code_hash, client_id, user_id, redirect_uri, code_challenge, code_challenge_method, scope, expires_at, used_at
FROM mcp_auth_codes WHERE code_hash=?`, codeHash).
			Scan(&ac.ID, &ac.CodeHash, &ac.ClientID, &ac.UserID, &ac.RedirectURI, &ac.CodeChallenge, &ac.CodeChallengeMethod, &ac.Scope, &exp, &used)
		if errors.Is(err, sql.ErrNoRows) {
			_ = tx.Rollback()
			return ErrNotFound
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if used != 0 || exp < now {
			_ = tx.Rollback()
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE mcp_auth_codes SET used_at=? WHERE id=?`, now, ac.ID); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		ac.ExpiresAt = time.Unix(exp, 0)
		ac.UsedAt = time.Unix(now, 0)
		out = &ac
		return nil
	})
	return out, err
}

// ---------------------------------------------------------------------------
// Tokens (hashed, rotation + reuse detection)
// ---------------------------------------------------------------------------

func (s *Store) SaveMCPToken(ctx context.Context, t MCPToken) error {
	now := time.Now().Unix()
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO mcp_tokens (token_hash, token_type, client_id, user_id, scope, expires_at, revoked_at, created_at, rotated_from)
VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)`,
			t.TokenHash, t.TokenType, t.ClientID, t.UserID, t.Scope, t.ExpiresAt.Unix(), now, t.RotatedFrom)
		return err
	})
}

func (s *Store) GetMCPToken(ctx context.Context, tokenHash string) (*MCPToken, error) {
	var t MCPToken
	var exp, rev, ca int64
	err := s.db.QueryRowContext(ctx, `
SELECT id, token_hash, token_type, client_id, user_id, scope, expires_at, revoked_at, created_at, rotated_from
FROM mcp_tokens WHERE token_hash=?`, tokenHash).
		Scan(&t.ID, &t.TokenHash, &t.TokenType, &t.ClientID, &t.UserID, &t.Scope, &exp, &rev, &ca, &t.RotatedFrom)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.ExpiresAt = time.Unix(exp, 0)
	if rev > 0 {
		t.RevokedAt = time.Unix(rev, 0)
	}
	t.CreatedAt = time.Unix(ca, 0)
	return &t, nil
}

func (s *Store) RevokeMCPToken(ctx context.Context, tokenHash string) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at=? WHERE token_hash=? AND revoked_at=0`, time.Now().Unix(), tokenHash)
		return err
	})
}

func (s *Store) RevokeMCPClientTokens(ctx context.Context, clientID string) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at=? WHERE client_id=? AND revoked_at=0`, time.Now().Unix(), clientID)
		return err
	})
}

// ---------------------------------------------------------------------------
// Grants
// ---------------------------------------------------------------------------

func (s *Store) AddMCPGrant(ctx context.Context, g MCPGrant) (int64, error) {
	var id int64
	now := time.Now().Unix()
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		res, err := db.ExecContext(ctx, `
INSERT INTO mcp_grants (client_id, user_id, node_id, workspace_id, scope, created_at, revoked_at)
VALUES (?, ?, ?, ?, ?, ?, 0)`,
			g.ClientID, g.UserID, g.NodeID, g.WorkspaceID, g.Scope, now)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	return id, err
}

func (s *Store) ListMCPGrants(ctx context.Context, clientID string) ([]MCPGrant, error) {
	var rows *sql.Rows
	var err error
	if clientID != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, client_id, user_id, node_id, workspace_id, scope, created_at, revoked_at
FROM mcp_grants WHERE client_id=? AND revoked_at=0 ORDER BY id DESC`, clientID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, client_id, user_id, node_id, workspace_id, scope, created_at, revoked_at
FROM mcp_grants WHERE revoked_at=0 ORDER BY id DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPGrant
	for rows.Next() {
		var g MCPGrant
		var ca, ra int64
		if err := rows.Scan(&g.ID, &g.ClientID, &g.UserID, &g.NodeID, &g.WorkspaceID, &g.Scope, &ca, &ra); err != nil {
			return nil, err
		}
		g.CreatedAt = time.Unix(ca, 0)
		if ra > 0 {
			g.RevokedAt = time.Unix(ra, 0)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) RevokeMCPGrant(ctx context.Context, id int64) error {
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `UPDATE mcp_grants SET revoked_at=? WHERE id=?`, time.Now().Unix(), id)
		return err
	})
}

// ---------------------------------------------------------------------------
// File Capabilities
// ---------------------------------------------------------------------------

func (s *Store) SaveMCPFileCap(ctx context.Context, cap MCPFileCapability) error {
	now := time.Now().Unix()
	if cap.MaxUses <= 0 {
		cap.MaxUses = 1
	}
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO mcp_file_capabilities (token_hash, client_id, user_id, node_id, workspace_id, operation, relative_path, max_size, file_hash, expires_at, max_uses, used_count, revoked_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?)`,
			cap.TokenHash, cap.ClientID, cap.UserID, cap.NodeID, cap.WorkspaceID, cap.Operation, cap.RelativePath,
			cap.MaxSize, cap.FileHash, cap.ExpiresAt.Unix(), cap.MaxUses, now)
		return err
	})
}

// UseMCPFileCap 原子校验并累加使用次数。
func (s *Store) UseMCPFileCap(ctx context.Context, tokenHash, expectedOp string) (*MCPFileCapability, error) {
	var out *MCPFileCapability
	now := time.Now().Unix()
	err := s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		var c MCPFileCapability
		var exp, rev, ca int64
		err = tx.QueryRowContext(ctx, `
SELECT id, token_hash, client_id, user_id, node_id, workspace_id, operation, relative_path, max_size, file_hash, expires_at, max_uses, used_count, revoked_at, created_at
FROM mcp_file_capabilities WHERE token_hash=?`, tokenHash).
			Scan(&c.ID, &c.TokenHash, &c.ClientID, &c.UserID, &c.NodeID, &c.WorkspaceID, &c.Operation, &c.RelativePath,
				&c.MaxSize, &c.FileHash, &exp, &c.MaxUses, &c.UsedCount, &rev, &ca)
		if errors.Is(err, sql.ErrNoRows) {
			_ = tx.Rollback()
			return ErrNotFound
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if c.Operation != expectedOp || rev > 0 || exp < now || c.UsedCount >= c.MaxUses {
			_ = tx.Rollback()
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE mcp_file_capabilities SET used_count = used_count + 1 WHERE id=?`, c.ID); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		c.UsedCount++
		c.ExpiresAt = time.Unix(exp, 0)
		c.CreatedAt = time.Unix(ca, 0)
		out = &c
		return nil
	})
	return out, err
}

// ---------------------------------------------------------------------------
// Audit Logs & Transfer Usage (4G metered protection)
// ---------------------------------------------------------------------------

func (s *Store) AddMCPAudit(ctx context.Context, entry MCPAuditLog) {
	now := time.Now().Unix()
	_ = s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO mcp_audit_logs (request_id, user_id, client_id, node_id, workspace_id, tool_name, operation, target_path_hash, result, error_code, duration_ms, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			entry.RequestID, entry.UserID, entry.ClientID, entry.NodeID, entry.WorkspaceID,
			entry.ToolName, entry.Operation, entry.TargetPathHash, entry.Result, entry.ErrorCode, entry.DurationMS, now)
		return err
	})
}

func (s *Store) ListMCPAudits(ctx context.Context, f MCPAuditFilter) ([]MCPAuditLog, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, request_id, user_id, client_id, node_id, workspace_id, tool_name, operation, target_path_hash, result, error_code, duration_ms, created_at FROM mcp_audit_logs WHERE 1=1`
	var args []any
	if f.ClientID != "" {
		q += ` AND client_id=?`
		args = append(args, f.ClientID)
	}
	if f.NodeID != "" {
		q += ` AND node_id=?`
		args = append(args, f.NodeID)
	}
	if !f.Since.IsZero() {
		q += ` AND created_at>=?`
		args = append(args, f.Since.Unix())
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPAuditLog
	for rows.Next() {
		var a MCPAuditLog
		var ca int64
		if err := rows.Scan(&a.ID, &a.RequestID, &a.UserID, &a.ClientID, &a.NodeID, &a.WorkspaceID,
			&a.ToolName, &a.Operation, &a.TargetPathHash, &a.Result, &a.ErrorCode, &a.DurationMS, &ca); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(ca, 0)
		out = append(out, a)
	}
	return out, rows.Err()
}

// AddTransferBytes 累加节点指定周期（如 "2026-12-23" 或 "2026-12"）的传输字节数。
func (s *Store) AddTransferBytes(ctx context.Context, nodeID, period string, n int64) error {
	if n <= 0 {
		return nil
	}
	return s.write(ctx, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO mcp_transfer_usage (node_id, period, bytes) VALUES (?, ?, ?)
ON CONFLICT(node_id, period) DO UPDATE SET bytes = bytes + excluded.bytes`,
			nodeID, period, n)
		return err
	})
}

func (s *Store) GetTransferBytes(ctx context.Context, nodeID, period string) (int64, error) {
	var b int64
	err := s.db.QueryRowContext(ctx, `SELECT bytes FROM mcp_transfer_usage WHERE node_id=? AND period=?`, nodeID, period).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return b, err
}
