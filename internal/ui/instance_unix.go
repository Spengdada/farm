//go:build !windows

package ui

import (
	"os"
	"syscall"
)

// pidAlive 用信号 0 探活：进程存在返回 true，不存在或没权限返回 false。
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}
