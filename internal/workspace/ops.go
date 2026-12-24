package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
)

// Executor 在 Worker 本机执行经过认证与二次校验的工作区请求。
type Executor struct {
	Registry *Registry
	NodeID   string
}

// Execute 是结构化工作区请求的唯一入口。未知操作直接拒绝，绝不降级为 shell。
func (e *Executor) Execute(ctx context.Context, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	resp := protocol.WorkspaceResponse{RequestID: req.RequestID}
	if !protocol.ValidWorkspaceOp(req.Operation) {
		resp.ErrorCode = "unsupported_op"
		resp.Error = fmt.Sprintf("不支持的工作区操作 %q", req.Operation)
		return resp
	}
	if !req.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, req.Deadline)
		defer cancel()
	}

	if req.Operation == protocol.WsListWorkspaces {
		summaries := e.Registry.Summaries(e.NodeID)
		return okResp(req.RequestID, map[string]any{"workspaces": summaries})
	}

	ws, ok := e.Registry.Get(req.WorkspaceID)
	if !ok {
		return errResp(req.RequestID, "workspace_not_found", fmt.Sprintf("工作区 %q 未登记", req.WorkspaceID))
	}
	if !ws.Enabled {
		return errResp(req.RequestID, "workspace_disabled", fmt.Sprintf("工作区 %q 已禁用", req.WorkspaceID))
	}

	switch req.Operation {
	case protocol.WsListFiles:
		if !ws.ReadEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许读取")
		}
		return e.listFiles(ws, req)
	case protocol.WsReadFile:
		if !ws.ReadEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许读取")
		}
		return e.readFile(ws, req)
	case protocol.WsSearchFiles:
		if !ws.ReadEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许搜索")
		}
		return e.searchFiles(ctx, ws, req)
	case protocol.WsGitStatus:
		if !ws.GitEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许 Git 操作")
		}
		return e.gitStatus(ctx, ws, req)
	case protocol.WsGitDiff:
		if !ws.GitEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许 Git 操作")
		}
		return e.gitDiff(ctx, ws, req)
	case protocol.WsApplyPatch:
		if !ws.WriteEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许写入")
		}
		return e.applyPatch(ws, req)
	case protocol.WsWriteFile:
		if !ws.WriteEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许写入")
		}
		return e.writeFile(ws, req)
	case protocol.WsRunCheck:
		if !ws.TasksEnabled {
			return errResp(req.RequestID, "permission_denied", "工作区未允许执行检查任务")
		}
		return e.runCheck(ctx, ws, req)
	default:
		return errResp(req.RequestID, "unsupported_op", fmt.Sprintf("操作 %q 需通过 Transfer Gateway 处理", req.Operation))
	}
}

func okResp(reqID string, data any) protocol.WorkspaceResponse {
	b, _ := json.Marshal(data)
	return protocol.WorkspaceResponse{RequestID: reqID, OK: true, Data: b}
}

func errResp(reqID, code, msg string) protocol.WorkspaceResponse {
	return protocol.WorkspaceResponse{RequestID: reqID, OK: false, ErrorCode: code, Error: redact.Text(msg)}
}

// ---------------------------------------------------------------------------
// LIST_FILES
// ---------------------------------------------------------------------------

type ListFilesArgs struct {
	Recursive bool `json:"recursive,omitempty"`
	MaxDepth  int  `json:"max_depth,omitempty"`
	Page      int  `json:"page,omitempty"`
	PageSize  int  `json:"page_size,omitempty"`
}

type FileEntry struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size,omitempty"`
	ModTime string `json:"mod_time,omitempty"`
}

