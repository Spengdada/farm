package hub

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
)

// sweepLoop 每分钟收一次尾：清扫超期 running、过期 blob、过期输出。
func (s *Server) sweepLoop(ctx context.Context) {
	tk := time.NewTicker(60 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			s.sweepOnce(ctx)
		}
	}
}

// sweepOnce 是幂等的，启动时也会先跑一遍。
func (s *Server) sweepOnce(ctx context.Context) {
	// 1) 执行超时后还挂 running 的，判 unknown。覆盖 hub 崩溃与 agent 静默失联。
	ids, err := s.store.SweepStaleRunning(ctx, 2*time.Minute)
	if err != nil {
		s.log.Warn("清扫超期任务失败", "err", err)
	} else if len(ids) > 0 {
		for _, id := range ids {
			s.dropOutput(id)
		}
		s.log.Warn("超期任务转 unknown", "jobs", ids)
	}

	// 2) 排队超时：从未派发的任务不能再无限期占着队列。
	ids, err = s.store.SweepQueued(ctx, s.config().QueuedTTL())
	if err != nil {
		s.log.Warn("清扫超期排队任务失败", "err", err)
	} else if len(ids) > 0 {
		for _, id := range ids {
			s.dropOutput(id)
		}
		s.log.Warn("排队超时转 failed", "jobs", ids)
	}

	// 3) 过期 blob：只清已经终态或根本不存在的任务，排队与运行中的一律留着。
	lim := s.config().Limits
	n, freed := s.blob.Sweep(time.Duration(lim.BlobKeepHours)*time.Hour, func(jobID string) bool {
		j, err := s.store.GetJob(ctx, jobID)
		if err != nil {
			return false
		}
		return !j.Status.Terminal()
	})
	if n > 0 {
		s.log.Info("清理过期 blob", "files", n, "freed_mb", freed>>20)
	}

	// 4) 输出目录：先按天清，再按总容量从旧到新清。
	s.sweepOutput(ctx)

	// 5) 生成过装机包、但一直没连上来的节点，超过 PendingTTL 就回收。
	s.sweepPending(ctx)

	// 6) 审计按保留天数分批清；每小时最多扫一次，避免每分钟全表扫。
	if days := s.config().Limits.AuditKeepDays; days > 0 {
		now := time.Now()
		if now.Unix()-s.lastAuditPrune.Load() >= 3600 {
			s.lastAuditPrune.Store(now.Unix())
			cutoff := now.AddDate(0, 0, -days)
			var total int64
			for i := 0; i < 10; i++ {
				n, err := s.store.PruneAudit(ctx, cutoff, 2000)
				if err != nil {
					s.log.Warn("清理过期审计失败", "err", err)
					break
				}
				total += n
				if n < 2000 {
					break
				}
			}
			if total > 0 {
				s.log.Info("清理过期审计", "rows", total, "keep_days", days)
			}
		}
	}
}

type outFile struct {
	path string
	size int64
	mod  time.Time
}

func (s *Server) sweepOutput(ctx context.Context) {
	dir := filepath.Join(s.config().StateDir, "output")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	lim := s.config().Limits
	var files []outFile
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		files = append(files, outFile{path: filepath.Join(dir, e.Name()), size: info.Size(), mod: info.ModTime()})
		total += info.Size()
	}
	if len(files) == 0 {
		return
	}

	// 只有终态任务的日志才可以删，运行中的日志还在写。
	removable := func(f outFile) bool {
		id := strings.TrimSuffix(filepath.Base(f.path), ".log")
		j, err := s.store.GetJob(ctx, id)
		if err != nil {
			return true // 任务记录都没了，日志留着没意义
		}
		return j.Status.Terminal()
	}

	cutoff := time.Now().AddDate(0, 0, -lim.OutputKeepDays)
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if !f.mod.Before(cutoff) {
			continue
		}
		if !removable(f) {
			continue
		}
		if err := os.Remove(f.path); err == nil {
			total -= f.size
		}
	}

	if max := lim.OutputMaxMB << 20; total > max {
		for _, f := range files {
			if total <= max {
				break
			}
			if !removable(f) {
				continue
			}
			if _, statErr := os.Stat(f.path); statErr != nil {
				continue // 上面已删
			}
			if err := os.Remove(f.path); err == nil {
				total -= f.size
			}
		}
	}
}

// freeDiskMB 返回指定路径所在分区剩余 MB。
func freeDiskMB(p string) (int64, error) {
	du, err := disk.Usage(p)
	if err != nil {
		return 0, err
	}
	return int64(du.Free >> 20), nil
}

// ensureDiskRoom 在写入前检查 hub 本地磁盘余量。
func (s *Server) ensureDiskRoom(p string) error {
	need := s.config().Limits.MinFreeDiskMB
	free, err := freeDiskMB(p)
	if err != nil {
		return nil // 拿不到就放行，别因为统计失败挡住正常业务
	}
	if free < need {
		return fmt.Errorf("hub 磁盘余量不足：剩 %d MB，要求至少 %d MB", free, need)
	}
	return nil
}
