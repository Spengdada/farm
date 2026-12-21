package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spengdada/farm/internal/acl"
	"github.com/spengdada/farm/internal/cli"
)

// MinPasswordLen 是面板登录密码的最小长度。
const MinPasswordLen = 6

// PasswordPath 返回面板密码文件。默认跟 cli.yaml 放在同一个 ~/.farm 目录，
// 用 --config 指向别的环境时也各自独立。
func PasswordPath(configPath string) string {
	if strings.TrimSpace(configPath) == "" {
		configPath = cli.DefaultConfigPath()
	}
	return filepath.Join(filepath.Dir(configPath), "ui-password")
}

// ReadPassword 读取密码文件；第二个返回值表示文件是否存在。
func ReadPassword(path string) (string, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	pw := strings.TrimRight(string(b), "\r\n")
	if pw == "" {
		return "", false, nil
	}
	return pw, true, nil
}

// WritePassword 原子写入密码文件，权限收到 0600（Windows 用 ACL）。
func WritePassword(path, password string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建密码目录: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(password+"\n"), 0o600); err != nil {
		return fmt.Errorf("写密码文件: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("保存密码文件: %w", err)
	}
	_ = acl.Harden(path)
	_ = acl.AllowCurrentUser(path)
	return nil
}

// GeneratePassword 生成默认的 12 位登录密码。
func GeneratePassword() (string, error) { return randomPassword(12) }
