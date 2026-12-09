package store

import (
	"context"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/domain"
)

// 部署总窗口（AG_DEPLOY_TIMEOUT，默认 72h，K-6）与 deploy 行 timeout_seconds（列 CHECK ≤24h）
// 是两个数：watchdog 对 role=deploy 用窗口判定到期，其余角色用行冻结时限。
// 没设 AG_TEST_DATABASE_URL 时整文件跳过。
func TestIT_ExpiredRunnerRunsDeployWindow(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	now := time.Now()

	task, runners := itTask(t, now)
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}

	// 同一 attempt 只能有一个活跃行（task_runners_active_uq），所以逐行置 running 再查。
	setActive := func(seq int, startedAgo time.Duration) {
		t.Helper()
		if _, err := s.pool.Exec(ctx,
			`UPDATE task_runners SET status='pending', started_at=NULL WHERE task_id=$1`, task.ID); err != nil {
			t.Fatalf("reset: %v", err)
		}
		if _, err := s.pool.Exec(ctx,
			`UPDATE task_runners SET status='running', started_at=$3 WHERE task_id=$1 AND seq=$2`,
			task.ID, seq, now.Add(-startedAgo)); err != nil {
			t.Fatalf("set active seq=%d: %v", seq, err)
		}
	}
	expiredOf := func(window int) []ExpiredRunnerRun {
		t.Helper()
		got, err := s.RunnerRuns.ExpiredRunnerRuns(ctx, nil, now, window)
		if err != nil {
			t.Fatalf("ExpiredRunnerRuns(window=%d): %v", window, err)
		}
		return got
	}

	// deploy 行（itTask 里 timeout_seconds=7200）25h 前启动：
	// 窗口 72h → 未到期；窗口 1h → 到期且 Effective=3600；窗口未接线（0）→ 退回冻结 7200 也到期。
	setActive(1, 25*time.Hour)
	if got := expiredOf(259200); len(got) != 0 {
		t.Fatalf("72h 窗口下 25h 的 deploy 行不应到期，得到 %+v", got)
	}
	got := expiredOf(3600)
	if len(got) != 1 || got[0].Role != domain.RoleDeploy {
		t.Fatalf("1h 窗口下 deploy 行应到期，得到 %+v", got)
	}
	if got[0].TimeoutSeconds != 7200 || got[0].EffectiveTimeoutSeconds != 3600 {
		t.Fatalf("应同时带冻结时限与生效时限（7200/3600），得到 %d/%d",
			got[0].TimeoutSeconds, got[0].EffectiveTimeoutSeconds)
	}
	got = expiredOf(0)
	if len(got) != 1 || got[0].EffectiveTimeoutSeconds != 7200 {
		t.Fatalf("窗口未接线时应退回行冻结时限 7200，得到 %+v", got)
	}

	// 非 deploy 角色不受窗口影响：test 行（14400=4h）25h 前启动，72h 窗口下照样到期。
	setActive(3, 25*time.Hour)
	got = expiredOf(259200)
	if len(got) != 1 || got[0].Role != domain.RoleTest || got[0].EffectiveTimeoutSeconds != 14400 {
		t.Fatalf("test 行应按行冻结时限到期（14400），得到 %+v", got)
	}
}
