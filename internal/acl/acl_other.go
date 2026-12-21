//go:build !windows

package acl

import "os"

// Harden 在类 Unix 上就是 chmod 0600。
func Harden(path string) error { return os.Chmod(path, 0o600) }

// AllowCurrentUser 在类 Unix 上不需要：文件属主本来就是当前用户。
func AllowCurrentUser(path string) error { return nil }
