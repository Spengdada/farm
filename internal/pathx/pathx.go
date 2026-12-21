// Package pathx 提供跨平台的路径归一与包含判断。
// hub 跑 Linux、被管机器多为 Windows，不能依赖 filepath 的本地语义。
package pathx

import (
	"path"
	"strings"
)

// Normalize 把路径归一成可用字符串前缀比较的形式：
// 反斜杠转正斜杠、Clean、Windows 盘符小写。
func Normalize(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean(p)
	if len(p) > 1 && p[1] == ':' {
		p = strings.ToLower(p)
	}
	return p
}

// Within 判断 p 是否等于 root 或位于 root 之下。
// 两侧都会先归一，所以 "D:\work" 与 "d:/work/a" 能正确匹配。
func Within(root, p string) bool {
	r := Normalize(root)
	c := Normalize(p)
	if r == "" || c == "" {
		return false
	}
	if r == "/" {
		return strings.HasPrefix(c, "/")
	}
	return c == r || strings.HasPrefix(c, r+"/")
}

// AnyWithin 在多个 root 里找第一个容纳 p 的，返回该 root。
func AnyWithin(roots []string, p string) (string, bool) {
	for _, r := range roots {
		if Within(r, p) {
			return r, true
		}
	}
	return "", false
}
