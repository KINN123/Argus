package api

import (
	"context"
	"net/http"
	"time"

	"github.com/ucm-system/testplane/server/internal/runnerpod"
	"github.com/ucm-system/testplane/server/internal/store"
)

// RunnerPodProvider 是「runner 对应 Pod 快照」的出口（实现：*runnerpod.Observer，main.go 接线；
// 视图 07 §5.2 `GET /tasks/{id}/runners/{seq}/pod`，#178）。
//
// 为什么是接口而不是直接 import runnerpod：与 ObserveProvider / VolcanoProvider 同款——
// api 进程可能没接 K8s（单 API 副本 / 测试），nil 即「永远 disabled」，不影响主流程。
type RunnerPodProvider interface {
	SnapshotOf(ctx context.Context, taskID string, attemptNo, seq int) runnerpod.Snapshot
}

// handleTaskRunnerPod 是 GET /api/v1/tasks/{task_id}/runners/{seq}/pod（缺省最新 attempt）。
func (s *Server) handleTaskRunnerPod(w http.ResponseWriter, r *http.Request) {
	s.serveRunnerPod(w, r, s.runnerFromURL(w, r))
}

// handleAttemptRunnerPod 是 GET /api/v1/tasks/{task_id}/attempts/{attempt_no}/runners/{seq}/pod。
func (s *Server) handleAttemptRunnerPod(w http.ResponseWriter, r *http.Request) {
	s.serveRunnerPod(w, r, s.runnerFromURL(w, r))
}

// runnerFromURL 解析执行记录；失败时已写错误响应，返回 nil。
func (s *Server) runnerFromURL(w http.ResponseWriter, r *http.Request) *store.RunnerRun {
	_, rr, err := s.runnerKeyFromURL(r)
	if err != nil {
		s.failErr(w, r, err)
		return nil
	}
	return rr
}

// serveRunnerPod 返回 Pod 快照。观测不可用是**数据**（available=false），不是错误（§6 红线）：
// 只有 Task / runner 不存在才 404（runnerFromURL 已处理）。
func (s *Server) serveRunnerPod(w http.ResponseWriter, r *http.Request, rr *store.RunnerRun) {
	if rr == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if s.runnerPods == nil {
		writeJSON(w, http.StatusOK, runnerpod.Disabled())
		return
	}
	writeJSON(w, http.StatusOK, s.runnerPods.SnapshotOf(ctx, rr.TaskID, rr.AttemptNo, rr.Seq))
}
