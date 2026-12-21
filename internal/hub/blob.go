package hub

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// ErrBlobQuota 表示 hub 的文件中转区达到配额上限。
var ErrBlobQuota = errors.New("hub: 文件中转区已满，先清理过期 blob 再传")

// blobStore 是 CLI 与 agent 之间的文件中转站。
// 目录：<state_dir>/blobs，一次任务一个文件，文件名就是 job_id。
//
// hub 在兜底路径上代理文件数据：跨网直连受 NAT、防火墙和链路质量影响，由 hub 转发更稳定；
// 大文件由 CLI / agent 优先尝试直连，失败再回退到这里的 blob。
type blobStore struct {
	dir      string
	maxBytes int64

	mu   sync.Mutex
	out  map[string]*blobSink
	used int64 // 目录内字节总数，启动时扫一遍，之后增量维护
}

// blobSink 是 agent 上传中的文件句柄。先写 .part，EOF 时才 rename 成正式名，
// 中途断线不会留下半截文件被误用。
type blobSink struct {
	f    *os.File
	part string
	n    int64
}

func newBlobStore(dir string, maxMB int64) (*blobStore, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("blob: mkdir %s: %w", dir, err)
	}
	if maxMB <= 0 {
		maxMB = 4096
	}
	b := &blobStore{dir: dir, maxBytes: maxMB << 20, out: make(map[string]*blobSink)}
	b.used = dirSize(dir)
	return b, nil
}

// dirSize 递归统计目录字节数，用来恢复配额水位。
func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// Path 返回某任务 blob 的正式路径。
func (b *blobStore) Path(jobID string) string {
	return filepath.Join(b.dir, jobID)
}

// WriteOut 追加一片 agent 上传的数据。eof 为真时落定并关闭。返回累计字节数。
func (b *blobStore) WriteOut(jobID string, data []byte, eof bool) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	s, ok := b.out[jobID]
	if !ok {
		if eof {
			f, err := os.Create(b.Path(jobID))
			if err != nil {
				return 0, err
			}
			return 0, f.Close()
		}
		if b.used+int64(len(data)) > b.maxBytes {
			return 0, ErrBlobQuota
		}
		part := b.Path(jobID) + ".part"
		f, err := os.Create(part)
		if err != nil {
			return 0, err
		}
		s = &blobSink{f: f, part: part}
		b.out[jobID] = s
	}

	if len(data) > 0 {
		if b.used+int64(len(data)) > b.maxBytes {
			return s.n, ErrBlobQuota
		}
		n, err := s.f.Write(data)
		s.n += int64(n)
		b.used += int64(n)
		if err != nil {
			return s.n, err
		}
	}
	if eof {
		delete(b.out, jobID)
		if err := s.f.Close(); err != nil {
			return s.n, err
		}
		if err := os.Rename(s.part, b.Path(jobID)); err != nil {
			return s.n, err
		}
	}
	return s.n, nil
}

// AbortOut 丢掉半截上传。
func (b *blobStore) AbortOut(jobID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.out[jobID]; ok {
		_ = s.f.Close()
		_ = os.Remove(s.part)
		b.used -= s.n
		if b.used < 0 {
			b.used = 0
		}
		delete(b.out, jobID)
	}
}

