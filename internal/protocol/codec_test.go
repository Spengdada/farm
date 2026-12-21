package protocol

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 空载连接只过控制帧也必须活着。
//
// 回归背景：0.1.3 之前 WSConn 没给 ping/pong 续读超时，所有节点每 90 秒
// 被判一次死，日志里刷满「agent 下线 / agent 上线」，正在跑的任务被打成 unknown。
func TestWSConn_KeepAliveRenewsReadDeadline(t *testing.T) {
	const (
		readTimeout = 300 * time.Millisecond
		idleFor     = 1500 * time.Millisecond
		pingEvery   = 60 * time.Millisecond
	)

	serverSide := make(chan *WSConn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := Upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		serverSide <- NewWSConn(raw)
	}))
	defer srv.Close()

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	raw, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	agentSide := NewWSConn(raw)

	var hubSide *WSConn
	select {
	case hubSide = <-serverSide:
	case <-time.After(2 * time.Second):
		t.Fatal("handler 没有把连接交出来")
	}

	// hub 侧只发 ping，agent 侧一个字节业务数据都不发。
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tk := time.NewTicker(pingEvery)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				if err := hubSide.Ping(); err != nil {
					return
				}
			}
		}
	}()

	// agent 侧：pong 不续期的话，这里会在 readTimeout 后拿到 i/o timeout。
	agentErr := make(chan error, 1)
	go func() {
		for {
			e, err := agentSide.Read(readTimeout)
			if err != nil {
				agentErr <- err
				return
			}
			if e.Type == TypeHello {
				agentErr <- nil
				return
			}
		}
	}()

	// hub 侧：它收到的只有 agent 回的 pong，同样不能超时。
	hubErr := make(chan error, 1)
	go func() {
		for {
			if _, err := hubSide.Read(readTimeout); err != nil {
				hubErr <- err
				return
			}
		}
	}()

	time.Sleep(idleFor)

	env, err := NewEnvelope(TypeHello, Hello{NodeID: "node-a"})
	if err != nil {
		t.Fatalf("envelope: %v", err)
	}
	if err := hubSide.Write(env); err != nil {
		t.Fatalf("write: %v", err)
	}

	select {
	case err := <-agentErr:
		if err != nil {
			t.Fatalf("空载 %s 后连接被判死：%v", idleFor, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("agent 侧没收到数据帧")
	}

	select {
	case err := <-hubErr:
		t.Fatalf("hub 侧空载连接被判死：%v", err)
	default:
	}
}
