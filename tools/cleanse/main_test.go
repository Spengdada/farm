package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/spengdada/farm/internal/storage"
)

func TestCleanFileApplyAndVerify(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(outDir, "j1.log")
	in := "Authorization: Bearer deadbeefcafebabe\npassword=hunter2\n"
	if err := os.WriteFile(path, []byte(in), 0o640); err != nil {
		t.Fatal(err)
	}

	res, err := run(dir, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesScanned != 1 || res.FilesChanged != 1 || len(res.Findings) != 1 {
		t.Fatalf("dry-run 结果不对: %+v", res)
	}
	if body, _ := os.ReadFile(path); string(body) != in {
		t.Fatal("dry-run 不该改文件")
	}

	res, err = run(dir, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesChanged != 1 {
		t.Fatalf("apply 应改 1 个文件: %+v", res)
	}
	body, _ := os.ReadFile(path)
	if strings.Contains(string(body), "deadbeefcafebabe") || strings.Contains(string(body), "hunter2") {
		t.Fatalf("文件仍泄漏: %s", body)
	}

	res, err = run(dir, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 {
		t.Fatalf("清洗后 verify 不该有发现: %+v", res.Findings)
	}
}

func TestCleanDBApplyBackupAndVerify(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "farm.db")
	st, err := storage.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j1", TargetNode: "n1", Kind: "shell", Cmd: "echo hi", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}
	secret := "password=hunter2"
	if _, err := st.DB().Exec(`UPDATE jobs SET output_summary=? WHERE job_id='j1'`, secret); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(dir, "backup")
	if _, err := st.Backup(ctx, backupDir, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := run(dir, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowsScanned == 0 || res.RowsChanged == 0 || res.BackupsScanned != 1 || res.BackupsChanged != 1 {
		t.Fatalf("清洗计数不对: %+v", res)
	}

	for _, path := range []string{dbPath, filepath.Join(backupDir, "farm-20260101-000000.db")} {
		matches, _ := filepath.Glob(path)
		if len(matches) == 0 {
			matches, _ = filepath.Glob(filepath.Join(backupDir, "farm-*.db"))
		}
		if len(matches) == 0 {
			t.Fatalf("找不到库文件 %s", path)
		}
		db, err := sql.Open("sqlite", matches[0])
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if err := db.QueryRow(`SELECT output_summary FROM jobs WHERE job_id='j1'`).Scan(&got); err != nil {
			db.Close()
			t.Fatal(err)
		}
		db.Close()
		if strings.Contains(got, "hunter2") {
			t.Fatalf("%s 仍泄漏: %s", matches[0], got)
		}
	}

	res, err = run(dir, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 {
		t.Fatalf("清洗后 verify 不该有发现: %+v", res.Findings)
	}
}