// PutFrom 接收 CLI 推来的整份文件：先写 .part，成功后原子改名。
func (b *blobStore) PutFrom(jobID string, r io.Reader, maxBytes int64) (int64, error) {
	final := b.Path(jobID)
	part := final + ".part"
	f, err := os.Create(part)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(f, io.LimitReader(r, maxBytes))
	if err != nil {
		_ = f.Close()
		_ = os.Remove(part)
		return written, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(part)
		return written, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(part)
		return written, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	// 覆盖同一个 job 的旧 blob 时，旧字节先释放额度，但只有在新的这份成功落定后
	// 才真正改水位 —— 旧代码先减后判，配额一失败水位就永久偏低，等于白送额度。
	var oldSize int64
	if old, statErr := os.Stat(final); statErr == nil {
		oldSize = old.Size()
	}
	if b.used-oldSize+written > b.maxBytes {
		_ = os.Remove(part)
		return 0, ErrBlobQuota
	}
	if err := os.Rename(part, final); err != nil {
		_ = os.Remove(part)
		return written, err
	}
	b.used = b.used - oldSize + written
	return written, nil
}

// Size 返回已落定的 blob 大小。
func (b *blobStore) Size(jobID string) (int64, error) {
	fi, err := os.Stat(b.Path(jobID))
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// Remove 删掉 blob。
func (b *blobStore) Remove(jobID string) {
	b.AbortOut(jobID)
	final := b.Path(jobID)
	b.mu.Lock()
	if fi, err := os.Stat(final); err == nil {
		b.used -= fi.Size()
		if b.used < 0 {
			b.used = 0
		}
	}
	b.mu.Unlock()
	_ = os.Remove(final)
}

// Sweep 清理过期 blob。keep 返回 true 表示这个 job 还要留着（排队或运行中）。
func (b *blobStore) Sweep(olderThan time.Duration, keep func(jobID string) bool) (int, int64) {
	cutoff := time.Now().Add(-olderThan)
	b.mu.Lock()
	defer b.mu.Unlock()

	entries, err := os.ReadDir(b.dir)
	if err != nil {
		return 0, 0
	}
	var removed int
	var freed int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		jobID := strings.TrimSuffix(name, ".part")
		info, ierr := e.Info()
		if ierr != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if _, inFlight := b.out[jobID]; inFlight {
			continue
		}
		if keep != nil && keep(jobID) {
			continue
		}
		if err := os.Remove(filepath.Join(b.dir, name)); err == nil {
			removed++
			if !strings.HasSuffix(name, ".part") {
				freed += info.Size()
			}
		}
	}
	if removed > 0 {
		// 增量账本必须和磁盘对齐：删过文件就重算一次水位。
		// 只按「删掉多少」增减的话，.part 的字节会永远挂在头上，配额越用越假。
		b.used = dirSize(b.dir)
	}
	return removed, freed
}

// SendIn 把 blob 切片推给 agent。调用方保证 job 消息已经先发出——
// 同一个 WS 是有序的，所以 agent 一定先收到 JobSpec 再收到分片。
func (b *blobStore) SendIn(a *agentConn, jobID string) {
	f, err := os.Open(b.Path(jobID))
	if err != nil {
		b.pushErr(a, jobID, "hub 侧找不到该任务的源文件")
		return
	}
	defer f.Close()

	buf := make([]byte, protocol.FileChunkBytes)
	var seq int64
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			seq++
			c := protocol.FileChunk{
				JobID: jobID, Seq: seq, Dir: "in",
				Data: base64.StdEncoding.EncodeToString(buf[:n]),
			}
			env, eerr := protocol.NewEnvelope(protocol.TypeFileChunk, c)
			if eerr != nil {
				return
			}
			if perr := a.push(env); perr != nil {
				return
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			b.pushErr(a, jobID, rerr.Error())
			return
		}
	}
	tail := protocol.FileChunk{JobID: jobID, Seq: seq + 1, Dir: "in", EOF: true}
	if env, eerr := protocol.NewEnvelope(protocol.TypeFileChunk, tail); eerr == nil {
		_ = a.push(env)
	}
}

// pushErr 让 agent 的 runPut 立刻失败，而不是干等到超时。
func (b *blobStore) pushErr(a *agentConn, jobID, msg string) {
	c := protocol.FileChunk{JobID: jobID, Dir: "in", EOF: true, Err: msg}
	if env, err := protocol.NewEnvelope(protocol.TypeFileChunk, c); err == nil {
		_ = a.push(env)
	}
}
