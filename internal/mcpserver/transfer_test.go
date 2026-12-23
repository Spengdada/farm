package mcpserver

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func saveTestFileCap(t *testing.T, gw *Gateway, rawTok, nodeID, op, relPath string, expiresAt time.Time, maxUses int) {
	t.Helper()
	err := gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(rawTok),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       nodeID,
		WorkspaceID:  "totry_front",
		Operation:    op,
		RelativePath: relPath,
		MaxSize:      1024,
		ExpiresAt:    expiresAt,
		MaxUses:      maxUses,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func doUploadReq(t *testing.T, baseURL, rawTok, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, baseURL+"/ul/"+rawTok, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestUploadCapOrderAndAtomicity(t *testing.T) {
	gw, ts, fb := newTestGateway(t)

	// 1. 正常上传成功后，授权失效。
	tokOK := "upload-ok-tok"
	saveTestFileCap(t, gw, tokOK, "jiangning", "upload", "ok.txt", time.Now().Add(time.Minute), 1)
	if sc := doUploadReq(t, ts.URL, tokOK, "hello"); sc != http.StatusOK {
		t.Fatalf("expected 200 on first upload, got %d", sc)
	}
	if fb.files["ok.txt"] != "hello" {
		t.Fatalf("expected uploaded content 'hello', got %q", fb.files["ok.txt"])
	}
	// 已消费授权不能重复上传
	if sc := doUploadReq(t, ts.URL, tokOK, "again"); sc != http.StatusForbidden {
		t.Fatalf("expected 403 on reused upload cap, got %d", sc)
	}

	// 2. 节点并发已满，返回 429，授权仍然有效；释放后可正常上传。
	tokBusy := "upload-busy-tok"
	saveTestFileCap(t, gw, tokBusy, "jiangning", "upload", "busy.txt", time.Now().Add(time.Minute), 1)
	for i := 0; i < cap(gw.transferSem); i++ {
		gw.transferSem <- struct{}{}
	}
	if sc := doUploadReq(t, ts.URL, tokBusy, "data-busy"); sc != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when transferSem full, got %d", sc)
	}
	// 验证授权未被提前消费
	capEntry, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tokBusy), "upload")
	if err != nil {
		t.Fatalf("upload cap should still be valid after 429: %v", err)
	}
	if capEntry.UsedCount != 0 {
		t.Fatalf("expected used_count=0 after 429, got %d", capEntry.UsedCount)
	}
	// 释放并发名额后重新使用原链接上传成功
	for i := 0; i < cap(gw.transferSem); i++ {
		<-gw.transferSem
	}
	if sc := doUploadReq(t, ts.URL, tokBusy, "data-busy"); sc != http.StatusOK {
		t.Fatalf("expected 200 on retry after concurrency released, got %d", sc)
	}

	// 3. 两个请求同时使用同一授权，最多一个成功。
	tokRace := "upload-race-tok"
	saveTestFileCap(t, gw, tokRace, "jiangning", "upload", "race.txt", time.Now().Add(time.Minute), 1)
	var okCount, denyCount atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			sc := doUploadReq(t, ts.URL, tokRace, "race")
			switch sc {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusForbidden:
				denyCount.Add(1)
			default:
				t.Errorf("unexpected status code in race test: %d", sc)
			}
		}()
	}
	close(start)
	wg.Wait()
	if okCount.Load() != 1 || denyCount.Load() != 1 {
		t.Fatalf("expected exactly 1 ok and 1 forbidden in race, got ok=%d deny=%d", okCount.Load(), denyCount.Load())
	}

	// 4. 授权过期，不能上传。
	tokExp := "upload-exp-tok"
	saveTestFileCap(t, gw, tokExp, "jiangning", "upload", "exp.txt", time.Now().Add(-time.Minute), 1)
	if sc := doUploadReq(t, ts.URL, tokExp, "late"); sc != http.StatusForbidden {
		t.Fatalf("expected 403 for expired upload cap, got %d", sc)
	}

	// 5. 授权消费失败时，并发名额能够正常释放（包括计费节点）。
	if got := len(gw.transferSem); got != 0 {
		t.Fatalf("expected transferSem empty before leak check, got %d", got)
	}
	if got := len(gw.meteredSem); got != 0 {
		t.Fatalf("expected meteredSem empty before leak check, got %d", got)
	}
	// 用已消费的授权访问 + 用无效 token 访问，都不应泄漏并发名额
	if sc := doUploadReq(t, ts.URL, tokOK, "fail"); sc != http.StatusForbidden {
		t.Fatalf("expected 403 for consumed cap, got %d", sc)
	}
	tokRev := "upload-rev-tok"
	saveTestFileCap(t, gw, tokRev, "lte1", "upload", "rev.txt", time.Now().Add(time.Minute), 1)
	c, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tokRev), "upload")
	if err != nil {
		t.Fatal(err)
	}
	// 并发模拟：直接撤销后调用 handleUpload，再检查信号量归零
	if err := gw.store.RevokeMCPFileCap(context.Background(), c.ID); err != nil {
		t.Fatal(err)
	}
	if sc := doUploadReq(t, ts.URL, tokRev, "revoked"); sc != http.StatusForbidden {
		t.Fatalf("expected 403 for revoked cap, got %d", sc)
	}
	if got := len(gw.transferSem); got != 0 {
		t.Fatalf("transferSem leaked: %d", got)
	}
	if got := len(gw.meteredSem); got != 0 {
		t.Fatalf("meteredSem leaked: %d", got)
	}
}

