package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// RunnerSkipper 是编排层「手动跳过一个 runner」的出口（实现：*orchestrator.Scheduler，main.go 接线；
// D-84，视图 07 §5.2 `POST /tasks/{id}/runners/{seq}/skip`）。
// 未接线（单 API 副本 / 测试）时 503 EXECUTOR_UNAVAILABLE——与 CleanReplayer 同款降级。
type RunnerSkipper interface {
	SkipRunner(ctx context.Context, k domain.RunnerKey, actor string) (*store.SkipResult, error)
}

// handleSkipTaskRunner 是 POST /api/v1/tasks/{task_id}/runners/{seq}/skip（缺省最新 attempt）。
//
// 语义（D-84）：pending|queued|preparing|running → skipped(manual_skip)，Task 继续推进；
// 已是 skipped → 200 幂等；其他终态 / Task 终态 → 409；role=clean → 409 clean_not_skippable。
// 审计 runner.skip（actor / task / attempt / seq）。
func (s *Server) handleSkipTaskRunner(w http.ResponseWriter, r *http.Request) {
	s.serveSkipRunner(w, r, s.runnerFromURL(w, r))
}

// handleSkipAttemptRunner 是 POST /api/v1/tasks/{task_id}/attempts/{attempt_no}/runners/{seq}/skip。
func (s *Server) handleSkipAttemptRunner(w http.ResponseWriter, r *http.Request) {
	s.serveSkipRunner(w, r, s.runnerFromURL(w, r))
}

func (s *Server) serveSkipRunner(w http.ResponseWriter, r *http.Request, rr *store.RunnerRun) {
	if rr == nil {
		return
	}
	if s.skipper == nil {
		fail(w, r, http.StatusServiceUnavailable, domain.CodeExecutorUnavailable,
			"编排层未接线，无法跳过 runner", map[string]any{"task_id": rr.TaskID, "seq": rr.Seq}, false)
		return
	}
	actor := Actor(r.Context())
	res, err := s.skipper.SkipRunner(r.Context(), rr.Key(), actor)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrCleanNotSkippable):
			fail(w, r, http.StatusConflict, domain.CodeConflict,
				"clean 是收口动作，不能跳过",
				map[string]any{"task_id": rr.TaskID, "attempt_no": rr.AttemptNo, "seq": rr.Seq,
					"reason": "clean_not_skippable", "role": rr.Role}, false)
		case errors.Is(err, domain.ErrConflict):
			// 已是其他终态 / Task 已终态：按 07 §8 语义给 409（不是 500）
			fail(w, r, http.StatusConflict, domain.CodeConflict,
				"runner 或 Task 已终态，不能跳过",
				map[string]any{"task_id": rr.TaskID, "attempt_no": rr.AttemptNo, "seq": rr.Seq,
					"status": rr.Status}, false)
		default:
			s.failErr(w, r, err)
		}
		return
	}
	if res.Applied {
		entry := s.auditEntry(r, "runner.skip", "task", rr.TaskID, map[string]any{
			"attempt_no": rr.AttemptNo, "seq": rr.Seq, "runner": rr.RunnerName, "prev_status": rr.Status,
		})
		_ = s.st.AppendAudit(r.Context(), entry)
	}
	body := map[string]any{
		"task_id": rr.TaskID, "attempt_no": rr.AttemptNo, "seq": rr.Seq,
		"status": string(domain.RunnerSkipped), "reason": domain.SkipManual,
		"applied": res.Applied,
	}
	// 202 = 本次落库；200 = 已是 skipped（幂等，07 §8）
	code := http.StatusAccepted
	if !res.Applied {
		code = http.StatusOK
	}
	writeJSON(w, code, body)
}