func (e *Executor) listFiles(ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	var args ListFilesArgs
	if len(req.Args) > 0 {
		_ = json.Unmarshal(req.Args, &args)
	}
	if args.Page <= 0 {
		args.Page = 1
	}
	if args.PageSize <= 0 {
		args.PageSize = 100
	}
	if args.PageSize > 500 {
		args.PageSize = 500
	}
	if args.MaxDepth <= 0 {
		args.MaxDepth = 3
	}
	if args.MaxDepth > 8 {
		args.MaxDepth = 8
	}

	absDir, relDir, err := ws.ResolvePath(req.RelativePath, true)
	if err != nil {
		return errResp(req.RequestID, "invalid_path", err.Error())
	}
	fi, err := os.Stat(absDir)
	if err != nil {
		if os.IsNotExist(err) {
			return errResp(req.RequestID, "not_found", "目录不存在")
		}
		return errResp(req.RequestID, "io_error", err.Error())
	}
	if !fi.IsDir() {
		return errResp(req.RequestID, "not_dir", "目标路径不是目录")
	}

	const maxCollected = 5000
	var entries []FileEntry
	truncated := false

	var walk func(curAbs, curRel string, depth int)
	walk = func(curAbs, curRel string, depth int) {
		if len(entries) >= maxCollected {
			truncated = true
			return
		}
		dirEntries, rerr := os.ReadDir(curAbs)
		if rerr != nil {
			return
		}
		for _, de := range dirEntries {
			if len(entries) >= maxCollected {
				truncated = true
				return
			}
			name := de.Name()
			if de.Type()&os.ModeSymlink != 0 {
				continue
			}
			rel := name
			if curRel != "" {
				rel = curRel + "/" + name
			}
			if de.IsDir() {
				if isExcludedDir(name) || ws.isDeniedByConfig(rel) {
					continue
				}
				entries = append(entries, FileEntry{Path: rel, Name: name, IsDir: true})
				if args.Recursive && depth < args.MaxDepth {
					walk(filepath.Join(curAbs, name), rel, depth+1)
				}
				continue
			}
			if isSensitiveFile(rel) || ws.isDeniedByConfig(rel) {
				continue
			}
			info, ierr := de.Info()
			var size int64
			var mod string
			if ierr == nil {
				size = info.Size()
				mod = info.ModTime().UTC().Format(time.RFC3339)
			}
			entries = append(entries, FileEntry{Path: rel, Name: name, IsDir: false, Size: size, ModTime: mod})
		}
	}

	walk(absDir, relDir, 1)
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Path < entries[j].Path
	})

	total := len(entries)
	start := (args.Page - 1) * args.PageSize
	if start > total {
		start = total
	}
	end := start + args.PageSize
	if end > total {
		end = total
	}

	return okResp(req.RequestID, map[string]any{
		"workspace_id": ws.WorkspaceID,
		"path":         relDir,
		"entries":      entries[start:end],
		"total":        total,
		"page":         args.Page,
		"page_size":    args.PageSize,
		"has_more":     end < total || truncated,
	})
}

// ---------------------------------------------------------------------------
// READ_FILE
// ---------------------------------------------------------------------------

type ReadFileArgs struct {
	StartLine int   `json:"start_line,omitempty"`
	EndLine   int   `json:"end_line,omitempty"`
	MaxBytes  int64 `json:"max_bytes,omitempty"`
}

func (e *Executor) readFile(ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	var args ReadFileArgs
	if len(req.Args) > 0 {
		_ = json.Unmarshal(req.Args, &args)
	}
	if req.RelativePath == "" {
		return errResp(req.RequestID, "invalid_path", "文件路径不能为空")
	}
	absPath, relSlash, err := ws.ResolvePath(req.RelativePath, true)
	if err != nil {
		return errResp(req.RequestID, "invalid_path", err.Error())
	}
	if err := ws.CheckExtension(relSlash); err != nil {
		return errResp(req.RequestID, "ext_denied", err.Error())
	}
	f, err := os.Open(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return errResp(req.RequestID, "not_found", "文件不存在")
		}
		return errResp(req.RequestID, "io_error", err.Error())
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return errResp(req.RequestID, "io_error", err.Error())
	}
	if fi.IsDir() {
		return errResp(req.RequestID, "is_dir", "目标是目录，请使用 farm_list_files")
	}

	limit := ws.MaxFileSize
	if args.MaxBytes > 0 && args.MaxBytes < limit {
		limit = args.MaxBytes
	}
	if fi.Size() > limit && args.StartLine == 0 && args.EndLine == 0 {
		return errResp(req.RequestID, "file_too_large", fmt.Sprintf("文件过大 (%d 字节，上限 %d 字节)，请指定 start_line/end_line 分段读取", fi.Size(), limit))
	}

	// 即使分段读取也限制读取上限，避免把超大文件塞进内存。
	readCap := limit
	if args.StartLine > 0 || args.EndLine > 0 {
		readCap = 8 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(f, readCap+1))
	if err != nil {
		return errResp(req.RequestID, "io_error", err.Error())
	}
	if int64(len(raw)) > readCap {
		return errResp(req.RequestID, "file_too_large", fmt.Sprintf("文件超过读取上限 %d 字节", readCap))
	}
	if isBinary(raw) {
		return errResp(req.RequestID, "binary_file", "二进制文件不支持直接读取，请使用下载链接")
	}

	sum := sha256.Sum256(raw)
	shaHex := hex.EncodeToString(sum[:])

	rawContent := string(raw)
	redactedContent := redact.Text(rawContent)
	wasRedacted := redactedContent != rawContent
	content := redactedContent
	totalLines := strings.Count(content, "\n") + 1
	if content == "" {
		totalLines = 0
	}

	truncated := false
	if args.StartLine > 0 || args.EndLine > 0 {
		lines := strings.Split(content, "\n")
		s := args.StartLine
		if s <= 0 {
			s = 1
		}
		en := args.EndLine
		if en <= 0 || en > len(lines) {
			en = len(lines)
		}
		if s > len(lines) {
			content = ""
		} else {
			content = strings.Join(lines[s-1:en], "\n")
		}
		if int64(len(content)) > limit {
			content = content[:limit]
			truncated = true
		}
	}

	return okResp(req.RequestID, map[string]any{
		"workspace_id": ws.WorkspaceID,
		"path":         relSlash,
		"size":         fi.Size(),
		"sha256":       shaHex,
		"total_lines":  totalLines,
		"truncated":    truncated,
		"redacted":     wasRedacted,
		"content":      content,
	})
}

