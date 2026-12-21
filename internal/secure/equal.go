package secure

import (
	"crypto/sha256"
	"crypto/subtle"
)

// Equal 比较两个令牌字符串。先各自 SHA-256 成固定长度，再常量时间比较，
// 这样长度差异和内容差异都不会从比较耗时里泄漏。
func Equal(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}
