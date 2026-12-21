package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCompareVersion(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"v1.0.0", "1.0.0", 0},
		{"1.0.1", "v1.0.0", 1},
		{"1.0.0", "1.0.1", -1},
		{"1.10.0", "1.9.9", 1},
	} {
		if got := compareVersion(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersion(%q,%q)=%d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestFetchLatestRelease(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/releases/latest" {
			t.Fatalf("path=%s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Fatalf("missing auth header")
		}
		_, _ = w.Write([]byte(`{"tag_name":"v1.2.3","html_url":"https://github.com/o/r/releases/tag/v1.2.3","published_at":"2026-12-16T00:00:00Z","assets":[]}`))
	}))
	defer ts.Close()
	t.Setenv("FARM_GITHUB_API", ts.URL)
	t.Setenv("FARM_GITHUB_REPO", "o/r")
	t.Setenv("FARM_GITHUB_TOKEN", "test-token")
	rel, err := fetchLatestRelease(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.TagName != "v1.2.3" || rel.HTMLURL == "" {
		t.Fatalf("release=%+v", rel)
	}
}
