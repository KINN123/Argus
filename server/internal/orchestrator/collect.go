package orchestrator

// 部署 POD 日志采集的编排接线（D-59 / execution.md §7.2 的 M1，issue #190）：
//
//   - launchClaimed 里 deploy 行 Job 启动 → collector.Ensure（会话自等 deploy-state.json）；
//   - postFinish：clean 角色终态（成败皆算）或 Task 终态 → collector.Stop（§7.2 的停止时机；
//     取消路径不经 FinishRunnerRun，settleCancel 落 canceled 处补一次）；
//   - 启动序列（Run）与 ReconcileOnce：对"未终态（running / cancelling）且有 deploy 行"的 Task
//     兜底 Ensure（argusd 重启恢复；恢复后 follower 重开流会按 §7.3 语义补 gap 标记，不伪造连续。
//     启动时必须立刻做一次：只等对账节拍（默认 30s）会漏掉重启后几秒内就结束的 clean）。
//
// collector 自身（internal/logcollect）只写文件，不写库、不改状态（C-1 adapter 约定）。

import (
	"context"

	"github.com/ucm-system/testplane/server/internal/artifactpath"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// ensureDeployCollector 保证该 (task, attempt) 的采集会话在跑（幂等）。
// artifactName 是 deploy 行在可读布局下的目录名（artifactpath.NameForLayout；旧 Task 为空），
// 日志随之落 runners/<deploy_runner>/logs/——与 /deploy/logs 的读取目录同一口径。
func (s *Scheduler) ensureDeployCollector(taskID string, attemptNo, deploySeq int, artifactName string) {
	if s.collector == nil {
		return
	}
	s.collector.Ensure(taskID, attemptNo, deploySeq, artifactName)
}

// stopDeployCollector 停采集并补 collection stopped 标记（幂等）。
func (s *Scheduler) stopDeployCollector(taskID string, attemptNo int, reason string) {
	if s.collector == nil {
		return
	}
	s.collector.Stop(taskID, attemptNo, reason)
}

// reconcileCollectors 是 argusd 重启后的采集恢复：未终态的部署 Task 重新 Ensure
// （会话幂等，已在跑的 no-op）。deploy 行可能已终态（precheck/test 还在跑），
// 所以按"Task 未终态 + 该 attempt 有 deploy 行"判定，而不是看 deploy 行状态。
//
// 必须带上 cancelling：取消后到 clean 跑完之前服务仍在运行，这段时间的日志属于采集范围
// （§7.2：采到 clean 完成或 Task 终态）。漏掉它，重启后的取消路径会提前断采。
// 会话不会因此泄漏：clean 终态（postFinish）或落 canceled（settleCancel）都会 Stop。
func (s *Scheduler) reconcileCollectors(ctx context.Context) {
	if s.collector == nil || !s.collector.Enabled() {
		return
	}
	tasks, _, err := s.st.Tasks.List(ctx, nil, store.TaskFilter{
		Statuses: []string{string(domain.TaskRunning), string(domain.TaskCancelling)},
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
				s.ensureDeployCollector(t.ID, t.CurrentAttempt, rr.Seq,
					artifactpath.NameForLayout(rr.AttemptNo, rr.InputRef, rr.Name))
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
