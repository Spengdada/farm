package agent

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// 分片回调跑在 WS 读循环里。错误之后紧跟一个 EOF 是常态（hub 发完就收尾），
// 旧实现往只有 1 个缓冲位的 done 里再写一次，整条连接就此卡死。
func TestDeliverChunk_NoDeadlockAfterError(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "sink")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sink := &fileSink{tmp: f, done: make(chan error, 1)}

	doneCalling := make(chan struct{})
	go func() {
		deliverChunk(sink, protocol.FileChunk{JobID: "j1", Err: "hub 侧写盘失败"})
		deliverChunk(sink, protocol.FileChunk{JobID: "j1", EOF: true})
		deliverChunk(sink, protocol.FileChunk{JobID: "j1",
			Data: base64.StdEncoding.EncodeToString([]byte("late"))})
		close(doneCalling)
	}()

	select {
	case <-doneCalling:
	case <-time.After(2 * time.Second):
		t.Fatal("错误之后再来分片把读循环卡死了")
	}

	select {
	case err := <-sink.done:
		if err == nil || !strings.Contains(err.Error(), "写盘失败") {
			t.Fatalf("结论应保留第一个错误，实际 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("应该已经给出结论")
	}

	// 结论之后的数据不许再落盘
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 0 {
		t.Fatalf("出错之后不该再写数据，实际写了 %d 字节", fi.Size())
	}
}

// 分片比 JobSpec 先到时要进队列；队列必须有上限，否则断链会攒爆内存。
func TestOnFileChunk_QueueCapFailsJob(t *testing.T) {
	a := newTestAgent(t)
	defer pendingChunks.Delete("j9")

	chunk := protocol.FileChunk{JobID: "j9", Data: base64.StdEncoding.EncodeToString(make([]byte, 1024))}
	for i := 0; i < maxPendingChunks; i++ {
		a.onFileChunk(chunk)
	}
	q0, ok := pendingChunks.Load("j9")
	if !ok {
		t.Fatal("分片应进队列")
	}
	q := q0.(*chunkQueue)
	if q.err != "" {
		t.Fatalf("还没超限就报错了: %s", q.err)
	}

	// 再来一片：超限，应记过错并清空队列
	a.onFileChunk(chunk)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err == "" {
		t.Fatal("超限应记过错")
	}
	if len(q.items) != 0 || q.bytes != 0 {
		t.Fatalf("超限后应释放缓存，实际 %d 片 / %d 字节", len(q.items), q.bytes)
	}
	if !strings.Contains(q.err, "缓存超限") {
		t.Fatalf("过错内容不对: %s", q.err)
	}
}

// 超过 TTL 没人认领的队列要回收。
func TestSweepPendingChunks_DropsExpired(t *testing.T) {
	a := newTestAgent(t)
	defer pendingChunks.Delete("j8")
	pendingChunks.Store("j8", &chunkQueue{at: time.Now().Add(-2 * pendingQueueTTL)})
	a.sweepPendingChunks()
	if _, ok := pendingChunks.Load("j8"); ok {
		t.Fatal("过期队列应被回收")
	}
}
