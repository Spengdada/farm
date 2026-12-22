package hub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func newTestBlob(t *testing.T, maxMB int64) *blobStore {
	t.Helper()
	b, err := newBlobStore(filepath.Join(t.TempDir(), "blobs"), maxMB)
	if err != nil {
		t.Fatalf("建 blobStore 失败: %v", err)
	}
	return b
}

// 配额按真实字节算，写满之后再写必须报 ErrBlobQuota，且水位不能被写坏。
func TestBlobStore_WriteOutQuota(t *testing.T) {
	b := newTestBlob(t, 1) // 1 MB
	chunk := bytes.Repeat([]byte("x"), 256<<10)

	var n int64
	for i := 0; i < 4; i++ {
		got, err := b.WriteOut("j1", chunk, false)
		if err != nil {
			t.Fatalf("第 %d 片不该失败: %v", i, err)
		}
		n = got
	}
	if n != 1<<20 {
		t.Fatalf("累计应为 1 MiB，实际 %d", n)
	}
	if _, err := b.WriteOut("j1", chunk, false); !errors.Is(err, ErrBlobQuota) {
		t.Fatalf("超额应报 ErrBlobQuota，实际 %v", err)
	}
	// 半截上传必须能被丢掉，且额度回收干净
	b.AbortOut("j1")
	if b.used != 0 {
		t.Fatalf("AbortOut 后水位应归零，实际 %d", b.used)
	}
	if _, err := os.Stat(b.Path("j1")); !os.IsNotExist(err) {
		t.Fatal("AbortOut 不该留下正式文件")
	}
}

// 覆盖同一个 job 的 blob：配额判定失败时，旧文件的额度不能凭空消失。
func TestBlobStore_PutFromOverwriteKeepsAccounting(t *testing.T) {
	b := newTestBlob(t, 1)
	first := bytes.Repeat([]byte("a"), 600<<10)
	if _, err := b.PutFrom("j1", bytes.NewReader(first), maxBlobBytes, ""); err != nil {
		t.Fatalf("首次上传失败: %v", err)
	}
	if b.used != int64(len(first)) {
		t.Fatalf("水位应为 %d，实际 %d", len(first), b.used)
	}

	// 再来一份更大的：总量还是 1 MB 以内，允许
	second := bytes.Repeat([]byte("b"), 900<<10)
	if _, err := b.PutFrom("j1", bytes.NewReader(second), maxBlobBytes, ""); err != nil {
		t.Fatalf("覆盖上传失败: %v", err)
	}
	if b.used != int64(len(second)) {
		t.Fatalf("覆盖后水位应为 %d，实际 %d", len(second), b.used)
	}

	// 再塞一个别的任务把额度占满，然后覆盖 j1 失败，j1 的旧额度必须还在账上
	if _, err := b.PutFrom("j2", bytes.NewReader(bytes.Repeat([]byte("c"), 100<<10)), maxBlobBytes, ""); err != nil {
		t.Fatalf("j2 上传失败: %v", err)
	}
	before := b.used
	if _, err := b.PutFrom("j1", bytes.NewReader(bytes.Repeat([]byte("d"), 2<<20)), maxBlobBytes, ""); !errors.Is(err, ErrBlobQuota) {
		t.Fatalf("超额覆盖应报 ErrBlobQuota，实际 %v", err)
	}
	if b.used != before {
		t.Fatalf("失败的覆盖不该改水位: %d → %d", before, b.used)
	}
	// 旧 blob 还在，能被读回
	if _, err := b.Size("j1"); err != nil {
		t.Fatalf("旧 blob 应保留: %v", err)
	}
}

