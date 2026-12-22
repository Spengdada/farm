package hub

import (
	"sync"
	"time"
)

// 运维密码在线猜测限速：同一来源 IP 在 1 分钟内最多失败 authMaxFails 次，
// 超过后先拒绝，窗口到期自动恢复。只做这一层——内网工具不需要账号锁定，
// 也不做全局计数（否则任何一台机器都能故意输错把管理员锁在门外）。
const (
	authMaxFails   = 5
	authFailWindow = time.Minute
)

type authFailEntry struct {
	fails int
	reset time.Time
}

type authLimiter struct {
	mu  sync.Mutex
	m   map[string]*authFailEntry
	now func() time.Time
}

func newAuthLimiter() *authLimiter {
	return &authLimiter{m: make(map[string]*authFailEntry), now: time.Now}
}

// allow 报告该来源当前是否还能尝试；超限时返回还需等待的时间。
func (l *authLimiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e := l.m[key]
	if e == nil || !now.Before(e.reset) || e.fails < authMaxFails {
		return true, 0
	}
	return false, e.reset.Sub(now)
}

// fail 记一次失败；窗口从第一次失败开始算。
func (l *authLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.m) > 1024 {
		l.pruneLocked(now)
	}
	e := l.m[key]
	if e == nil || !now.Before(e.reset) {
		e = &authFailEntry{reset: now.Add(authFailWindow)}
		l.m[key] = e
	}
	e.fails++
}

// success 清除该来源的失败计数。
func (l *authLimiter) success(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

func (l *authLimiter) pruneLocked(now time.Time) {
	for k, e := range l.m {
		if !now.Before(e.reset) {
			delete(l.m, k)
		}
	}
}
