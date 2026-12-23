package workspace

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var hunkHeaderRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

type hunk struct {
	oldStart int
	oldCount int
	lines    []string
}

// ApplyUnifiedPatch 解析并应用标准 unified diff。
// 任意 hunk 上下文不匹配时返回错误，调用方不会落盘（保证原子性）。
func ApplyUnifiedPatch(orig, patch string) (string, int, error) {
	hasCRLF := strings.Contains(orig, "\r\n")
	normOrig := strings.ReplaceAll(orig, "\r\n", "\n")
	normPatch := strings.ReplaceAll(patch, "\r\n", "\n")

	origTrailingNL := strings.HasSuffix(normOrig, "\n")
	var origLines []string
	if normOrig == "" {
		origLines = nil
	} else {
		trimmed := strings.TrimSuffix(normOrig, "\n")
		origLines = strings.Split(trimmed, "\n")
	}

	hunks, err := parseHunks(normPatch)
	if err != nil {
		return "", 0, err
	}
	if len(hunks) == 0 {
		return "", 0, errors.New("patch 中没有找到有效的 @@ hunk")
	}

	var out []string
	cursor := 0
	for hi, h := range hunks {
		targetIdx := h.oldStart - 1
		if h.oldStart == 0 {
			targetIdx = 0
		}
		if targetIdx < cursor || targetIdx > len(origLines) {
			return "", 0, fmt.Errorf("hunk %d 行号越界 (期望第 %d 行)", hi+1, h.oldStart)
		}
		out = append(out, origLines[cursor:targetIdx]...)
		idx := targetIdx
		for _, hl := range h.lines {
			if hl == "" {
				continue
			}
			op := hl[0]
			body := hl[1:]
			switch op {
			case ' ':
				if idx >= len(origLines) || origLines[idx] != body {
					return "", 0, fmt.Errorf("hunk %d 上下文不匹配 (第 %d 行)", hi+1, idx+1)
				}
				out = append(out, origLines[idx])
				idx++
			case '-':
				if idx >= len(origLines) || origLines[idx] != body {
					return "", 0, fmt.Errorf("hunk %d 删除行不匹配 (第 %d 行)", hi+1, idx+1)
				}
				idx++
			case '+':
				out = append(out, body)
			case '\\':
				// "\ No newline at end of file"
			default:
				return "", 0, fmt.Errorf("hunk %d 包含非法前缀 %q", hi+1, string(op))
			}
		}
		cursor = idx
	}
	out = append(out, origLines[cursor:]...)

	res := strings.Join(out, "\n")
	if len(out) > 0 && (origTrailingNL || strings.Contains(normPatch, "\n+")) {
		res += "\n"
	}
	if hasCRLF {
		res = strings.ReplaceAll(res, "\n", "\r\n")
	}
	return res, len(hunks), nil
}

func parseHunks(patch string) ([]hunk, error) {
	lines := strings.Split(patch, "\n")
	var hunks []hunk
	var cur *hunk
	for _, line := range lines {
		if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
			if cur != nil {
				hunks = append(hunks, *cur)
			}
			oldStart, _ := strconv.Atoi(m[1])
			oldCount := 1
			if m[2] != "" {
				oldCount, _ = strconv.Atoi(m[2])
			}
			cur = &hunk{oldStart: oldStart, oldCount: oldCount}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
			hunks = append(hunks, *cur)
			cur = nil
			continue
		}
		if line == "" {
			continue
		}
		cur.lines = append(cur.lines, line)
	}
	if cur != nil {
		hunks = append(hunks, *cur)
	}
	return hunks, nil
}
