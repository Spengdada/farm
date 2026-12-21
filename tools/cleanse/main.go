// farm-cleanse 是一次性离线清洗工具：把历史任务输出、SQLite output_summary
// 和 state/backup 里的历史备份统一脱敏。
//
// 默认 dry-run，只报告不改；--apply 才写；--verify 只检查并以退出码表示结果。
// 它不打印任何明文，只输出位置、job_id、node_id 和命中类别。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	_ "modernc.org/sqlite"

	"github.com/spengdada/farm/internal/redact"
)

type finding struct {
	Location string `json:"location"`
	JobID    string `json:"job_id,omitempty"`
	NodeID   string `json:"node_id,omitempty"`
	Rule     string `json:"rule,omitempty"`
}

type result struct {
	FilesScanned      int       `json:"files_scanned"`
	FilesChanged      int       `json:"files_changed"`
	RowsScanned       int       `json:"rows_scanned"`
	RowsChanged       int       `json:"rows_changed"`
	BackupsScanned    int       `json:"backups_scanned"`
	BackupsChanged    int       `json:"backups_changed"`
	BackupRowsScanned int       `json:"backup_rows_scanned"`
	BackupRowsChanged int       `json:"backup_rows_changed"`
	Findings          []finding `json:"findings,omitempty"`
	Applied           bool      `json:"applied"`
	VerifiedClean     bool      `json:"verified_clean"`
	ScannedAt         time.Time `json:"scanned_at"`
}

func main() {
	state := flag.String("state", "", "farm state 目录（含 output/、farm.db、backup/）")
	apply := flag.Bool("apply", false, "真正写回；默认只扫描")
	verify := flag.Bool("verify", false, "只检查，发现残留返回退出码 2")
	report := flag.String("report-json", "", "泄漏清单输出路径（不含明文）")
	flag.Parse()

	if *state == "" {
		fmt.Fprintln(os.Stderr, "用法：farm-cleanse --state <dir> [--apply|--verify] [--report-json <file>]")
		os.Exit(2)
	}
	if *apply && *verify {
		fmt.Fprintln(os.Stderr, "--apply 与 --verify 不能同时使用")
		os.Exit(2)
	}

	res, err := run(*state, *apply, *verify)
	if err != nil {
		fmt.Fprintln(os.Stderr, "清洗失败: "+err.Error())
		os.Exit(1)
	}
	res.ScannedAt = time.Now()
	res.Applied = *apply
	res.VerifiedClean = *apply || len(res.Findings) == 0

	if *report != "" {
		if err := writeReport(*report, res); err != nil {
			fmt.Fprintln(os.Stderr, "写报告失败: "+err.Error())
			os.Exit(1)
		}
	}

	fmt.Printf("输出日志：扫描 %d，变化 %d\n", res.FilesScanned, res.FilesChanged)
	fmt.Printf("任务摘要（主库）：扫描 %d，变化 %d\n", res.RowsScanned, res.RowsChanged)
	fmt.Printf("历史备份：文件 %d（变化 %d），行 %d（变化 %d）\n",
		res.BackupsScanned, res.BackupsChanged, res.BackupRowsScanned, res.BackupRowsChanged)
	if *apply {
		if len(res.Findings) > 0 {
			fmt.Printf("本次清理命中：%d 处（已写回，明细见报告）\n", len(res.Findings))
		} else {
			fmt.Println("没有需要清理的内容")
		}
	} else if len(res.Findings) > 0 {
		fmt.Printf("仍可识别敏感内容：%d 处（明细见报告，不打印明文）\n", len(res.Findings))
	} else {
		fmt.Println("未发现可识别的敏感内容")
	}
	if *verify && len(res.Findings) > 0 {
		os.Exit(2)
	}
}

