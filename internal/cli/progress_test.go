package cli

import (
	"bytes"
	"io"
	"testing"
)

func TestParseRateLimit(t *testing.T) {
	cases := map[string]int64{
		"":        0,
		"5MB":     5 << 20,
		"5mb/s":   5 << 20,
		"500KB/s": 500 << 10,
		"1024":    1024,
		"2G":      2 << 30,
	}
	for in, want := range cases {
		got, err := parseRateLimit(in)
		if err != nil || got != want {
			t.Fatalf("parseRateLimit(%q)=%d,%v want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"abc", "0", "-5MB"} {
		if _, err := parseRateLimit(in); err == nil {
			t.Fatalf("parseRateLimit(%q) 应报错", in)
		}
	}
}

func TestRateLimitedReaderCopiesAllBytes(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 4096)
	rr := &rateLimitedReader{r: bytes.NewReader(payload), rate: 1 << 20}
	got, err := io.ReadAll(rr)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("限速 reader 不应丢数据: n=%d err=%v", len(got), err)
	}
}