func TestPreviewCapNotConsumedWhenConcurrencyFull(t *testing.T) {
	gw, ts, _ := newTestGateway(t)

	tokPv := "preview-busy-tok"
	saveTestFileCap(t, gw, tokPv, "jiangning", "preview", "index.html", time.Now().Add(time.Minute), 2)

	// 占满全局文件传输并发信号量
	for i := 0; i < cap(gw.transferSem); i++ {
		gw.transferSem <- struct{}{}
	}
	resp, err := http.Get(ts.URL + "/pv/" + tokPv)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when preview hits concurrency limit, got %d", resp.StatusCode)
	}
	capEntry, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tokPv), "preview")
	if err != nil {
		t.Fatalf("preview cap should remain valid after 429: %v", err)
	}
	if capEntry.UsedCount != 0 {
		t.Fatalf("expected preview used_count=0 after 429, got %d", capEntry.UsedCount)
	}

	// 释放后正常预览，次数只消耗 1
	for i := 0; i < cap(gw.transferSem); i++ {
		<-gw.transferSem
	}
	resp, err = http.Get(ts.URL + "/pv/" + tokPv)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on preview after release, got %d", resp.StatusCode)
	}
	capEntry, err = gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tokPv), "preview")
	if err != nil {
		t.Fatal(err)
	}
	if capEntry.UsedCount != 1 {
		t.Fatalf("expected preview used_count=1 after success, got %d", capEntry.UsedCount)
	}
}

