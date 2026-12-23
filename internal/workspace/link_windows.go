//go:build windows

package workspace

import (
	"os"
	"syscall"
)

const fileAttributeReparsePoint = 0x0400

// isLinkOrReparse 在 Windows 上同时检查 Symlink 与 Junction / Reparse Point。
func isLinkOrReparse(p string, fi os.FileInfo) bool {
	if fi != nil && fi.Mode()&os.ModeSymlink != 0 {
		return true
	}
	ptr, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return true
	}
	attrs, err := syscall.GetFileAttributes(ptr)
	if err != nil {
		return false
	}
	return attrs&fileAttributeReparsePoint != 0
}
