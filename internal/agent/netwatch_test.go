package agent

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

func TestNetworkSignatureStable(t *testing.T) {
	a := networkSignature()
	b := networkSignature()
	if a == "" {
		t.Fatal("networkSignature 不应为空")
	}
	if a != b {
		t.Fatalf("同一时刻两次采样不应不同:\n%s\n%s", a, b)
	}
}

func TestWatchNetworkFiresOnChange(t *testing.T) {
	oldInterval, oldSettle, oldSig := netWatchInterval, netWatchSettle, networkSignature
	defer func() {
		netWatchInterval, netWatchSettle, networkSignature = oldInterval, oldSettle, oldSig
	}()
	netWatchInterval = 10 * time.Millisecond
	netWatchSettle = 10 * time.Millisecond
	var cur atomic.Value
	cur.Store("a")
	networkSignature = func() string { return cur.Load().(string) }

	a := &Agent{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hit := make(chan struct{}, 1)
	go a.watchNetwork(ctx, func() { hit <- struct{}{} })

	time.Sleep(30 * time.Millisecond)
	cur.Store("b")
	select {
	case <-hit:
	case <-time.After(2 * time.Second):
		t.Fatal("网卡签名变化后没有触发重连")
	}
}

func TestShortSig(t *testing.T) {
	if got := shortSig("abc"); got != "abc" {
		t.Fatalf("短串应原样返回: %q", got)
	}
	long := make([]byte, 300)
	for i := range long {
		long[i] = 'x'
	}
	if got := shortSig(string(long)); len(got) != 163 {
		t.Fatalf("长串应截到 163 字符，实际 %d", len(got))
	}
}
