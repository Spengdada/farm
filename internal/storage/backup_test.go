package storage

import (
	"context"
	"database/sql"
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

	// 等到备份真正落盘完成且能打开读到预期数据，再取消 ctx；
	// 不能只看到文件名就 cancel，否则会打断正在进行的 VACUUM INTO 留下空文件。
	backupPath := waitForValidBackup(t, dir, 1, "j1")
	cancel()
	<-done

	fi, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() == 0 {
		t.Fatal("备份文件是空的")
	}
	assertBackupHasJob(t, backupPath, "j1")
}

// 一小时内已经备过就不重复备，别让频繁重启把备份目录刷满。
func TestBackupLoop_SkipsFreshBackup(t *testing.T) {
	st, _ := openTest(t)
	if _, err := st.CreateJob(context.Background(), JobRecord{
		JobID: "j-fresh", TargetNode: "n1", Kind: "shell", Cmd: "echo ok",
	}); err != nil {
		t.Fatal(err)
	}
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
	backupPath := waitForValidBackup(t, dir, 2, "j-fresh")
	cancel2()
	<-done2
	assertBackupHasJob(t, backupPath, "j-fresh")
}

func backupFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".db") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func countBackups(t *testing.T, dir string) int {
	t.Helper()
	return len(backupFiles(t, dir))
}

func backupContainsJob(path, jobID string) bool {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return false
	}
	defer db.Close()
	if jobID == "" {
		var n int
		return db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type='table' LIMIT 1`).Scan(&n) == nil
	}
	var got string
	return db.QueryRow(`SELECT job_id FROM jobs WHERE job_id=?`, jobID).Scan(&got) == nil && got == jobID
}

func assertBackupHasJob(t *testing.T, path, jobID string) {
	t.Helper()
	if !backupContainsJob(path, jobID) {
		t.Fatalf("备份数据库 %s 无法打开或缺少预期任务 %s", path, jobID)
	}
}

func waitForValidBackup(t *testing.T, dir string, want int, wantJobID string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		files := backupFiles(t, dir)
		if len(files) >= want {
			// 找到最新写入且非空并能查出预期数据的备份文件
			var latest string
			var latestMod time.Time
			for _, f := range files {
				fi, err := os.Stat(f)
				if err != nil || fi.Size() == 0 {
					continue
				}
				if latest == "" || fi.ModTime().After(latestMod) {
					latest = f
					latestMod = fi.ModTime()
				}
			}
			if latest != "" && backupContainsJob(latest, wantJobID) {
				return latest
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("在超时前未等到 %d 份有效备份（含任务 %s），实际文件数 %d", want, wantJobID, countBackups(t, dir))
	return ""
}
