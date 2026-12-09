package deploystate

import (
	"github.com/ucm-system/testplane/server/internal/domain"
)

// Project 把一份已解析的 deploy-state 投影成 domain.DeployDoc 的**摘要增量**
// （03-data-view §4.4 的"deploy-state.json 副本合成"段），即
// store.RecordDeployState 的 snap 入参。
//
// 约束：
//   - 只带"deploy-state 承载的键"：release_name / namespace / phase / genet_status /
//     reason / waited_seconds / pod_count / label_selector / queue / failure——
//     **绝不**整段覆盖 tasks.deploy（store 侧 jsonb `||` 合并，runner / version /
//     input / spec_digest 等提交冻结键不能被冲掉，本投影也不输出它们）；
//   - release_name / namespace 是 **runner 报告的定位键**：release_name 按
//     `arg- + sha256(task_id:attempt_no)[:12]` **逐 attempt** 派生（D-44），提交时冻结的
//     永远是 attempt 1 的值，重试后必须随快照刷新——`FindTaskIDByReleaseName`
//     （observe 的 owned_by 归属）与 UI 都读它；namespace 由 Genet API Key 绑定、
//     平台提交时并不知道（assemble 不写），快照是唯一来源；
//   - queue.position 恒 nil（D-46：只有水位、没有位次）；
//   - failure 直接复用 FailureFromState：与 runner 记录落库（report / orchestrator）
//     **同一套口径**，归档副本与落库失败码不会各说一套（code 取 FailureCode()，
//     retryable 取附录 D 码级默认，detail 带 reason / deploy_phase）。
//
// deployStateRef 是本次归档副本的引用（形如 attempts/1/deploy-state.json），
// 为空则不填 deploy_state_ref 键。
func (s *DeployState) Project(deployStateRef string) domain.DeployDoc {
	doc := domain.DeployDoc{
		ReleaseName:   s.ReleaseName,
		Namespace:     s.Namespace,
		Phase:         s.Phase,
		GenetStatus:   s.GenetStatus,
		Reason:        s.Reason,
		WaitedSeconds: ptrInt64(s.WaitedSeconds),
		PodCount:      ptrInt64(s.PodCount()),
		LabelSelector: s.LabelSelector,
	}
	if deployStateRef != "" {
		doc.DeployStateRef = deployStateRef
	}
	if q := s.Queue; q != nil {
		doc.Queue = &domain.DeployQueue{
			Phase:    q.Phase,
			Pending:  q.Pending,
			Inqueue:  q.Inqueue,
			Running:  q.Running,
			Position: nil, // 恒 null（D-46）
		}
	}
	doc.Failure = FailureFromState(s)
	return doc
}

func ptrInt64(v int64) *int64 { return &v }
