package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

const testOperatorPW = "test-pass-9f3a-2026"

func TestOperatorPasswordHashArgon2id(t *testing.T) {
	hash, err := HashOperatorPassword(testOperatorPW)
	if err != nil {
		t.Fatalf("HashOperatorPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "argon2id$v=19$m=") {
		t.Fatalf("应为自描述 Argon2id 格式，实际 %s", hash)
	}
	if strings.Contains(hash, testOperatorPW) {
		t.Fatalf("哈希里不应出现明文: %s", hash)
	}
	// 同一密码每次设置必须使用独立随机 Salt
	hash2, err := HashOperatorPassword(testOperatorPW)
	if err != nil {
		t.Fatal(err)
	}
	if hash == hash2 {
		t.Fatal("两次设置同一密码不应得到相同哈希（salt 必须随机）")
	}

	cfg := &Config{OperatorPasswordHash: hash}
	if ok, rehash := cfg.VerifyOperatorPassword(testOperatorPW); !ok || rehash {
		t.Fatalf("正确密码应通过且不需重哈希: ok=%v rehash=%v", ok, rehash)
	}
	if cfg.CheckOperatorPassword("111112") {
		t.Fatal("错误密码不应通过")
	}
	if cfg.CheckOperatorPassword("") {
		t.Fatal("空密码不应通过")
	}
	if (&Config{}).CheckOperatorPassword(testOperatorPW) {
		t.Fatal("没配置哈希时不应通过")
	}
	// 超长密码不能把 Argon2id 变成资源消耗攻击
	if cfg.CheckOperatorPassword(strings.Repeat("x", MaxOperatorPasswordLen+1)) {
		t.Fatal("超长输入应直接拒绝")
	}
}

func TestOperatorPasswordPolicyLength(t *testing.T) {
	if _, err := HashOperatorPassword(strings.Repeat("a", MinOperatorPasswordLen-1)); err == nil {
		t.Fatalf("%d 位密码应被拒绝", MinOperatorPasswordLen-1)
	}
	if _, err := HashOperatorPassword(strings.Repeat("a", MinOperatorPasswordLen)); err != nil {
		t.Fatalf("%d 位密码应通过: %v", MinOperatorPasswordLen, err)
	}
	if _, err := HashOperatorPassword(strings.Repeat("a", MaxOperatorPasswordLen+1)); err == nil {
		t.Fatal("超长密码应被拒绝")
	}
}

// 旧格式 salt:sha256(salt||password) 仍可登录，但必须标记需要升级。
func TestLegacyOperatorPasswordHashVerifiesAndNeedsRehash(t *testing.T) {
	salt := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	sum := sha256.Sum256(append(append([]byte(nil), salt...), []byte(testOperatorPW)...))
	legacy := hex.EncodeToString(salt) + ":" + hex.EncodeToString(sum[:])
	cfg := &Config{OperatorPasswordHash: legacy}
	ok, rehash := cfg.VerifyOperatorPassword(testOperatorPW)
	if !ok || !rehash {
		t.Fatalf("旧哈希应验证通过并要求升级: ok=%v rehash=%v", ok, rehash)
	}
	if cfg.CheckOperatorPassword("wrong-password") {
		t.Fatal("旧哈希错误密码不应通过")
	}
	if ok, _ := cfg.VerifyOperatorPassword("wrong-password"); ok {
		t.Fatal("旧哈希错误密码不应通过")
	}
}

// 回归：Save 用的是自定义 wire 结构，漏字段会让密码「设置成功但一重载就没了」。
func TestOperatorPasswordSurvivesSaveLoad(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限，跳过落盘用例")
	}
	dir := t.TempDir()
	hash, err := HashOperatorPassword(testOperatorPW)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		Listen: "127.0.0.1:0", StateDir: dir, AdminToken: "admin-token-123456",
		OperatorPasswordHash: hash,
		SourcePath:           filepath.Join(dir, "nodes.yaml"),
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(cfg.SourcePath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.OperatorPasswordHash != hash {
		t.Fatal("Save/Load 之后运维密码哈希丢了")
	}
	if !got.CheckOperatorPassword(testOperatorPW) {
		t.Fatal("重载后正确密码不应失效")
	}
}

// 旧哈希验证通过后用 Argon2id 重哈希，新哈希只验证一次即通过且不再要求升级。
func TestLegacyPasswordRehashToArgon2id(t *testing.T) {
	salt := []byte("0123456789abcdef")
	sum := sha256.Sum256(append(append([]byte(nil), salt...), []byte(testOperatorPW)...))
	legacy := hex.EncodeToString(salt) + ":" + hex.EncodeToString(sum[:])
	cfg := &Config{OperatorPasswordHash: legacy}
	if ok, rehash := cfg.VerifyOperatorPassword(testOperatorPW); !ok || !rehash {
		t.Fatalf("旧哈希应验证通过并要求升级: ok=%v rehash=%v", ok, rehash)
	}
	newHash, err := HashOperatorPassword(testOperatorPW)
	if err != nil {
		t.Fatal(err)
	}
	cfg.OperatorPasswordHash = newHash
	if ok, rehash := cfg.VerifyOperatorPassword(testOperatorPW); !ok || rehash {
		t.Fatalf("重哈希后应直接通过且不再升级: ok=%v rehash=%v", ok, rehash)
	}
}

func TestIsMeshSource(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"10.144.0.11:5000", true},
		{"10.144.0.10:5000", true},
		{"127.0.0.1:5000", true},
		{"[::1]:5000", true},
		{"8.8.8.8:5000", false},
		{"10.144.1.1:5000", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/v1/nodes", nil)
		r.RemoteAddr = c.addr
		if got := isMeshSource(r); got != c.want {
			t.Errorf("isMeshSource(%q)=%v, want %v", c.addr, got, c.want)
		}
	}
}