func run(state string, apply, verify bool) (*result, error) {
	info, err := os.Stat(state)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("state 目录不存在: %s", state)
	}
	res := &result{}

	logs, err := filepath.Glob(filepath.Join(state, "output", "*.log"))
	if err != nil {
		return nil, err
	}
	sort.Strings(logs)
	for _, path := range logs {
		changed, findings, err := cleanFile(path, apply)
		if err != nil {
			return nil, err
		}
		res.FilesScanned++
		if changed {
			res.FilesChanged++
		}
		res.Findings = append(res.Findings, findings...)
	}

	dbPath := filepath.Join(state, "farm.db")
	if _, err := os.Stat(dbPath); err == nil {
		scanned, changed, findings, err := cleanDB(dbPath, apply)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dbPath, err)
		}
		res.RowsScanned += scanned
		res.RowsChanged += changed
		res.Findings = append(res.Findings, findings...)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	backups, err := filepath.Glob(filepath.Join(state, "backup", "farm-*.db"))
	if err != nil {
		return nil, err
	}
	sort.Strings(backups)
	for _, path := range backups {
		scanned, changed, findings, err := cleanDB(path, apply)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		res.BackupsScanned++
		res.BackupRowsScanned += scanned
		res.BackupRowsChanged += changed
		if changed > 0 {
			res.BackupsChanged++
		}
		res.Findings = append(res.Findings, findings...)
	}

	return res, nil
}

func cleanFile(path string, apply bool) (bool, []finding, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, nil, err
	}
	cleaned := redact.Text(string(raw))
	changed := cleaned != string(raw)
	var findings []finding
	if redact.Contains(string(raw)) {
		findings = append(findings, finding{Location: path, Rule: "sensitive"})
	}
	if !apply || !changed {
		return changed, findings, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false, nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cleanse-*")
	if err != nil {
		return false, nil, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(cleaned); err != nil {
		tmp.Close()
		return false, nil, err
	}
	if err := tmp.Close(); err != nil {
		return false, nil, err
	}
	if err := os.Chmod(tmpName, fi.Mode().Perm()); err != nil {
		return false, nil, err
	}
	if err := os.Chtimes(tmpName, fi.ModTime(), fi.ModTime()); err != nil {
		return false, nil, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return false, nil, err
	}
	return true, findings, nil
}

func cleanDB(path string, apply bool) (scanned, changed int, findings []finding, err error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return 0, 0, nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, 0, nil, err
	}
	defer conn.Close()

	if apply {
		if _, err := conn.ExecContext(ctx, `PRAGMA secure_delete=ON`); err != nil {
			return 0, 0, nil, err
		}
		if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
			return 0, 0, nil, fmt.Errorf("拿不到写锁（hub 还在跑？先停 farm-hub）: %w", err)
		}
		defer func() {
			if err != nil {
				_, _ = conn.ExecContext(ctx, `ROLLBACK`)
			}
		}()
	}

	rows, err := conn.QueryContext(ctx, `SELECT job_id, COALESCE(target_node,''), COALESCE(output_summary,'') FROM jobs`)
	if err != nil {
		return 0, 0, nil, err
	}
	type row struct {
		id, node, summary string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.node, &r.summary); err != nil {
			rows.Close()
			return 0, 0, nil, err
		}
		all = append(all, r)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, nil, err
	}
	if err := rows.Err(); err != nil {
		return 0, 0, nil, err
	}

	for _, r := range all {
		scanned++
		if redact.Contains(r.summary) {
			findings = append(findings, finding{Location: path, JobID: r.id, NodeID: r.node, Rule: "output_summary"})
		}
		cleaned := redact.Text(r.summary)
		if cleaned == r.summary {
			continue
		}
		changed++
		if apply {
			if _, err := conn.ExecContext(ctx, `UPDATE jobs SET output_summary=? WHERE job_id=?`, cleaned, r.id); err != nil {
				return scanned, changed, nil, err
			}
		}
	}

	if apply {
		if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
			return scanned, changed, nil, err
		}
		if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
			return scanned, changed, nil, err
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return scanned, changed, nil, err
		}
	}
	return scanned, changed, nil, nil
}

func writeReport(path string, res *result) error {
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}
