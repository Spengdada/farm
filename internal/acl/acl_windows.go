//go:build windows

// Package acl 收紧敏感文件的权限。Windows 上 os.Chmod 基本无效，
// 必须显式设 ACL；用 SID 而不是组名，避免中文系统的本地化差异。
package acl

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Harden 去掉继承权限，只留 SYSTEM 与 Administrators 完全控制。
func Harden(path string) error {
	cmd := exec.Command("icacls", path, "/inheritance:r",
		"/grant:r", "*S-1-5-18:(F)", "*S-1-5-32-544:(F)")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.Run()
}

// AllowCurrentUser 给当前进程的用户补一条完全控制 ACE。
// 交互式 `farm hub init`（非服务、未提权）用得上：Harden 只留 SYSTEM/Administrators，
// 普通用户跑完就再也读不回自己刚写的配置，Quickstart 会直接卡死。
// 服务安装场景下当前用户通常就是 Administrators，多这一条不扩大实际权限。
func AllowCurrentUser(path string) error {
	tok, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		return err
	}
	cmd := exec.Command("icacls", path, "/grant:r", "*"+u.User.Sid.String()+":(F)")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.Run()
}