func TestDownloadMaxUsesAndMaxBytesAtomicReservation(t *testing.T) {
	gw, ts, fb := newTestGateway(t)
	fb.files["big.txt"] = "0123456789abcdef" // 16 bytes

	// 1. max_uses 独立生效（设为 2，前两次 200，第三次 403）
	tokUses := "dl-uses-tok"
	err := gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tokUses),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "jiangning",
		WorkspaceID:  "totry_front",
		Operation:    "download",
		RelativePath: "big.txt",
		MaxSize:      1024,
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      2,
		MaxBytes:     2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		r, err := http.Get(ts.URL + "/dl/" + tokUses)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("download %d expected 200, got %d", i+1, r.StatusCode)
		}
	}
	r3, err := http.Get(ts.URL + "/dl/" + tokUses)
	if err != nil {
		t.Fatal(err)
	}
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusForbidden {
		t.Fatalf("download 3 expected 403 after max_uses=2 exhausted, got %d", r3.StatusCode)
	}

	// 2. 并发 ReserveMCPFileCapBytes 不能突破 max_bytes
	tokBytes := "dl-bytes-tok"
	err = gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tokBytes),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "jiangning",
		WorkspaceID:  "totry_front",
		Operation:    "download",
		RelativePath: "big.txt",
		MaxSize:      1024,
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      10,
		MaxBytes:     12,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tokBytes), "download")
	if err != nil {
		t.Fatal(err)
	}
	var okCnt, limitCnt atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if rerr := gw.store.ReserveMCPFileCapBytes(context.Background(), c.ID, 8); rerr == nil {
				okCnt.Add(1)
			} else {
				limitCnt.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if okCnt.Load() != 1 || limitCnt.Load() != 1 {
		t.Fatalf("expected exactly 1 reserve success and 1 rejection, got ok=%d limit=%d", okCnt.Load(), limitCnt.Load())
	}

	// 3. 释放未使用预占额度后，后续请求可正常使用
	if err := gw.store.ReleaseMCPFileCapBytes(context.Background(), c.ID, 8); err != nil {
		t.Fatal(err)
	}
	if err := gw.store.ReserveMCPFileCapBytes(context.Background(), c.ID, 12); err != nil {
		t.Fatalf("expected reserve 12 to succeed after release, got: %v", err)
	}
}

func TestDownloadHeadDoesNotReadFileAndQuotaBlocksBeforeRead(t *testing.T) {
	gw, ts, fb := newTestGateway(t)
	// 文件不存在时如果触发了读取，会返回 502；HEAD 不读文件，应直接 200 且 0 消耗
	delete(fb.files, "ghost.bin")
	tok := "dl-head-tok"
	err := gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tok),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "lte1",
		WorkspaceID:  "totry_front",
		Operation:    "download",
		RelativePath: "ghost.bin",
		MaxSize:      1024,
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      2,
		MaxBytes:     2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodHead, ts.URL+"/dl/"+tok, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD should return 200 without reading file, got %d", resp.StatusCode)
	}
	c, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tok), "download")
	if err != nil {
		t.Fatal(err)
	}
	if c.UsedCount != 0 || c.UsedBytes != 0 {
		t.Fatalf("HEAD must not consume use or bytes, got used_count=%d used_bytes=%d", c.UsedCount, c.UsedBytes)
	}

	// 4G 额度不足时，Range GET 必须直接返回 429 而不是读取文件（ghost.bin 不存在，若读取则会返回 502）
	rr, _ := http.NewRequest(http.MethodGet, ts.URL+"/dl/"+tok, nil)
	rr.Header.Set("Range", "bytes=0-99") // 100 > MeteredDailyBytes(12)
	rresp, err := http.DefaultClient.Do(rr)
	if err != nil {
		t.Fatal(err)
	}
	_ = rresp.Body.Close()
	if rresp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 before reading file when quota insufficient, got %d", rresp.StatusCode)
	}
	// 且使用次数应已退回，仍为 0
	c, err = gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tok), "download")
	if err != nil {
		t.Fatal(err)
	}
	if c.UsedCount != 0 {
		t.Fatalf("expected used_count released to 0 after quota rejection, got %d", c.UsedCount)
	}
}

func TestUploadPreflightFailuresDoNotConsumeCap(t *testing.T) {
	gw, ts, _ := newTestGateway(t)

	// 1. 超过大小限制（max_size=10），上传 20 字节 → 413，授权仍有效
	tokSize := "ul-size-tok"
	err := gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tokSize),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "jiangning",
		WorkspaceID:  "totry_front",
		Operation:    "upload",
		RelativePath: "small.txt",
		MaxSize:      10,
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sc := doUploadReq(t, ts.URL, tokSize, "01234567890123456789"); sc != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized upload, got %d", sc)
	}
	if sc := doUploadReq(t, ts.URL, tokSize, "short"); sc != http.StatusOK {
		t.Fatalf("expected upload cap still valid after 413, got %d", sc)
	}

	// 2. 4G 额度不足（MeteredDailyBytes=12），上传 20 字节 → 429，授权仍有效
	tokQuota := "ul-quota-tok"
	err = gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tokQuota),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "lte1",
		WorkspaceID:  "totry_front",
		Operation:    "upload",
		RelativePath: "lte.txt",
		MaxSize:      1024,
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sc := doUploadReq(t, ts.URL, tokQuota, "01234567890123456789"); sc != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for upload exceeding metered quota, got %d", sc)
	}
	c, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tokQuota), "upload")
	if err != nil || c.UsedCount != 0 {
		t.Fatalf("expected upload cap still valid (used_count=0) after 429, err=%v cap=%+v", err, c)
	}
	if sc := doUploadReq(t, ts.URL, tokQuota, "ok"); sc != http.StatusOK {
		t.Fatalf("expected retry within quota to succeed, got %d", sc)
	}
}

