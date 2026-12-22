package agent

import (
	"testing"
	"time"
)

func TestJitteredBackoffStaysInBand(t *testing.T) {
	for _, base := range []time.Duration{time.Second, 2 * time.Second, 30 * time.Second} {
		lo := base - base/4
		hi := base + base/4
		for i := 0; i < 200; i++ {
			got := jitteredBackoff(base)
			if got < lo || got > hi {
				t.Fatalf("jitteredBackoff(%v) = %v, 超出 [%v, %v]", base, got, lo, hi)
			}
		}
	}
	if got := jitteredBackoff(0); got != 0 {
		t.Fatalf("0 应返回 0，得到 %v", got)
	}
}
