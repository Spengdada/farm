package hub

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
	if _, err := b.PutFrom("j1", bytes.NewReader(first), maxBlobBytes); err != nil {
		t.Fatalf("首次上传失败: %v", err)
	}
	if b.used != int64(len(first)) {
		t.Fatalf("水位应为 %d，实际 %d", len(first), b.used)
	}

	// 再来一份更大的：总量还是 1 MB 以内，允许
	second := bytes.Repeat([]byte("b"), 900<<10)
	if _, err := b.PutFrom("j1", bytes.NewReader(second), maxBlobBytes); err != nil {
		t.Fatalf("覆盖上传失败: %v", err)
	}
	if b.used != int64(len(second)) {
		t.Fatalf("覆盖后水位应为 %d，实际 %d", len(second), b.used)
	}

	// 再塞一个别的任务把额度占满，然后覆盖 j1 失败，j1 的旧额度必须还在账上
	if _, err := b.PutFrom("j2", bytes.NewReader(bytes.Repeat([]byte("c"), 100<<10)), maxBlobBytes); err != nil {
		t.Fatalf("j2 上传失败: %v", err)
	}
	before := b.used
	if _, err := b.PutFrom("j1", bytes.NewReader(bytes.Repeat([]byte("d"), 2<<20)), maxBlobBytes); !errors.Is(err, ErrBlobQuota) {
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
	if _, err := b.PutFrom("old", bytes.NewReader(bytes.Repeat([]byte("a"), 100<<10)), maxBlobBytes); err != nil {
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
	if _, err := b.PutFrom("keep", bytes.NewReader([]byte("a")), maxBlobBytes); err != nil {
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
