// Package redact 是 farm 的统一脱敏层。
//
// 它只做一件事：把命令输出、任务摘要、审计文本里能识别出的凭证替换掉。
// 规则是"宁可多遮一点"，因为漏掉一个令牌的代价远高于遮掉一段无关文本。
package redact

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"sync"
)

// maxPending 是 Stream 在没遇到换行时最多缓存的字节数。超过就强制处理，
// 避免一个不换行的任务把 hub 内存吃满。
const maxPending = 64 << 10

var (
	bearerRe = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	flagRe   = regexp.MustCompile(`(?i)(--(?:admin[_-]?token|token|password|passwd|secret|api[_-]?key|network[_-]?secret)(?:[=\s]+))[^\s"'*][^\s"']*`)
	kvRe     = regexp.MustCompile(`(?i)((?:admin[_-]?token|token|password|passwd|api[_-]?key|network[_-]?secret|secret)["']?\s*[:=]\s*["']?)[^\s"',;*][^\s"',;]*`)
	// 裸 32 hex 是节点/管理令牌的形状（newLease 生成 16 字节 = 32 hex）。
	// `type token.txt` 的输出没有 Bearer/token= 前缀，只能靠这一条抓。
	bareTokenRe = regexp.MustCompile(`(?m)^(! )?[0-9a-fA-F]{32}[ \t\r]*$`)

	pemBeginRe = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	pemEndRe   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)
)

type pattern struct {
	re   *regexp.Regexp
	repl string
}

var patterns = []pattern{
	{bearerRe, `${1}***`},
	{flagRe, `${1}***`},
	{kvRe, `${1}***`},
	{bareTokenRe, `${1}***`},
}

// Text 对一段完整文本做脱敏。它保留原有换行，不改变非敏感内容。
func Text(s string) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inPEM := false
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		var line string
		if i < 0 {
			line, s = s, ""
		} else {
			line, s = s[:i+1], s[i+1:]
		}
		b.WriteString(redactLine(line, &inPEM))
	}
	return b.String()
}

// Contains 判断文本里是否还有可识别的敏感内容。给清洗脚本的 verify 用。
func Contains(s string) bool {
	if pemBeginRe.MatchString(s) {
		return true
	}
	for _, p := range patterns {
		if p.re.MatchString(s) {
			return true
		}
	}
	return false
}

// redactLine 处理一行（含行尾换行）。inPEM 跨行保存私钥块状态。
func redactLine(line string, inPEM *bool) string {
	body := strings.TrimRight(line, "\r\n")
	suffix := line[len(body):]

	if *inPEM {
		if pemEndRe.MatchString(body) {
			*inPEM = false
		}
		return ""
	}

	if pemBeginRe.MatchString(body) {
		*inPEM = !pemEndRe.MatchString(body)
		return "[PRIVATE KEY REDACTED]" + suffix
	}

	out := body
	for _, p := range patterns {
		out = p.re.ReplaceAllString(out, p.repl)
	}
	return out + suffix
}

// Stream 是每个任务一个的有状态脱敏器：
//
//   - 按行缓冲，半个 token 跨两个 OutputChunk 也不会漏；
//   - 私钥块跨多行时整块替换；
//   - 没有换行的尾段留在内存，Flush 时处理。
type Stream struct {
	mu      sync.Mutex
	pending []byte
	inPEM   bool
}

// Write 吃进一个分片，返回可以立即落盘的已脱敏字节。
func (s *Stream) Write(p []byte) []byte {
	if len(p) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.pending = append(s.pending, p...)
	var out bytes.Buffer
	for {
		i := bytes.IndexByte(s.pending, '\n')
		if i < 0 {
			if len(s.pending) > maxPending {
				out.WriteString(redactLine(string(s.pending), &s.inPEM))
				s.pending = nil
			}
			break
		}
		out.WriteString(redactLine(string(s.pending[:i+1]), &s.inPEM))
		s.pending = s.pending[i+1:]
	}
	if len(s.pending) == 0 {
		s.pending = nil
	}
	return out.Bytes()
}

// Flush 把最后一段没有换行的内容吐出来。任务终态、取消、GC 时调用。
func (s *Stream) Flush() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		s.inPEM = false
		return nil
	}
	out := redactLine(string(s.pending), &s.inPEM)
	s.pending = nil
	s.inPEM = false
	if out == "" {
		return nil
	}
	return []byte(out)
}

// Copy 把 src 流式脱敏后写到 dst。用于 /v1/jobs/{id}/log 这类旧日志出口。
func Copy(dst io.Writer, src io.Reader) error {
	var st Stream
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if out := st.Write(buf[:n]); len(out) > 0 {
				if _, werr := dst.Write(out); werr != nil {
					return werr
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if out := st.Flush(); len(out) > 0 {
		if _, err := dst.Write(out); err != nil {
			return err
		}
	}
	return nil
}