func TestTransferTimeoutScaling(t *testing.T) {
	if got := transferTimeout(1024); got != minTransferTimeout+time.Second {
		t.Fatalf("unexpected small transfer timeout: %v", got)
	}
	if got := transferTimeout(50 << 20); got <= 120*time.Second {
		t.Fatalf("expected 50 MiB transfer timeout > 120s, got %v", got)
	}
	if got := transferTimeout(1 << 30); got != maxTransferTimeout {
		t.Fatalf("expected huge transfer timeout clamped to %v, got %v", maxTransferTimeout, got)
	}
}

func TestCleanupExpiredOAuthRates(t *testing.T) {
	gw, _, _ := newTestGateway(t)
	now := time.Now()
	gw.mu.Lock()
	gw.oauthRates["old-ip"] = &oauthWindow{start: now.Add(-3 * time.Minute), count: 5}
	gw.oauthRates["active-ip"] = &oauthWindow{start: now.Add(-10 * time.Second), count: 2}
	gw.cleanupExpiredOAuthRates(now)
	_, hasOld := gw.oauthRates["old-ip"]
	_, hasActive := gw.oauthRates["active-ip"]
	gw.mu.Unlock()
	if hasOld {
		t.Fatal("expected expired oauthRate entry to be cleaned up")
	}
	if !hasActive {
		t.Fatal("expected active oauthRate entry to remain")
	}
}

type countingBackend struct {
	*fakeBackend
	calls atomic.Int32
}

func (c *countingBackend) WorkspaceCall(ctx context.Context, nodeID string, req protocol.WorkspaceRequest) (protocol.WorkspaceResponse, error) {
	c.calls.Add(1)
	return c.fakeBackend.WorkspaceCall(ctx, nodeID, req)
}

func TestDownloadGetPreReservesAndZeroWorkspaceCallsOnQuotaExceeded(t *testing.T) {
	gw, ts, fb := newTestGateway(t)
	cb := &countingBackend{fakeBackend: fb}
	gw.backend = cb
	fb.files["secret.txt"] = "0123456789" // 10 bytes

	// 普通 GET（无 Range），max_size=100 > MeteredDailyBytes(12)
	// 必须在调用 WorkspaceCall 之前直接返回 429，calls 必须为 0。
	tok := "dl-get-prereserve"
	if err := gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tok),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "lte1",
		WorkspaceID:  "totry_front",
		Operation:    "download",
		RelativePath: "secret.txt",
		MaxSize:      100,
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      3,
		MaxBytes:     1024,
	}); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(ts.URL + "/dl/" + tok)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on ordinary GET when conservative max_size exceeds quota, got %d", resp.StatusCode)
	}
	if cb.calls.Load() != 0 {
		t.Fatalf("expected 0 WorkspaceCall invocations when quota insufficient, got %d", cb.calls.Load())
	}
	// 使用次数与字节额度都应退回
	c, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tok), "download")
	if err != nil {
		t.Fatal(err)
	}
	if c.UsedCount != 0 || c.UsedBytes != 0 {
		t.Fatalf("expected cap fully released, got used_count=%d used_bytes=%d", c.UsedCount, c.UsedBytes)
	}
}

