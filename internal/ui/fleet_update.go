package ui

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/spengdada/farm/internal/cli"
)

// fleetUpdateStatus 是面板上「更新舰队」的可见状态。
// 只存内存：面板重启就清零，但磁盘上的升级锁会阻止重复开跑。
type fleetUpdateStatus struct {
	Running  bool               `json:"running"`
	Target   string             `json:"target"`
	Total    int                `json:"total"`
	Done     int                `json:"done"`
	Current  string             `json:"current,omitempty"`
	Started  string             `json:"started_at,omitempty"`
	Finished string             `json:"finished_at,omitempty"`
	Results  []cli.UpdateResult `json:"results"`
	Error    string             `json:"error,omitempty"`
}

type fleetUpdate struct {
	mu     sync.Mutex
	status fleetUpdateStatus
}

func newFleetUpdate() *fleetUpdate {
	return &fleetUpdate{status: fleetUpdateStatus{Results: []cli.UpdateResult{}}}
}

func (f *fleetUpdate) snapshot() fleetUpdateStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.status
	st.Results = append([]cli.UpdateResult{}, f.status.Results...)
	return st
}

// begin 抢到执行权才返回 true；同时只允许一个舰队更新。
func (f *fleetUpdate) begin(target string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status.Running {
		return false
	}
	f.status = fleetUpdateStatus{
		Running: true,
		Target:  target,
		Started: time.Now().Format(time.RFC3339),
		Results: []cli.UpdateResult{},
	}
	return true
}

func (f *fleetUpdate) apply(ev cli.UpdateEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch ev.Phase {
	case "start":
		f.status.Current = ev.Node
		if ev.Total > 0 {
			f.status.Total = ev.Total
		}
	case "done", "failed":
		f.status.Done++
		f.status.Current = ""
		f.status.Results = append(f.status.Results, cli.UpdateResult{
			Node: ev.Node, From: ev.From, To: ev.To, Status: ev.Status,
			Error: ev.Error, Seconds: ev.Seconds,
		})
	}
}

func (f *fleetUpdate) finish(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Running = false
	f.status.Current = ""
	f.status.Finished = time.Now().Format(time.RFC3339)
	if err != nil {
		f.status.Error = err.Error()
	}
}

func (s *server) handleFleetUpdateGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.fleet.snapshot())
}

// handleFleetUpdateStart 起一个后台滚动升级：逐台排水、换二进制、回连验证。
// 请求线程不等它跑完——12 台要十几分钟，进度靠 GET 轮询。
func (s *server) handleFleetUpdateStart(w http.ResponseWriter, r *http.Request) {
	if Version == "" || Version == "dev" {
		writeErr(w, http.StatusBadRequest, "当前二进制没有版本号，不能作为升级目标")
		return
	}
	win, linux, err := cli.UpdateBinaries()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !s.fleet.begin(Version) {
		writeErr(w, http.StatusConflict, "已经有一个舰队更新在跑")
		return
	}
	go s.runFleetUpdate(win, linux)
	writeJSON(w, http.StatusAccepted, s.fleet.snapshot())
}

func (s *server) runFleetUpdate(win, linux string) {
	_, err := cli.RunFleetUpdate(context.Background(), s.cli(), cli.UpdateOptions{
		ConfigPath: s.cfgPath,
		Target:     Version,
		WinBin:     win,
		LinuxBin:   linux,
		Max:        1,
		DrainWait:  3 * time.Minute,
		UpdateWait: 90 * time.Second,
		All:        true,
	}, s.fleet.apply)
	if err != nil {
		log.Printf("舰队更新中断: %v", err)
	}
	s.fleet.finish(err)
}