// 限速器单元测试：窗口内失败计数、超限拒绝、到期恢复、成功清除。
func TestAuthLimiterWindowAndRecovery(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newAuthLimiter()
	l.now = func() time.Time { return now }
	const key = "1.2.3.4"

	for i := 0; i < authMaxFails; i++ {
		if ok, _ := l.allow(key); !ok {
			t.Fatalf("第 %d 次失败前应仍允许尝试", i+1)
		}
		l.fail(key)
	}
	if ok, wait := l.allow(key); ok || wait <= 0 || wait > authFailWindow {
		t.Fatalf("超过 %d 次失败后应拒绝并给出等待时间: ok=%v wait=%v", authMaxFails, ok, wait)
	}
	// 另一个来源 IP 不受影响
	if ok, _ := l.allow("5.6.7.8"); !ok {
		t.Fatal("不同 IP 不应被一起限速")
	}
	// 窗口到期自动恢复
	now = now.Add(authFailWindow + time.Second)
	if ok, _ := l.allow(key); !ok {
		t.Fatal("窗口到期后应自动恢复，不能永久锁定")
	}
	// 成功登录清除计数
	l.fail(key)
	l.success(key)
	for i := 0; i < authMaxFails; i++ {
		l.fail(key)
	}
	if ok, _ := l.allow(key); ok {
		t.Fatal("失败计数应在 success 后重新开始")
	}
}

