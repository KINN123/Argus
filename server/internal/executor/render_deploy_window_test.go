package executor

import (
	"errors"
	"testing"

	"github.com/ucm-system/testplane/server/internal/domain"
)

// 部署总窗口（AG_DEPLOY_TIMEOUT，默认 72h，K-6）不占 task_runners.timeout_seconds 的 24h
// 上限：role=deploy 的 Job activeDeadlineSeconds 可以更长，其余角色仍按 §12.7 的 24h 把关。
func TestRenderTimeoutBoundByRole(t *testing.T) {
	cases := []struct {
		name    string
		role    string
		timeout int
		wantErr bool
	}{
		{"deploy 72h 窗口", domain.RoleDeploy, 259200, false},
		{"deploy 7d 上界", domain.RoleDeploy, maxDeployTimeoutSeconds, false},
		{"deploy 超上界", domain.RoleDeploy, maxDeployTimeoutSeconds + 1, true},
		{"test 24h 上界", domain.RoleTest, maxTimeoutSeconds, false},
		{"test 超 24h", domain.RoleTest, maxTimeoutSeconds + 1, true},
		{"pre_check 超 24h", domain.RolePreCheck, maxTimeoutSeconds + 1, true},
		{"clean 超 24h", domain.RoleClean, maxTimeoutSeconds + 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := sampleSpec()
			spec.Role = tc.role
			spec.TimeoutSeconds = tc.timeout
			job, err := Render(spec)
			if tc.wantErr {
				if err == nil || !errors.Is(err, ErrSpecInvalid) {
					t.Fatalf("应拒绝（ErrSpecInvalid），得到 %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("应通过渲染: %v", err)
			}
			// activeDeadlineSeconds = timeout + 60s 缓冲（§5.1）。
			if got := *job.Spec.ActiveDeadlineSeconds; got != int64(tc.timeout)+deadlineGraceSeconds {
				t.Fatalf("activeDeadlineSeconds = %d，期望 %d", got, tc.timeout+deadlineGraceSeconds)
			}
		})
	}
}
