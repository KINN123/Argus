package deploystate

import (
	"github.com/ucm-system/testplane/server/internal/domain"
)

// 本文件是 deploy-state → 附录 D 失败码的**唯一归类出口**：runner 失败码落库
// （report.Validator / orchestrator）与归档副本投影（Project）共用同一套口径，
// 避免「归档说 blocked、runner 记录说 RUNNER_NONZERO_EXIT」各说一套（issue #253/#259）。

// FailureFromState 把一份已解析的 deploy-state 归类成附录 D 的 Failure
// （execution.md §9.3 第 6 步 / D-47）：
//
//   - genet_call_failed → DEPLOY_FAILED（不可重试，Task failed）；
//   - blocked / timeout → DEPLOY_BLOCKED（可重试，Task service_unavailable）；
//   - 未失败（phase ∈ queued|accepted|deploying|ready 且无 failure）→ nil，
//     调用方照旧按 outcome 相位归因（不凭空造部署失败码）。
//
// detail 带归类 token（reason）与 deploy_phase；message 优先用 runner 写的原文，
// 其次用快照的 reason，最后退化成 "deploy failed: <phase>"。
func FailureFromState(ds *DeployState) *domain.Failure {
	if ds == nil {
		return nil
	}
	kind := ds.ErrorKind()
	if kind == "" {
		return nil
	}
	code := ds.FailureCode()
	msg := ""
	reason := kind
	if f := ds.Failure; f != nil {
		msg = f.Message
		if f.Reason != "" {
			reason = f.Reason
		}
	}
	if msg == "" {
		msg = ds.Reason
	}
	if msg == "" {
		msg = "deploy failed: " + ds.Phase
	}
	f := &domain.Failure{
		Code:      code,
		Message:   msg,
		Detail:    map[string]any{"reason": reason, "deploy_phase": ds.Phase},
		Retryable: domain.Retryable(code),
	}
	if ds.WaitedSeconds > 0 {
		f.Detail["waited_seconds"] = ds.WaitedSeconds
	}
	return f
}

// TimeoutFailureFromState 是**部署超窗**的归类（execution.md §9.3「超窗」/
// ARCHITECTURE §7.4）：runner 自己不判超时，平台 watchdog（或 Job 侧 deadline）终止
// deploy runner 时，按最近一份 deploy-state 快照收口——
//
//   - 快照已带明确 failure（runner 死前已自报）→ 采纳该归类（FailureFromState）；
//   - 否则 phase != ready（queued / accepted / deploying / blocked）→ DEPLOY_BLOCKED，
//     detail.reason=timeout（可重试 → Task service_unavailable）；
//   - phase == ready（部署其实已就绪，只是 runner 没来得及退出）或快照不可用 → nil，
//     调用方照旧落 RUNNER_TIMEOUT。
func TimeoutFailureFromState(ds *DeployState) *domain.Failure {
	if ds == nil {
		return nil
	}
	if f := FailureFromState(ds); f != nil {
		return f
	}
	if ds.Phase == PhaseReady {
		return nil
	}
	f := &domain.Failure{
		Code: domain.CodeDeployBlocked,
		Message: "部署超过部署窗口仍未就绪（deploy-state 最近快照 phase=" + ds.Phase +
			"）；等服务或扩容后可整 Task 重试",
		Detail:    map[string]any{"reason": ErrorKindTimeout, "deploy_phase": ds.Phase},
		Retryable: domain.Retryable(domain.CodeDeployBlocked),
	}
	if ds.WaitedSeconds > 0 {
		f.Detail["waited_seconds"] = ds.WaitedSeconds
	}
	return f
}
