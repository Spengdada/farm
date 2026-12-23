package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
