//go:build windows

package ui

import (
	"os/exec"
	"syscall"
)

// hideWindow 让面板拉起的服务安装子进程不闪控制台窗口。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