// Sweep 删掉过期 blob 之后，水位必须按磁盘重算，.part 的残留不能白占额度。
func TestBlobStore_SweepRecalculatesUsage(t *testing.T) {
	b := newTestBlob(t, 4)
	if _, err := b.PutFrom("old", bytes.NewReader(bytes.Repeat([]byte("a"), 100<<10)), maxBlobBytes, ""); err != nil {
		t.Fatal(err)
	}
	// 造一个没人认领的 .part，模拟上传中断
	part := b.Path("ghost") + ".part"
	if err := os.WriteFile(part, bytes.Repeat([]byte("b"), 50<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	// 把两个文件的 mtime 拨到过去
	past := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(b.Path("old"), past, past)
	_ = os.Chtimes(part, past, past)

	removed, freed := b.Sweep(time.Hour, nil)
	if removed != 2 {
		t.Fatalf("应清掉 2 个文件，实际 %d", removed)
	}
	if freed != 100<<10 {
		t.Fatalf("释放字节应只算正式文件，实际 %d", freed)
	}
	if b.used != 0 {
		t.Fatalf("清扫后水位应归零，实际 %d", b.used)
	}
}

// keep 回调为真的 blob 不许被清掉（排队/运行中的任务还要用）。
func TestBlobStore_SweepKeepsInFlight(t *testing.T) {
	b := newTestBlob(t, 4)
	if _, err := b.PutFrom("keep", bytes.NewReader([]byte("a")), maxBlobBytes, ""); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(b.Path("keep"), past, past)

	removed, _ := b.Sweep(time.Hour, func(jobID string) bool { return jobID == "keep" })
	if removed != 0 {
		t.Fatalf("受保护的文件被删了: %d", removed)
	}
	if _, err := b.Size("keep"); err != nil {
		t.Fatalf("文件应还在: %v", err)
	}
}

// 超过上限 1 字节必须明确失败，不能把截断后的内容当成功提交，也不留临时文件。
func TestBlobStore_PutFromOversizeFailsCleanly(t *testing.T) {
	b := newTestBlob(t, 4)
	over := bytes.Repeat([]byte("a"), 101)
	if _, err := b.PutFrom("big", bytes.NewReader(over), 100, ""); !errors.Is(err, ErrBlobTooLarge) {
		t.Fatalf("超 1 字节应报 ErrBlobTooLarge，实际 %v", err)
	}
	if _, err := os.Stat(b.Path("big")); !os.IsNotExist(err) {
		t.Fatal("超限失败不应留下正式文件")
	}
	if ents, _ := os.ReadDir(b.dir); len(ents) != 0 {
		t.Fatalf("超限失败应清理临时文件，残留 %d 个", len(ents))
	}
	if b.used != 0 {
		t.Fatalf("失败后水位应为 0，实际 %d", b.used)
	}

	// 恰好等于上限：成功，且声明摘要一致
	exact := bytes.Repeat([]byte("b"), 100)
	n, err := b.PutFrom("ok", bytes.NewReader(exact), 100, sha256Hex(exact))
	if err != nil || n != 100 {
		t.Fatalf("恰好等于上限应成功: n=%d err=%v", n, err)
	}
	// 大量超限
	if _, err := b.PutFrom("huge", bytes.NewReader(bytes.Repeat([]byte("c"), 5000)), 100, ""); !errors.Is(err, ErrBlobTooLarge) {
		t.Fatalf("大量超限应报 ErrBlobTooLarge，实际 %v", err)
	}
}

// 声明摘要不符必须拒绝提交，且不能破坏已有文件。
func TestBlobStore_PutFromDigestMismatch(t *testing.T) {
	b := newTestBlob(t, 4)
	good := []byte("hello world")
	if _, err := b.PutFrom("j1", bytes.NewReader(good), maxBlobBytes, sha256Hex(good)); err != nil {
		t.Fatalf("正确摘要应成功: %v", err)
	}
	bad := []byte("tampered")
	if _, err := b.PutFrom("j2", bytes.NewReader(bad), maxBlobBytes, sha256Hex(good)); !errors.Is(err, ErrBlobDigest) {
		t.Fatalf("摘要不符应报 ErrBlobDigest，实际 %v", err)
	}
	if _, err := os.Stat(b.Path("j2")); !os.IsNotExist(err) {
		t.Fatal("摘要不符不应留下正式文件")
	}
	if b.used != int64(len(good)) {
		t.Fatalf("水位不应变化: %d", b.used)
	}
}

// 并发上传同一个 job：各自写独立临时文件，最终文件必须是某一份完整内容，账实一致。
func TestBlobStore_PutFromConcurrentSameJob(t *testing.T) {
	b := newTestBlob(t, 4)
	p1 := bytes.Repeat([]byte("1"), 64<<10)
	p2 := bytes.Repeat([]byte("2"), 64<<10)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, p := range [][]byte{p1, p2} {
		wg.Add(1)
		go func(i int, p []byte) {
			defer wg.Done()
			_, errs[i] = b.PutFrom("same", bytes.NewReader(p), maxBlobBytes, sha256Hex(p))
		}(i, p)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发上传 %d 失败: %v", i, err)
		}
	}
	got, err := os.ReadFile(b.Path("same"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, p1) && !bytes.Equal(got, p2) {
		t.Fatalf("最终文件内容不完整（长度 %d）", len(got))
	}
	if b.used != int64(len(got)) {
		t.Fatalf("水位 %d 与实际文件 %d 不一致", b.used, len(got))
	}
	if ents, _ := os.ReadDir(b.dir); len(ents) != 1 {
		t.Fatalf("不应残留临时文件，实际 %d 个文件", len(ents))
	}
}
