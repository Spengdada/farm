package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// 连接层的三个时间常量。心跳 15s，写超时留足余量。
const (
	WriteTimeout = 20 * time.Second
	ReadTimeout  = 90 * time.Second // 大于 3 个心跳周期
	PingInterval = 25 * time.Second
	BearerPrefix = "Bearer "
)

// ErrEnvelopeTooLarge 表示对端发来超限消息，属于攻击或严重 bug，直接断链。
var ErrEnvelopeTooLarge = errors.New("protocol: envelope too large")

// WSConn 包一层 websocket.Conn，解决两件事：
//  1. gorilla 不允许并发写，这里用互斥串行化；
//  2. 统一加写超时，避免半死连接把 agent 卡住。
type WSConn struct {
	c  *websocket.Conn
	mu sync.Mutex
}

// NewWSConn 包装一个已升级完成的连接。
func NewWSConn(c *websocket.Conn) *WSConn {
	// 单条消息上限，防止对端发巨型帧打爆内存。
	c.SetReadLimit(MaxEnvelopeBytes)
	w := &WSConn{c: c}
	w.installKeepAlive()
	return w
}

// installKeepAlive 让 ping/pong 控制帧延展读超时。
//
// 这是个真会咬人的坑：空载连接的 Read 会阻塞 ReadTimeout，期间只有控制帧进来，
// 而 gorilla 的控制帧由内部循环消化、不返回给 ReadMessage。不在这里续期的话，
// 每隔 ReadTimeout 必然 read i/o timeout 一次 —— 0.1.3 之前 5 台机器每 90 秒
// 集体掉线重连，日志里全是「agent 下线 / agent 上线」。
//
// ping 也顺手在这里回 pong：默认 handler 不持锁写，会和业务写撞车。
func (w *WSConn) installKeepAlive() {
	renew := func() error { return w.c.SetReadDeadline(time.Now().Add(ReadTimeout)) }
	w.c.SetPongHandler(func(string) error { return renew() })
	w.c.SetPingHandler(func(appData string) error {
		if err := renew(); err != nil {
			return err
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if err := w.c.SetWriteDeadline(time.Now().Add(WriteTimeout)); err != nil {
			return err
		}
		return w.c.WriteMessage(websocket.PongMessage, []byte(appData))
	})
}

// Write 发一帧。
func (w *WSConn) Write(e *Envelope) error {
	b, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("protocol: marshal envelope: %w", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.c.SetWriteDeadline(time.Now().Add(WriteTimeout)); err != nil {
		return err
	}
	return w.c.WriteMessage(websocket.TextMessage, b)
}

// Read 收一帧。超时由调用方通过 deadline 控制；传零值表示用默认 ReadTimeout。
func (w *WSConn) Read(timeout time.Duration) (*Envelope, error) {
	if timeout <= 0 {
		timeout = ReadTimeout
	}
	if err := w.c.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	_, b, err := w.c.ReadMessage()
	if err != nil {
		return nil, err
	}
	var e Envelope
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("protocol: unmarshal envelope: %w", err)
	}
	if e.V != Version {
		return nil, fmt.Errorf("protocol: version mismatch, peer=%d local=%d", e.V, Version)
	}
	return &e, nil
}

// Ping 发底层 ping 控制帧，保活并让 NAT 保持打开。
func (w *WSConn) Ping() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.c.SetWriteDeadline(time.Now().Add(WriteTimeout)); err != nil {
		return err
	}
	return w.c.WriteMessage(websocket.PingMessage, nil)
}

// Close 关连接。
func (w *WSConn) Close() error { return w.c.Close() }

// BearerToken 从 Authorization 头取 token。也接受 ?token= 以兼容浏览器调试。
func BearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > len(BearerPrefix) && h[:len(BearerPrefix)] == BearerPrefix {
		return h[len(BearerPrefix):]
	}
	return r.URL.Query().Get("token")
}

// Upgrader 是 hub 侧统一的 WS 升级器。CheckOrigin 恒真：
// 鉴权靠 Bearer token，不靠 Origin，agent 不是浏览器。
var Upgrader = websocket.Upgrader{
	ReadBufferSize:  16 << 10,
	WriteBufferSize: 16 << 10,
	CheckOrigin:     func(*http.Request) bool { return true },
}
