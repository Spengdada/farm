// Package safepath 在 agent 本机做路径终审：把用户给的路径解析成真实位置，
// 只放行落在受管目录内、且途中不经过符号链接 / Junction 的路径。
//
// hub 侧的 allowed_dirs 校验是提前量，这里是最后一道。两者都必须过。
package safepath

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spengdada/farm/internal/pathx"
)

var (
	// ErrOutside 表示路径落在全部受管目录之外。
	ErrOutside = errors.New("路径不在受管目录内")
	// ErrLink 表示路径途中经过符号链接、Junction 或其他重解析点。
	ErrLink = errors.New("路径经过符号链接或 Junction，已拒绝")
	// ErrBadPath 表示路径本身非法（空、设备路径、UNC）。
	ErrBadPath = errors.New("路径非法")
)

// Resolve 校验并返回绝对路径。
// 受管目录本身可以是符号链接；它下面的任何一级都不许是。
func Resolve(roots []string, p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", ErrBadPath
	}
	// Windows 设备路径与 UNC：\\?\C:\...、\\.\、\\server\share。一律不走。
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return "", ErrBadPath
	}

	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBadPath, err)
	}
	abs = filepath.Clean(abs)
	absNorm := pathx.Normalize(abs)

	type rootPair struct{ raw, real string }
	var pairs []rootPair
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		ra, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		raw := pathx.Normalize(ra)
		real := raw
		if resolved, err := filepath.EvalSymlinks(ra); err == nil {
			real = pathx.Normalize(resolved)
		}
		pairs = append(pairs, rootPair{raw: raw, real: real})
	}
	if len(pairs) == 0 {
		return "", ErrOutside
	}

	// 先在字面路径上找归属根；找不到就没有后续可言。
	var owner rootPair
	found := false
	for _, pr := range pairs {
		if pathx.Within(pr.raw, absNorm) || pathx.Within(pr.real, absNorm) {
			owner, found = pr, true
			break
		}
	}
	if !found {
		return "", ErrOutside
	}

	// 从目标往上走到归属根，逐级拒绝链接。目标本身可以不存在。
	boundary := owner.raw
	if pathx.Within(owner.real, absNorm) && !pathx.Within(owner.raw, absNorm) {
		boundary = owner.real
	}
	cur := absNorm
	for {
		if fi, err := os.Lstat(cur); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", ErrLink
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: %v", ErrBadPath, err)
		}
		if cur == boundary {
			break
		}
		next := path.Dir(cur)
		if next == cur || next == "." {
			break
		}
		cur = next
	}

	// 真实路径复核：即使某级是链接而上面漏了，这里也兜得住。
	real, err := evalExisting(abs)
	if err != nil {
		return "", err
	}
	for _, pr := range pairs {
		if pathx.Within(pr.real, real) || pathx.Within(pr.raw, real) {
			return abs, nil
		}
	}
	return "", ErrOutside
}

// evalExisting 解析「最深的已存在祖先」，再把还不存在的尾部拼回去。
// 目标文件尚未创建时也能判断它最终会落在哪。
func evalExisting(abs string) (string, error) {
	cur := abs
	var rest []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			real, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return "", fmt.Errorf("%w: %v", ErrLink, rerr)
			}
			for i := len(rest) - 1; i >= 0; i-- {
				real = filepath.Join(real, rest[i])
			}
			return pathx.Normalize(real), nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: %v", ErrBadPath, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return pathx.Normalize(abs), nil
		}
		rest = append(rest, filepath.Base(cur))
		cur = parent
	}
}