func isBinary(data []byte) bool {
	sample := data
	truncated := len(sample) > 8192
	if truncated {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	if truncated {
		// 截断可能切在多字节 UTF-8 字符中间，退回去掉末尾不完整的 rune 再校验。
		for i := len(sample) - 1; i >= 0 && len(sample)-i <= utf8.UTFMax; i-- {
			if utf8.RuneStart(sample[i]) {
				if !utf8.FullRune(sample[i:]) {
					sample = sample[:i]
				}
				break
			}
		}
	}
	return len(sample) > 0 && !utf8.Valid(sample)
}

// ---------------------------------------------------------------------------
// SEARCH_FILES
// ---------------------------------------------------------------------------

type SearchFilesArgs struct {
	Query       string `json:"query"`
	FilePattern string `json:"file_pattern,omitempty"`
	MaxResults  int    `json:"max_results,omitempty"`
	IgnoreCase  bool   `json:"ignore_case,omitempty"`
}

type SearchMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

func (e *Executor) searchFiles(ctx context.Context, ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	var args SearchFilesArgs
	if len(req.Args) > 0 {
		_ = json.Unmarshal(req.Args, &args)
	}
	if args.Query == "" {
		return errResp(req.RequestID, "invalid_args", "搜索关键字 query 不能为空")
	}
	if args.MaxResults <= 0 {
		args.MaxResults = 50
	}
	if args.MaxResults > 200 {
		args.MaxResults = 200
	}
	absDir, relDir, err := ws.ResolvePath(req.RelativePath, true)
	if err != nil {
		return errResp(req.RequestID, "invalid_path", err.Error())
	}

	needle := args.Query
	if args.IgnoreCase {
		needle = strings.ToLower(needle)
	}

	var matches []SearchMatch
	var scannedFiles int
	var scannedBytes int64
	truncated := false

	_ = filepath.WalkDir(absDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if ctx.Err() != nil {
			truncated = true
			return fs.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(ws.RootPath, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "." {
			relSlash = ""
		}

		if d.IsDir() {
			if relSlash != "" && (isExcludedDir(d.Name()) || ws.isDeniedByConfig(relSlash)) {
				return fs.SkipDir
			}
			return nil
		}
		if isSensitiveFile(relSlash) || ws.isDeniedByConfig(relSlash) {
			return nil
		}
		if err := ws.CheckExtension(relSlash); err != nil {
			return nil
		}
		if args.FilePattern != "" {
			ok1, _ := path.Match(args.FilePattern, d.Name())
			ok2, _ := path.Match(args.FilePattern, relSlash)
			if !ok1 && !ok2 {
				return nil
			}
		}
		if scannedFiles >= DefaultMaxSearchFiles || scannedBytes >= DefaultMaxSearchBytes {
			truncated = true
			return fs.SkipAll
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() > ws.MaxFileSize {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil || isBinary(data) {
			return nil
		}
		scannedFiles++
		scannedBytes += int64(len(data))

		lines := strings.Split(string(data), "\n")
		for idx, line := range lines {
			hay := line
			if args.IgnoreCase {
				hay = strings.ToLower(line)
			}
			if strings.Contains(hay, needle) {
				snip := strings.TrimRight(line, "\r")
				if len(snip) > 240 {
					snip = snip[:240] + "..."
				}
				matches = append(matches, SearchMatch{
					Path:    relSlash,
					Line:    idx + 1,
					Snippet: redact.Text(snip),
				})
				if len(matches) >= args.MaxResults {
					truncated = true
					return fs.SkipAll
				}
			}
		}
		return nil
	})

	return okResp(req.RequestID, map[string]any{
		"workspace_id":  ws.WorkspaceID,
		"path":          relDir,
		"query":         args.Query,
		"matches":       matches,
		"scanned_files": scannedFiles,
		"scanned_bytes": scannedBytes,
		"truncated":     truncated,
	})
}

// ---------------------------------------------------------------------------
// GIT_STATUS & GIT_DIFF
// ---------------------------------------------------------------------------

func runGit(ctx context.Context, root string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	hideWindow(cmd)
	var out, stderr bytes.Buffer
	cmd.Stdout = &limitWriter{buf: &out, max: DefaultMaxDiffBytes}
	cmd.Stderr = &limitWriter{buf: &stderr, max: 32 << 10}
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(redact.Text(msg))
	}
	return redact.Text(out.String()), nil
}

type limitWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	origLen := len(p)
	if w.buf.Len() >= w.max {
		return origLen, nil
	}
	remain := w.max - w.buf.Len()
	if len(p) > remain {
		p = p[:remain]
	}
	_, err := w.buf.Write(p)
	return origLen, err
}

func (e *Executor) gitStatus(ctx context.Context, ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	if _, err := os.Stat(filepath.Join(ws.RootPath, ".git")); err != nil {
		return errResp(req.RequestID, "not_git_repo", "该工作区不是 Git 仓库")
	}
	out, err := runGit(ctx, ws.RootPath, "status", "--porcelain=v2", "--branch")
	if err != nil {
		return errResp(req.RequestID, "git_error", err.Error())
	}
	var branch string
	var modified, added, deleted, untracked, conflicts []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "# branch.head "):
			branch = strings.TrimPrefix(line, "# branch.head ")
		case strings.HasPrefix(line, "? "):
			p := strings.TrimPrefix(line, "? ")
			if !isSensitiveFile(p) {
				untracked = append(untracked, p)
			}
		case strings.HasPrefix(line, "u "):
			fields := strings.Fields(line)
			if len(fields) >= 11 {
				conflicts = append(conflicts, fields[10])
			}
		case strings.HasPrefix(line, "1 ") || strings.HasPrefix(line, "2 "):
			fields := strings.Fields(line)
			if len(fields) >= 9 {
				xy := fields[1]
				p := fields[len(fields)-1]
				if isSensitiveFile(p) {
					continue
				}
				switch {
				case strings.Contains(xy, "D"):
					deleted = append(deleted, p)
				case strings.Contains(xy, "A"):
					added = append(added, p)
				default:
					modified = append(modified, p)
				}
			}
		}
	}
	dirty := len(modified)+len(added)+len(deleted)+len(untracked)+len(conflicts) > 0
	return okResp(req.RequestID, map[string]any{
		"workspace_id":  ws.WorkspaceID,
		"branch":        branch,
		"dirty":         dirty,
		"modified":      modified,
		"added":         added,
		"deleted":       deleted,
		"untracked":     untracked,
		"conflicts":     conflicts,
		"has_conflicts": len(conflicts) > 0,
	})
}

