package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const defaultGitHubRepo = "Spengdada/farm"

type githubAsset struct {
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	HTMLURL     string        `json:"html_url"`
	PublishedAt string        `json:"published_at"`
	Body        string        `json:"body"`
	Assets      []githubAsset `json:"assets"`
}

type versionCheckInfo struct {
	Current         string `json:"current"`
	Latest          string `json:"latest,omitempty"`
	LatestTag       string `json:"latest_tag,omitempty"`
	ReleaseURL      string `json:"release_url,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	CheckedAt       string `json:"checked_at"`
	Error           string `json:"error,omitempty"`
}

func githubAPIRoot() string {
	if v := strings.TrimSpace(os.Getenv("FARM_GITHUB_API")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://api.github.com"
}

func githubRepo() string {
	if v := strings.TrimSpace(os.Getenv("FARM_GITHUB_REPO")); v != "" {
		return strings.Trim(v, "/")
	}
	return defaultGitHubRepo
}

// githubToken 优先读环境变量；没配时尝试 gh CLI 的登录态（本机已 gh auth login 的情况）。
// 这个仓库目前是 private，匿名调 GitHub API 拿不到 release。
func githubToken(ctx context.Context) string {
	for _, k := range []string{"FARM_GITHUB_TOKEN", "GITHUB_TOKEN", "GH_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "gh", "auth", "token").Output()
	if err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}

func fetchLatestRelease(ctx context.Context) (*githubRelease, error) {
	url := githubAPIRoot() + "/repos/" + githubRepo() + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "farm-ui-version-check")
	if tok := githubToken(ctx); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上 GitHub：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("GitHub 返回 HTTP %d：仓库是私有的或没有 Release；需要 FARM_GITHUB_TOKEN 或先 gh auth login", resp.StatusCode)
		}
		return nil, fmt.Errorf("GitHub 返回 HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("GitHub Release 返回不是合法 JSON：%w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return nil, fmt.Errorf("GitHub Release 没有 tag_name")
	}
	return &rel, nil
}

// compareVersion 只比较数字段（v1.2.3 / 1.2.3 等价）。
func compareVersion(a, b string) int {
	parse := func(s string) []int {
		s = strings.TrimPrefix(strings.TrimSpace(s), "v")
		fields := strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
		out := make([]int, 0, len(fields))
		for _, f := range fields {
			n, _ := strconv.Atoi(f)
			out = append(out, n)
		}
		return out
	}
	pa, pb := parse(a), parse(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func (s *server) versionCheck(ctx context.Context) versionCheckInfo {
	s.versionMu.Lock()
	defer s.versionMu.Unlock()
	ttl := 30 * time.Minute
	if s.versionValue.Error != "" {
		ttl = time.Minute
	}
	if !s.versionAt.IsZero() && time.Since(s.versionAt) < ttl {
		out := s.versionValue
		out.Current = Version
		return out
	}
	out := versionCheckInfo{Current: Version, CheckedAt: time.Now().Format(time.RFC3339)}
	rel, err := fetchLatestRelease(ctx)
	if err != nil {
		out.Error = err.Error()
	} else {
		out.LatestTag = rel.TagName
		out.Latest = strings.TrimPrefix(rel.TagName, "v")
		out.ReleaseURL = rel.HTMLURL
		out.PublishedAt = rel.PublishedAt
		out.UpdateAvailable = compareVersion(out.Latest, Version) > 0
	}
	s.versionAt = time.Now()
	s.versionValue = out
	return out
}

func (s *server) handleVersionCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.versionCheck(ctx))
}
