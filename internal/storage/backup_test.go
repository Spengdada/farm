package storage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 启动要补一次备份：进程重启比一小时更频繁时，纯 ticker 会让备份永远不落。
func TestBackupLoop_BacksUpOnStart(t *testing.T) {
	st, _ := openTest(t)
	if _, err := st.CreateJob(context.Background(), JobRecord{
		JobID: "j1", TargetNode: "n1", Kind: "shell", Cmd: "echo hi",
	}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "backup")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { st.BackupLoop(ctx, dir, 7); close(done) }()

	waitForBackupCount(t, dir, 1)
	cancel()
	<-done

	// 备份内容是能打开的库，不是空文件
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".db") {
			name = e.Name()
		}
	}
	if name == "" {
		t.Fatal("没生成备份文件")
	}
	fi, err := os.Stat(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() == 0 {
		t.Fatal("备份文件是空的")
	}
}

// 一小时内已经备过就不重复备，别让频繁重启把备份目录刷满。
func TestBackupLoop_SkipsFreshBackup(t *testing.T) {
	st, _ := openTest(t)
	dir := filepath.Join(t.TempDir(), "backup")
	if _, err := st.Backup(context.Background(), dir, 7); err != nil {
		t.Fatalf("手动备份失败: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { st.BackupLoop(ctx, dir, 7); close(done) }()
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done

	if n := countBackups(t, dir); n != 1 {
		t.Fatalf("一小时内不该重复备份，实际 %d 份", n)
	}

	// 把备份改成两小时前，再启动一次就该补了
	entries, _ := os.ReadDir(dir)
	old := time.Now().Add(-2 * time.Hour)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".db") {
			_ = os.Chtimes(filepath.Join(dir, e.Name()), old, old)
		}
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { st.BackupLoop(ctx2, dir, 7); close(done2) }()
	waitForBackupCount(t, dir, 2)
	cancel2()
	<-done2
}

func countBackups(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".db") {
			n++
		}
	}
	return n
}

func waitForBackupCount(t *testing.T, dir string, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if countBackups(t, dir) >= want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("等不到 %d 份备份，实际 %d", want, countBackups(t, dir))
}