func (e *Executor) gitDiff(ctx context.Context, ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	if _, err := os.Stat(filepath.Join(ws.RootPath, ".git")); err != nil {
		return errResp(req.RequestID, "not_git_repo", "该工作区不是 Git 仓库")
	}
	gitArgs := []string{"diff", "--no-ext-diff", "--no-color"}
	if req.RelativePath != "" {
		_, relSlash, err := ws.ResolvePath(req.RelativePath, true)
		if err != nil {
			return errResp(req.RequestID, "invalid_path", err.Error())
		}
		gitArgs = append(gitArgs, "--", relSlash)
	}
	out, err := runGit(ctx, ws.RootPath, gitArgs...)
	if err != nil {
		return errResp(req.RequestID, "git_error", err.Error())
	}
	truncated := len(out) >= DefaultMaxDiffBytes
	return okResp(req.RequestID, map[string]any{
		"workspace_id": ws.WorkspaceID,
		"path":         req.RelativePath,
		"diff":         out,
		"truncated":    truncated,
	})
}

// ---------------------------------------------------------------------------
// WRITE_FILE & APPLY_PATCH
// ---------------------------------------------------------------------------

type WriteFileArgs struct {
	Content        string `json:"content"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

func (e *Executor) writeFile(ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	var args WriteFileArgs
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return errResp(req.RequestID, "invalid_args", "参数解析失败")
	}
	if req.RelativePath == "" {
		return errResp(req.RequestID, "invalid_path", "文件路径不能为空")
	}
	absPath, relSlash, err := ws.ResolvePath(req.RelativePath, true)
	if err != nil {
		return errResp(req.RequestID, "invalid_path", err.Error())
	}
	if err := ws.CheckExtension(relSlash); err != nil {
		return errResp(req.RequestID, "ext_denied", err.Error())
	}
	data := []byte(args.Content)
	if int64(len(data)) > ws.MaxFileSize {
		return errResp(req.RequestID, "file_too_large", fmt.Sprintf("内容过大 (%d 字节，上限 %d 字节)", len(data), ws.MaxFileSize))
	}

	var beforeSHA string
	if existing, rerr := os.ReadFile(absPath); rerr == nil {
		s := sha256.Sum256(existing)
		beforeSHA = hex.EncodeToString(s[:])
		if args.ExpectedSHA256 != "" && !strings.EqualFold(beforeSHA, strings.TrimSpace(args.ExpectedSHA256)) {
			return errResp(req.RequestID, "conflict", "文件已被并发修改，SHA-256 不匹配，请重新读取后再写入")
		}
	} else if !os.IsNotExist(rerr) {
		return errResp(req.RequestID, "io_error", rerr.Error())
	} else if args.ExpectedSHA256 != "" {
		return errResp(req.RequestID, "conflict", "期望文件存在但目标文件不存在")
	}

	if err := atomicWriteFile(ws, absPath, data, 0o644); err != nil {
		return errResp(req.RequestID, "io_error", err.Error())
	}
	afterSum := sha256.Sum256(data)
	return okResp(req.RequestID, map[string]any{
		"workspace_id":  ws.WorkspaceID,
		"path":          relSlash,
		"before_sha256": beforeSHA,
		"after_sha256":  hex.EncodeToString(afterSum[:]),
		"bytes_written": len(data),
	})
}

type ApplyPatchArgs struct {
	Patch          string `json:"patch"`
	DryRun         *bool  `json:"dry_run,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

func (e *Executor) applyPatch(ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	var args ApplyPatchArgs
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return errResp(req.RequestID, "invalid_args", "参数解析失败")
	}
	if req.RelativePath == "" {
		return errResp(req.RequestID, "invalid_path", "文件路径不能为空")
	}
	if strings.TrimSpace(args.Patch) == "" {
		return errResp(req.RequestID, "invalid_args", "patch 不能为空")
	}
	dryRun := true
	if args.DryRun != nil {
		dryRun = *args.DryRun
	}

	absPath, relSlash, err := ws.ResolvePath(req.RelativePath, true)
	if err != nil {
		return errResp(req.RequestID, "invalid_path", err.Error())
	}
	if err := ws.CheckExtension(relSlash); err != nil {
		return errResp(req.RequestID, "ext_denied", err.Error())
	}

	orig, err := os.ReadFile(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return errResp(req.RequestID, "not_found", "目标文件不存在")
		}
		return errResp(req.RequestID, "io_error", err.Error())
	}
	beforeSum := sha256.Sum256(orig)
	beforeSHA := hex.EncodeToString(beforeSum[:])
	if args.ExpectedSHA256 != "" && !strings.EqualFold(beforeSHA, strings.TrimSpace(args.ExpectedSHA256)) {
		return errResp(req.RequestID, "conflict", "文件已被并发修改，SHA-256 不匹配，请重新读取后再应用 Patch")
	}

	patched, hunksApplied, err := ApplyUnifiedPatch(string(orig), args.Patch)
	if err != nil {
		return errResp(req.RequestID, "patch_conflict", err.Error())
	}
	if int64(len(patched)) > ws.MaxFileSize {
		return errResp(req.RequestID, "file_too_large", fmt.Sprintf("Patch 后文件超过上限 %d 字节", ws.MaxFileSize))
	}

	afterSum := sha256.Sum256([]byte(patched))
	afterSHA := hex.EncodeToString(afterSum[:])
	if !dryRun {
		if err := atomicWriteFile(ws, absPath, []byte(patched), 0o644); err != nil {
			return errResp(req.RequestID, "io_error", err.Error())
		}
	}

	return okResp(req.RequestID, map[string]any{
		"workspace_id":  ws.WorkspaceID,
		"path":          relSlash,
		"dry_run":       dryRun,
		"applied":       !dryRun,
		"hunks":         hunksApplied,
		"before_sha256": beforeSHA,
		"after_sha256":  afterSHA,
	})
}

