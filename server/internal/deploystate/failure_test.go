package deploystate

import (
	"strings"
	"testing"

	"github.com/ucm-system/testplane/server/internal/deploystate/fixtures"
	"github.com/ucm-system/testplane/server/internal/domain"
)

// parseOrFail 是本文件共用的样例解析入口（坏样例由 TestParseNegatives 单独覆盖）。
func parseOrFail(t *testing.T, raw []byte) *DeployState {
	t.Helper()
	ds, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return ds
}

// TestFailureFromState：runner 失败码落库与归档投影共用同一套归类（issue #253/#259）。
// 未失败的快照必须返回 nil——调用方照旧按 outcome 相位归因，不凭空造部署失败码。
func TestFailureFromState(t *testing.T) {
	cases := []struct {
		name        string
		raw         []byte
		wantNil     bool
		wantCode    string
		wantRetry   bool
		wantReason  string
		wantPhase   string
		wantMessage string // 非空时断言子串
	}{
		{name: "ready 不是失败", raw: fixtures.Ready(), wantNil: true},
		{name: "queued 不是失败", raw: fixtures.Queued(), wantNil: true},
		{name: "accepted 不是失败", raw: fixtures.Accepted(), wantNil: true},
		{name: "deploying 不是失败", raw: fixtures.Deploying(), wantNil: true},
		{
			name: "blocked → DEPLOY_BLOCKED（可重试）", raw: fixtures.Blocked(),
			wantCode: domain.CodeDeployBlocked, wantRetry: true,
			wantReason: "blocked", wantPhase: PhaseBlocked,
			wantMessage: "install chart timeout",
		},
		{
			name: "超窗 → DEPLOY_BLOCKED（可重试）", raw: fixtures.BlockedTimeout(),
			wantCode: domain.CodeDeployBlocked, wantRetry: true,
			wantReason: ErrorKindTimeout, wantPhase: PhaseBlocked,
			wantMessage: "deploy window",
		},
		{
			name: "Genet 调用失败 → DEPLOY_FAILED（不可重试）", raw: fixtures.CallFailed(),
			wantCode: domain.CodeDeployFailed, wantRetry: false,
			wantReason: ErrorKindGenetCallFailed, wantPhase: PhaseBlocked,
			wantMessage: "401: invalid api key",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := FailureFromState(parseOrFail(t, tc.raw))
			if tc.wantNil {
				if f != nil {
					t.Fatalf("未失败快照应返回 nil，得到 %+v", f)
				}
				return
			}
			if f == nil {
				t.Fatal("失败快照应归类出 Failure")
			}
			if f.Code != tc.wantCode || f.Retryable != tc.wantRetry {
				t.Errorf("code=%s retryable=%v，期望 %s/%v", f.Code, f.Retryable, tc.wantCode, tc.wantRetry)
			}
			if f.Detail["reason"] != tc.wantReason || f.Detail["deploy_phase"] != tc.wantPhase {
				t.Errorf("detail = %+v，期望 reason=%s deploy_phase=%s", f.Detail, tc.wantReason, tc.wantPhase)
			}
			if tc.wantMessage != "" && !strings.Contains(f.Message, tc.wantMessage) {
				t.Errorf("message = %q，应保留 runner 原文片段 %q", f.Message, tc.wantMessage)
			}
		})
	}

	t.Run("nil 快照", func(t *testing.T) {
		if f := FailureFromState(nil); f != nil {
			t.Fatalf("nil 应返回 nil，得到 %+v", f)
		}
	})

	// phase=blocked 但 runner 没来得及写 failure（崩溃前只改了 phase）→ 仍归 blocked，
	// 口径与 ErrorKind 一致（execution.md §9.3 第 6 步 / D-47）。
	t.Run("blocked 无 failure", func(t *testing.T) {
		f := FailureFromState(parseOrFail(t, []byte(`{"phase":"blocked","reason":"release failed"}`)))
		if f == nil || f.Code != domain.CodeDeployBlocked || !f.Retryable {
			t.Fatalf("phase=blocked 应归 DEPLOY_BLOCKED（可重试），得到 %+v", f)
		}
		if f.Detail["reason"] != ErrorKindBlocked {
			t.Errorf("detail.reason = %v，期望 %s", f.Detail["reason"], ErrorKindBlocked)
		}
	})

	// 未知 code + reason=timeout：按 reason 兜底（timeout 优先），不因码不在枚举就丢归类。
	t.Run("未知 code + reason=timeout", func(t *testing.T) {
		f := FailureFromState(parseOrFail(t, []byte(
			`{"phase":"blocked","failure":{"code":"MY_OWN_CODE","reason":"timeout"}}`)))
		if f == nil || f.Code != domain.CodeDeployBlocked || f.Detail["reason"] != ErrorKindTimeout {
			t.Fatalf("应按 reason 兜底成 DEPLOY_BLOCKED(timeout)，得到 %+v", f)
		}
	})
}

// TestTimeoutFailureFromState：部署超窗由平台收口（execution.md §9.3「超窗」/
// ARCHITECTURE §7.4）——runner 自己不判超时，平台按最近快照归类 DEPLOY_BLOCKED(reason=timeout)。
func TestTimeoutFailureFromState(t *testing.T) {
	// 快照还在推进（queued/accepted/deploying）→ 超窗 = blocked(timeout)，可重试。
	for name, raw := range map[string][]byte{
		"queued":    fixtures.Queued(),
		"accepted":  fixtures.Accepted(),
		"deploying": fixtures.Deploying(),
	} {
		t.Run(name+" → DEPLOY_BLOCKED(timeout)", func(t *testing.T) {
			f := TimeoutFailureFromState(parseOrFail(t, raw))
			if f == nil || f.Code != domain.CodeDeployBlocked || !f.Retryable {
				t.Fatalf("超窗应归 DEPLOY_BLOCKED（可重试），得到 %+v", f)
			}
			if f.Detail["reason"] != ErrorKindTimeout || f.Detail["deploy_phase"] != name {
				t.Errorf("detail = %+v，期望 reason=timeout deploy_phase=%s", f.Detail, name)
			}
		})
	}

	// 快照已带明确 failure（runner 死前自报）→ 采纳它，不被超窗口径覆盖。
	t.Run("快照已自报 DEPLOY_FAILED 优先", func(t *testing.T) {
		f := TimeoutFailureFromState(parseOrFail(t, fixtures.CallFailed()))
		if f == nil || f.Code != domain.CodeDeployFailed || f.Retryable {
			t.Fatalf("应采纳快照自报的 DEPLOY_FAILED（不可重试），得到 %+v", f)
		}
	})
	t.Run("快照已自报 DEPLOY_BLOCKED 优先", func(t *testing.T) {
		f := TimeoutFailureFromState(parseOrFail(t, fixtures.Blocked()))
		if f == nil || f.Code != domain.CodeDeployBlocked || f.Detail["reason"] != "blocked" {
			t.Fatalf("应保留快照自报的 reason=blocked，得到 %+v", f)
		}
	})

	// 部署其实已 ready、只是 runner 没来得及退出 → 不误判成"服务不可用"，回退 RUNNER_TIMEOUT。
	t.Run("phase=ready 回退 nil", func(t *testing.T) {
		if f := TimeoutFailureFromState(parseOrFail(t, fixtures.Ready())); f != nil {
			t.Fatalf("ready 快照不应归类成部署失败，得到 %+v", f)
		}
	})
	t.Run("nil 快照", func(t *testing.T) {
		if f := TimeoutFailureFromState(nil); f != nil {
			t.Fatalf("nil 应返回 nil，得到 %+v", f)
		}
	})
}