func TestDownloadRangeChargesFullW2HAndSeparateH2C(t *testing.T) {
	gw, ts, fb := newTestGateway(t)
	gw.opt.MeteredDailyBytes = 2 << 20
	gw.opt.MeteredMonthlyBytes = 10 << 20
	fullSize := 1 << 20 // 1 MiB
	rangeSize := 64 << 10
	fb.files["large.bin"] = strings.Repeat("A", fullSize)

	tok := "dl-range-leg"
	if err := gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tok),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "lte1",
		WorkspaceID:  "totry_front",
		Operation:    "download",
		RelativePath: "large.bin",
		MaxSize:      int64(fullSize),
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      3,
		MaxBytes:     int64(fullSize * 2),
	}); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/dl/"+tok, nil)
	req.Header.Set("Range", "bytes=0-65535")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", resp.StatusCode)
	}
	if len(body) != rangeSize {
		t.Fatalf("expected %d byte range body, got %d", rangeSize, len(body))
	}

	// HTTP 响应体发送完成与服务端 handler 收尾记录存在极短竞态窗口，轮询等待结算落盘。
	dayKey := time.Now().UTC().Format("2006-01-02")
	var mainUsed, w2h, h2c int64
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mainUsed, _ = gw.store.GetTransferBytes(context.Background(), "lte1", dayKey)
		w2h, _ = gw.store.GetTransferBytes(context.Background(), "lte1", dayKey+":w2h")
		h2c, _ = gw.store.GetTransferBytes(context.Background(), "lte1", dayKey+":h2c")
		if mainUsed == int64(fullSize) && w2h == int64(fullSize) && h2c == int64(rangeSize) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if mainUsed != int64(fullSize) || w2h != int64(fullSize) || h2c != int64(rangeSize) {
		t.Fatalf("expected main=%d w2h=%d h2c=%d, got main=%d w2h=%d h2c=%d",
			fullSize, fullSize, rangeSize, mainUsed, w2h, h2c)
	}

	var usedBytes int64
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tok), "download")
		if err != nil {
			t.Fatal(err)
		}
		usedBytes = c.UsedBytes
		if usedBytes == int64(rangeSize) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if usedBytes != int64(rangeSize) {
		t.Fatalf("expected client UsedBytes=%d, got %d", rangeSize, usedBytes)
	}
}

func TestDownloadMaxSizeEnforced(t *testing.T) {
	gw, ts, fb := newTestGateway(t)
	gw.opt.MeteredDailyBytes = 1024
	fb.files["oversized.bin"] = strings.Repeat("X", 50)

	tok := "dl-maxsize"
	if err := gw.store.SaveMCPFileCap(context.Background(), storage.MCPFileCapability{
		TokenHash:    storage.HashMCPToken(tok),
		ClientID:     "client-test",
		UserID:       "admin",
		NodeID:       "jiangning",
		WorkspaceID:  "totry_front",
		Operation:    "download",
		RelativePath: "oversized.bin",
		MaxSize:      20, // 实际文件 50 > 20
		ExpiresAt:    time.Now().Add(time.Minute),
		MaxUses:      2,
		MaxBytes:     1000,
	}); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(ts.URL + "/dl/" + tok)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 when file exceeds MaxSize, got %d", resp.StatusCode)
	}
	c, err := gw.store.GetMCPFileCap(context.Background(), storage.HashMCPToken(tok), "download")
	if err != nil {
		t.Fatal(err)
	}
	if c.UsedBytes != 0 {
		t.Fatalf("expected client UsedBytes released to 0 on MaxSize rejection, got %d", c.UsedBytes)
	}
}

func TestByteReservationSingleTransition(t *testing.T) {
	var calls int
	var r byteReservation
	r.reserve(100, func(reserved, actual int64) { calls++ })
	r.commit(40)
	r.commit(40)
	r.release()
	if calls != 1 {
		t.Fatalf("expected exactly 1 state transition callback, got %d", calls)
	}

	var calls2 int
	var r2 byteReservation
	r2.reserve(100, func(reserved, actual int64) { calls2++ })
	r2.release()
	r2.release()
	r2.commit(10)
	if calls2 != 1 {
		t.Fatalf("expected exactly 1 state transition callback for release path, got %d", calls2)
	}
}
