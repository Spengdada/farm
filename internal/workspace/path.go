package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	// ErrInvalidPath 路径非法（绝对路径、../、UNC、盘符切换、空字节等）。
	ErrInvalidPath = errors.New("路径非法")
	// ErrPathEscape 路径逃出工作区或经过逃逸符号链接/Junction。
	ErrPathEscape = errors.New("路径超出工作区范围")
	// ErrDeniedPath 命默认敏感文件或管理员禁止路径。
	ErrDeniedPath = errors.New("敏感或受限路径，已拒绝")
	// ErrExtNotAllowed 文件扩展名不在白名单内。
	ErrExtNotAllowed = errors.New("文件类型不在允许范围内")
)

// defaultExcludedDirs 是目录列表和搜索默认跳过的目录名（小写比较）。
var defaultExcludedDirs = map[string]bool{
	".git":          true,
	"node_modules":  true,
	".node_modules": true,
	"dist":          true,
	"build":         true,
	"target":        true,
	"vendor":        true,
	".next":         true,
	".nuxt":         true,
	".cache":        true,
	".idea":         true,
	".vscode":       true,
	"coverage":      true,
	"tmp":           true,
	"temp":          true,
}

// isExcludedDir 判断目录名是否默认忽略。
func isExcludedDir(name string) bool {
	return defaultExcludedDirs[strings.ToLower(strings.TrimSpace(name))]
}

// isSensitiveFile 默认禁止 MCP 读取/写入的敏感文件名和路径模式。
func isSensitiveFile(relSlash string) bool {
	lower := strings.ToLower(strings.TrimPrefix(relSlash, "/"))
	parts := strings.Split(lower, "/")
	base := parts[len(parts)-1]

	// 任意目录名为 .ssh / .aws / .gnupg / .kube 一律拒绝。
	for _, seg := range parts {
		switch seg {
		case ".ssh", ".aws", ".gnupg", ".kube", ".credentials":
			return true
		}
	}

	// .env / .env.*
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}

	// 私钥与证书私钥
	if strings.HasPrefix(base, "id_rsa") ||
		strings.HasPrefix(base, "id_ed25519") ||
		strings.HasPrefix(base, "id_ecdsa") ||
		strings.HasPrefix(base, "id_dsa") {
		return true
	}
	ext := strings.ToLower(path.Ext(base))
	switch ext {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".ppk":
		return true
	}

	// 常见凭证/令牌文件
	switch base {
	case "credentials.json", "secrets.yaml", "secrets.yml", "secrets.json",
		"nodes.yaml", "token.txt", "token.key", "ui-password", ".npmrc", ".pypirc", ".netrc":
		return true
	}
	if strings.Contains(base, ".token") || strings.Contains(base, "secret.") || strings.HasSuffix(base, ".secret") {
		return true
	}
	return false
}

