package orchestrator

// 部署 POD 日志采集的编排接线（D-59 / execution.md §7.2 的 M1，issue #190）：
//
//   - launchClaimed 里 deploy 行 Job 启动 → collector.Ensure（会话自等 deploy-state.json）；
//   - postFinish：clean 角色终态 或 Task 终态 → collector.Stop（§7.2 的停止时机；
//     取消路径不经 FinishRunnerRun，settleCancel 落 canceled 处补一次）；
//   - ReconcileOnce：对"运行中且有 deploy 行"的 Task 兜底 Ensure（argusd 重启恢复，
//     恢复后 follower 重开流会按 §7.3 语义补 gap 标记，不伪造连续）。
//
// collector 自身（internal/logcollect）只写文件，不写库、不改状态（C-1 adapter 约定）。

import (
	"context"

	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// ensureDeployCollector 保证该 (task, attempt) 的采集会话在跑（幂等）。
func (s *Scheduler) ensureDeployCollector(taskID string, attemptNo, deploySeq int) {
	if s.collector == nil {
		return
	}
	s.collector.Ensure(taskID, attemptNo, deploySeq)
}

// stopDeployCollector 停采集并补 collection stopped 标记（幂等）。
func (s *Scheduler) stopDeployCollector(taskID string, attemptNo int, reason string) {
	if s.collector == nil {
		return
	}
	s.collector.Stop(taskID, attemptNo, reason)
}

// reconcileCollectors 是 argusd 重启后的采集恢复：运行中的部署 Task 重新 Ensure
// （会话幂等，已在跑的 no-op）。deploy 行可能已终态（precheck/test 还在跑），
// 所以按"Task running + 该 attempt 有 deploy 行"判定，而不是看 deploy 行状态。
func (s *Scheduler) reconcileCollectors(ctx context.Context) {
	if s.collector == nil || !s.collector.Enabled() {
		return
	}
	tasks, _, err := s.st.Tasks.List(ctx, nil, store.TaskFilter{
		Statuses: []string{string(domain.TaskRunning)},
		Limit:    s.cfg.MaxCandidates,
	})
	if err != nil {
		s.logf("orchestrator: WARN collector reconcile list: %v", err)
		return
	}
	for i := range tasks {
		t := &tasks[i]
		if len(t.Deploy) == 0 {
			continue
		}
		runs, err := s.st.RunnerRuns.ListByAttempt(ctx, nil, t.ID, t.CurrentAttempt)
		if err != nil {
			s.logf("orchestrator: WARN collector reconcile runs %s: %v", t.ID, err)
			continue
		}
		for _, rr := range runs {
			if rr.Role == domain.RoleDeploy {
				s.ensureDeployCollector(t.ID, t.CurrentAttempt, rr.Seq)
				break
			}
		}
	}
}

// WaitCollectors 等全部采集会话退出（测试与优雅关闭用）。
func (s *Scheduler) WaitCollectors() {
	if s.collector != nil {
		s.collector.Wait()
	}
}
