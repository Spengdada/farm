package hub

import (
	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

// jobView 把内部记录转成对外视图。
// 必须转换而不是直接返回：storage.JobRecord 没有 json tag，直接序列化出来的
// 是 Go 字段名，CLI 一侧按 snake_case 解析会全部读成零值。
func jobView(j storage.JobRecord) protocol.JobView {
	return protocol.JobView{
		JobID:      j.JobID,
		BatchID:    j.BatchID,
		TargetNode: j.TargetNode,
		Pool:       j.Pool,
		Kind:       j.Kind,
		Cmd:        Redact(j.Cmd),
		Status:     j.Status,
		Attempt:    j.Attempt,
		ExitCode:   j.ExitCode,
		TermReason: j.TermReason,
		Cwd:        j.Cwd,
		TimeoutSec: j.TimeoutSec,
		Priority:   j.Priority,
		Summary:    Redact(j.Summary),
		LogPath:    j.LogPath,
		CreatedAt:  j.CreatedAt,
		UpdatedAt:  j.UpdatedAt,
		FinishedAt: j.FinishedAt,
	}
}

func jobViews(js []storage.JobRecord) []protocol.JobView {
	out := make([]protocol.JobView, 0, len(js))
	for _, j := range js {
		out = append(out, jobView(j))
	}
	return out
}