func atomicWriteFile(ws *Config, target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// 创建目录后再次校验父目录与目标路径真实位置，降低并发替换竞态。
	if rel, rerr := filepath.Rel(ws.RootPath, target); rerr != nil {
		return ErrPathEscape
	} else if _, _, verr := ws.ResolvePath(rel, true); verr != nil {
		return verr
	}
	tmp, err := os.CreateTemp(dir, ".farm-mcp-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	// rename 前最后一次复核目标未被替换成 symlink / junction。
	if fi, lerr := os.Lstat(target); lerr == nil && isLinkOrReparse(target, fi) {
		return ErrPathEscape
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	ok = true
	return nil
}

// ---------------------------------------------------------------------------
// RUN_CHECK (预注册任务；开启 allow_any_command 后允许执行任意命令)
// ---------------------------------------------------------------------------

type RunCheckArgs struct {
	Task       string `json:"task"`
	Command    string `json:"command,omitempty"`
	WorkSubDir string `json:"work_subdir,omitempty"`
}

func (e *Executor) runCheck(ctx context.Context, ws *Config, req protocol.WorkspaceRequest) protocol.WorkspaceResponse {
	var args RunCheckArgs
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return errResp(req.RequestID, "invalid_args", "参数解析失败")
	}
	taskName := strings.TrimSpace(args.Task)
	rawCmd := strings.TrimSpace(args.Command)
	if taskName == "" && rawCmd == "" {
		return errResp(req.RequestID, "invalid_args", "task 或 command 至少填写一项")
	}

	var cmd *exec.Cmd
	workDir := ws.RootPath
	timeoutSec := 180
	label := taskName

	if taskName != "" {
		td, ok := ws.Tasks[taskName]
		if !ok {
			return errResp(req.RequestID, "unknown_task", fmt.Sprintf("未注册的检查任务 %q", taskName))
		}
		if strings.TrimSpace(td.Command) == "" {
			return errResp(req.RequestID, "invalid_task", "任务配置缺少可执行程序")
		}
		if td.WorkSubDir != "" {
			wd, _, err := ws.ResolvePath(td.WorkSubDir, false)
			if err != nil {
				return errResp(req.RequestID, "invalid_task", err.Error())
			}
			workDir = wd
		}
		if td.TimeoutSec > 0 {
			timeoutSec = td.TimeoutSec
		}
	} else {
		if !ws.AllowAnyCommand {
			return errResp(req.RequestID, "arbitrary_command_denied", "该工作区未开启「允许任意命令」，请使用预注册任务或在 MCP 设置中开启")
		}
		if strings.TrimSpace(args.WorkSubDir) != "" {
			wd, _, err := ws.ResolvePath(args.WorkSubDir, false)
			if err != nil {
				return errResp(req.RequestID, "invalid_args", err.Error())
			}
			workDir = wd
		}
		label = "command"
	}

	tctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	if taskName != "" {
		td := ws.Tasks[taskName]
		// 预注册任务直接 exec 可执行文件 + 固定参数列表，不经 shell 解释。
		cmd = exec.CommandContext(tctx, td.Command, td.Args...)
	} else {
		cmd = shellCommand(tctx, rawCmd)
	}
	cmd.Dir = workDir
	hideWindow(cmd)

	var out bytes.Buffer
	const maxLog = 256 << 10
	lw := &limitWriter{buf: &out, max: maxLog}
	cmd.Stdout = lw
	cmd.Stderr = lw

	started := time.Now()
	err := cmd.Run()
	durationMS := time.Since(started).Milliseconds()

	exitCode := 0
	status := "done"
	if err != nil {
		if errors.Is(tctx.Err(), context.DeadlineExceeded) {
			status = "timeout"
			exitCode = -1
		} else {
			status = "failed"
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				exitCode = ee.ExitCode()
			} else {
				exitCode = -1
			}
		}
	}

	return okResp(req.RequestID, map[string]any{
		"workspace_id": ws.WorkspaceID,
		"task":         label,
		"status":       status,
		"exit_code":    exitCode,
		"duration_ms":  durationMS,
		"output":       redact.Text(out.String()),
	})
}
