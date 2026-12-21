package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/spengdada/farm/internal/acl"
)

// sessionFile 是登录会话的落盘格式。只存 token 的 SHA-256，不存 Cookie 原文：
// 即使文件被读走，也不能直接拿来冒充登录。
type sessionFile struct {
	Version     int            `json:"version"`
	PasswordTag string         `json:"password_tag"`
	Sessions    []sessionEntry `json:"sessions"`
}

type sessionEntry struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
}

func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// passwordTag 把会话表和当前密码绑定：密码从任何入口改掉后，
// 旧会话在下次启动时整体失效，不会因为落盘而多活 24 小时。
func passwordTag(password string) string {
	sum := sha256.Sum256([]byte("farm-ui-session-v1\x00" + password))
	return hex.EncodeToString(sum[:])
}

// loadSessions 从磁盘恢复未过期的会话，让 24 小时免登录能跨面板重启 / 开机。
func (a *auth) loadSessions(path string) error {
	a.sessionPath = path
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f sessionFile
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("解析 %s: %w", path, err)
	}
	if f.PasswordTag == "" || f.PasswordTag != passwordTag(a.currentPassword()) {
		return nil
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range f.Sessions {
		if s.ID == "" || !s.ExpiresAt.After(now) {
			continue
		}
		a.sessions[s.ID] = s.ExpiresAt
	}
	return nil
}

// persistSessionsLocked 原子落盘当前会话表。调用方必须持有 a.mu。
func (a *auth) persistSessionsLocked() {
	if a.sessionPath == "" {
		return
	}
	f := sessionFile{
		Version:     1,
		PasswordTag: passwordTag(a.currentPassword()),
		Sessions:    make([]sessionEntry, 0, len(a.sessions)),
	}
	for id, exp := range a.sessions {
		f.Sessions = append(f.Sessions, sessionEntry{ID: id, ExpiresAt: exp})
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		log.Printf("序列化登录会话失败: %v", err)
		return
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(a.sessionPath), 0o700); err != nil {
		log.Printf("创建会话目录失败: %v", err)
		return
	}
	tmp := a.sessionPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("写登录会话失败: %v", err)
		return
	}
	// 会话文件可被写入就等于可伪造登录：只留 SYSTEM / Administrators，
	// 交互式运行时再补当前用户。
	_ = acl.Harden(tmp)
	_ = acl.AllowCurrentUser(tmp)
	if err := os.Rename(tmp, a.sessionPath); err != nil {
		_ = os.Remove(tmp)
		log.Printf("保存登录会话失败: %v", err)
	}
}
