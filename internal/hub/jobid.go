package hub

// validJobID 校验 job id 只含安全字符。
//
// hub 自己生成的 id 形如 20261128-010203-3f2a…（hex + 连字符），但 HTTP 路径参数
// 是外部输入：net/http 会把 %2F 反解码成 /，直接丢进 filepath.Join 就是任意文件读写。
// 这里用白名单而不是黑名单 —— 黑名单永远少一个字符。
func validJobID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}