func postWithToken(t *testing.T, h http.Handler, method, path, token, remote string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Authorization", protocol.BearerPrefix+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if remote != "" {
		req.RemoteAddr = remote
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// 错误密码触发限速；窗口到期后正确密码恢复；日志不落密码。
func TestOperatorAuthRateLimitHTTP(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	hash, err := HashOperatorPassword(testOperatorPW)
	if err != nil {
		t.Fatal(err)
	}
	cfg := srv.config().clone()
	cfg.OperatorPasswordHash = hash
	srv.cfg.Store(cfg)

	now := time.Unix(3000, 0)
	srv.authLimit.now = func() time.Time { return now }
	h := srv.Handler()

	// 连续错误密码直到超过上限
	for i := 0; i < authMaxFails; i++ {
		w := postWithToken(t, h, "GET", "/v1/nodes", "wrong-password", "10.144.0.11:5000", nil)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次错误密码应 401，实际 %d", i+1, w.Code)
		}
	}
	now = now.Add(time.Second)

	// 同一 IP 正确密码也应被限速 429
	w := postWithToken(t, h, "GET", "/v1/nodes", testOperatorPW, "10.144.0.11:5000", nil)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("窗口内超限应 429，实际 %d", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 应带 Retry-After")
	}
	// 另一个来源 IP 不受影响
	w = postWithToken(t, h, "GET", "/v1/nodes", testOperatorPW, "10.144.0.99:5000", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("其他来源 IP 应正常登录，实际 %d", w.Code)
	}

	// 窗口到期后恢复
	now = now.Add(authFailWindow + time.Second)
	w = postWithToken(t, h, "GET", "/v1/nodes", testOperatorPW, "10.144.0.11:5000", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("窗口到期后正确密码应 200，实际 %d", w.Code)
	}

	// 审计里不得出现密码或令牌原文
	rows, err := st.ListAudit(context.Background(), storage.AuditFilter{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	sawFail := false
	for _, r := range rows {
		blob := r.Caller + r.NodeID + r.Action + r.Target + r.Status
		if strings.Contains(blob, "wrong-password") || strings.Contains(blob, testOperatorPW) {
			t.Fatalf("审计泄露了密码: %+v", r)
		}
		if r.Action == "auth_failed" {
			sawFail = true
		}
	}
	if !sawFail {
		t.Fatal("认证失败应写入审计")
	}
}

// 旧哈希登录成功后自动升级为 Argon2id 并落盘。
func TestLegacyOperatorPasswordUpgradesOnLogin(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限，跳过落盘用例")
	}
	salt := []byte("0123456789abcdef")
	sum := sha256.Sum256(append(append([]byte(nil), salt...), []byte(testOperatorPW)...))
	legacy := hex.EncodeToString(salt) + ":" + hex.EncodeToString(sum[:])

	dir := t.TempDir()
	cfg := &Config{
		Listen: "127.0.0.1:0", AdminToken: "admin-test", StateDir: dir,
		OperatorPasswordHash: legacy,
		SourcePath:           filepath.Join(dir, "nodes.yaml"),
	}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	st, err := storage.Open(filepath.Join(dir, "farm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, err := New(cfg, st, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, err := http.NewRequest("GET", ts.URL+"/v1/nodes", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", protocol.BearerPrefix+testOperatorPW)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("旧哈希正确密码应登录成功，实际 %d", resp.StatusCode)
	}

	// 内存配置与磁盘配置都必须已升级为 Argon2id
	if got := srv.config().OperatorPasswordHash; !strings.HasPrefix(got, "argon2id$") {
		t.Fatalf("登录后内存哈希应升级为 Argon2id，实际 %s", got)
	}
	loaded, err := Load(cfg.SourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(loaded.OperatorPasswordHash, "argon2id$") {
		t.Fatalf("登录后磁盘哈希应升级为 Argon2id，实际 %s", loaded.OperatorPasswordHash)
	}
	if ok, rehash := loaded.VerifyOperatorPassword(testOperatorPW); !ok || rehash {
		t.Fatalf("升级后的哈希应验证通过且不再需要升级: ok=%v rehash=%v", ok, rehash)
	}

	// 再次用同一密码登录仍然成功（走新格式）
	req2, _ := http.NewRequest("GET", ts.URL+"/v1/nodes", nil)
	req2.Header.Set("Authorization", protocol.BearerPrefix+testOperatorPW)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("升级后再次登录应成功，实际 %d", resp2.StatusCode)
	}
}

// 高危接口只认管理令牌，运维密码不能改节点配置 / 拉安装包（内含令牌）。
func TestOperatorPasswordCannotCallHighRiskAPI(t *testing.T) {
	srv, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	hash, err := HashOperatorPassword(testOperatorPW)
	if err != nil {
		t.Fatal(err)
	}
	cfg := srv.config().clone()
	cfg.OperatorPasswordHash = hash
	srv.cfg.Store(cfg)

	req := func(method, path, token string, body any) int {
		var rd *strings.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		} else {
			rd = strings.NewReader("")
		}
		r, err := http.NewRequest(method, ts.URL+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", protocol.BearerPrefix+token)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	// 运维密码可以读节点表、看任务
	if code := req("GET", "/v1/nodes", testOperatorPW, nil); code != http.StatusOK {
		t.Fatalf("运维密码读节点表应 200，实际 %d", code)
	}
	// 但不能改节点配置（否则可自扩 allowed_dirs）或拉安装包
	dirs := []string{"/"}
	if code := req("PATCH", "/v1/nodes/n1", testOperatorPW, map[string]any{"allowed_dirs": dirs}); code != http.StatusUnauthorized {
		t.Fatalf("运维密码改节点配置应 401，实际 %d", code)
	}
	if code := req("GET", "/v1/nodes/n1/kit?os=linux", testOperatorPW, nil); code != http.StatusUnauthorized {
		t.Fatalf("运维密码拉安装包应 401，实际 %d", code)
	}
	if code := req("POST", "/v1/jobs/gc", testOperatorPW, map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("运维密码调 GC 应 401，实际 %d", code)
	}
	// 管理令牌不受影响
	if code := req("PATCH", "/v1/nodes/n1", "admin-test", map[string]any{"note": "ok"}); code != http.StatusOK {
		t.Fatalf("管理令牌改节点应 200，实际 %d", code)
	}
}