// normalizeForCompare 生成跨平台统一的比较串（Windows 不区分大小写，统一正斜杠）。
func normalizeForCompare(p string) string {
	s := strings.ReplaceAll(filepath.Clean(p), `\`, `/`)
	if runtime.GOOS == "windows" {
		s = strings.ToLower(s)
	}
	return s
}

func withinRoot(rootNorm, targetNorm string) bool {
	rootNorm = strings.TrimRight(rootNorm, "/")
	if rootNorm == "" {
		return false
	}
	return targetNorm == rootNorm || strings.HasPrefix(targetNorm, rootNorm+"/")
}

// CleanRelative 校验并规范化相对路径（返回正斜杠形式，"" 表示工作区根）。
func CleanRelative(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("%w: 包含空字节", ErrInvalidPath)
	}
	rel = strings.TrimSpace(rel)
	if rel == "" || rel == "." {
		return "", nil
	}
	// 拒绝 UNC、设备路径、绝对路径。
	if strings.HasPrefix(rel, `\\`) || strings.HasPrefix(rel, "//") || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("%w: 只允许工作区内相对路径", ErrInvalidPath)
	}
	// 拒绝 Windows 盘符（如 C: 或 C:\foo）。
	if len(rel) >= 2 && rel[1] == ':' && ((rel[0] >= 'a' && rel[0] <= 'z') || (rel[0] >= 'A' && rel[0] <= 'Z')) {
		return "", fmt.Errorf("%w: 不允许指定盘符", ErrInvalidPath)
	}

	slash := strings.ReplaceAll(rel, `\`, `/`)
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: 不允许路径穿越 (..)", ErrInvalidPath)
		}
	}
	cleaned := path.Clean(slash)
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: 路径超出工作区", ErrInvalidPath)
	}
	return cleaned, nil
}

// ResolvePath 在工作区根下安全解析相对路径。
// 检查项：
//  1. 相对路径合法性（无 ../、无绝对路径、无盘符、无 UNC）
//  2. 敏感文件与管理员 denied_paths
//  3. 逐级 Lstat 拒绝任何符号链接/Junction
//  4. 解析最深已存在祖先的 EvalSymlinks，确认真实路径仍在工作区内
func (c *Config) ResolvePath(rel string, checkSensitive bool) (absPath string, relSlash string, err error) {
	relSlash, err = CleanRelative(rel)
	if err != nil {
		return "", "", err
	}
	if checkSensitive && relSlash != "" {
		if isSensitiveFile(relSlash) {
			return "", "", fmt.Errorf("%w: %s", ErrDeniedPath, relSlash)
		}
		if c.isDeniedByConfig(relSlash) {
			return "", "", fmt.Errorf("%w: %s", ErrDeniedPath, relSlash)
		}
	}

	if relSlash == "" {
		return c.RootPath, "", nil
	}
	joined := filepath.Join(c.RootPath, filepath.FromSlash(relSlash))
	abs := filepath.Clean(joined)

	absNorm := normalizeForCompare(abs)
	if !withinRoot(c.normRoot, absNorm) {
		return "", "", ErrPathEscape
	}

	// 逐级检查是否存在符号链接 / Windows Junction / Reparse Point（目标本身可以尚不存在）。
	cur := abs
	rootClean := filepath.Clean(c.RootPath)
	for {
		if fi, lerr := os.Lstat(cur); lerr == nil {
			if isLinkOrReparse(cur, fi) {
				return "", "", fmt.Errorf("%w: 不允许通过符号链接或 Junction 访问", ErrPathEscape)
			}
		} else if !errors.Is(lerr, fs.ErrNotExist) {
			return "", "", fmt.Errorf("%w: %v", ErrInvalidPath, lerr)
		}
		if normalizeForCompare(cur) == c.normRoot || cur == rootClean {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	// 真实路径复核：防止中间目录链接逃逸。
	real, err := evalExisting(abs)
	if err != nil {
		return "", "", err
	}
	realNorm := normalizeForCompare(real)
	if !withinRoot(c.realRoot, realNorm) && !withinRoot(c.normRoot, realNorm) {
		return "", "", ErrPathEscape
	}
	return abs, relSlash, nil
}

func evalExisting(abs string) (string, error) {
	cur := abs
	var rest []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			real, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return "", fmt.Errorf("%w: %v", ErrPathEscape, rerr)
			}
			for i := len(rest) - 1; i >= 0; i-- {
				real = filepath.Join(real, rest[i])
			}
			return filepath.Clean(real), nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: %v", ErrInvalidPath, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		rest = append(rest, filepath.Base(cur))
		cur = parent
	}
}

func (c *Config) isDeniedByConfig(relSlash string) bool {
	if len(c.DeniedPaths) == 0 {
		return false
	}
	lower := strings.ToLower(relSlash)
	for _, pat := range c.DeniedPaths {
		p := strings.ToLower(strings.Trim(strings.ReplaceAll(strings.TrimSpace(pat), `\`, `/`), "/"))
		if p == "" {
			continue
		}
		if lower == p || strings.HasPrefix(lower, p+"/") {
			return true
		}
		if matched, _ := path.Match(p, lower); matched {
			return true
		}
		if matched, _ := path.Match(p, path.Base(lower)); matched {
			return true
		}
	}
	return false
}

// CheckExtension 检查文件扩展名是否符合工作区 allowed_extensions 白名单。
// 白名单为空表示不限制扩展名（仍受敏感文件规则约束）。
func (c *Config) CheckExtension(relSlash string) error {
	if len(c.AllowedExtensions) == 0 {
		return nil
	}
	ext := strings.ToLower(path.Ext(relSlash))
	for _, a := range c.AllowedExtensions {
		if ext == a {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrExtNotAllowed, ext)
}
