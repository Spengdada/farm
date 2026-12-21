//go:build !linux && !windows

package netcheck

// CheckFixedIPv4 只对 Linux / Windows 做了实现；其它平台直接报无法确认。
func CheckFixedIPv4() Report {
	return Failed("当前系统没有固定 IP 自检实现（只支持 Linux / Windows）")
}
