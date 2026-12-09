package deploystate

import (
	"encoding/json"

	"github.com/ucm-system/testplane/server/internal/domain"
)

// LenientProject 是 Parse 被拒时的**宽松投影**：只取摘要标量，不做字段校验，也**不产出 failure**
// （失败归类必须走严格口径，否则一个坏 exports key 就能把失败码改掉）。
//
// 为什么需要它：runner 每轮都重写同一形状的 deploy-state.json，被 Parse 拒的快照"下轮重读"
// 也未必能好——直接不合并会让 tasks.deploy 的 phase / pod_count 与 deploy.state_changed
// 永久冻在上一个有效快照（归档副本与 DB 各说一套）。这里保证 DB 继续前进，
// 同时**不写非法 phase**（openapi 约束 deploy.phase 是五值枚举）。
func LenientProject(raw []byte, deployStateRef string) domain.DeployDoc {
	var s DeployState
	doc := domain.DeployDoc{}
	if err := json.Unmarshal(raw, &s); err != nil {
		return doc // 连 JSON 都不是：本轮不更新 DB（归档副本已落盘）
	}
	switch s.Phase {
	case PhaseQueued, PhaseAccepted, PhaseDeploying, PhaseReady, PhaseBlocked:
		doc.Phase = s.Phase
	}
	doc.GenetStatus = s.GenetStatus
	doc.Reason = s.Reason
	doc.LabelSelector = s.LabelSelector
	if s.WaitedSeconds > 0 {
		doc.WaitedSeconds = ptrInt64(s.WaitedSeconds)
	}
	if n := s.PodCount(); n > 0 {
		doc.PodCount = ptrInt64(n)
	}
	if deployStateRef != "" {
		doc.DeployStateRef = deployStateRef
	}
	// 注意：ReleaseName / Namespace / Queue / Failure 都不带——定位键与失败归类只走严格口径。
	return doc
}
