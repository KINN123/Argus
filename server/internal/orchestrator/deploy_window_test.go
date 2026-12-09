package orchestrator

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/deploystate/fixtures"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// 部署总窗口（AG_DEPLOY_TIMEOUT，默认 72h，K-6）与 deploy 行 timeout_seconds（列 CHECK ≤24h）
// 是两个数：watchdog 判定、Job activeDeadlineSeconds 与注入 runner 的 AG_DEPLOY_TIMEOUT
// 都必须走窗口，否则 72h 实际不可达（24h 就被平台杀）。

func TestDeployWindowSeconds(t *testing.T) {
	s := &Scheduler{}
	if got := s.deployWindowSeconds(); got != 0 {
		t.Fatalf("未接线时应返回 0（调用方退回行冻结时限），得到 %d", got)
	}
	s.cfg.DeployTimeout = 72 * time.Hour
	if got := s.deployWindowSeconds(); got != 259200 {
		t.Fatalf("72h = %d 秒，得到 %d", 259200, got)
	}
}

func TestJobTimeoutSecondsByRole(t *testing.T) {
	s := &Scheduler{cfg: Config{DeployTimeout: 72 * time.Hour}}

	deploy := &store.RunnerRun{Role: domain.RoleDeploy, TimeoutSeconds: 86400}
	if got := s.jobTimeoutSeconds(deploy); got != 259200 {
		t.Fatalf("deploy Job 时限应是部署窗口 259200，得到 %d", got)
	}
	for _, role := range []string{domain.RoleTest, domain.RolePreCheck, domain.RoleClean} {
		rr := &store.RunnerRun{Role: role, TimeoutSeconds: 3600}
		if got := s.jobTimeoutSeconds(rr); got != 3600 {
			t.Fatalf("role=%s 应保留行冻结时限 3600，得到 %d", role, got)
		}
	}
	// 未接线部署窗口：deploy 也退回行冻结时限（兼容旧装配）。
	s2 := &Scheduler{}
	if got := s2.jobTimeoutSeconds(deploy); got != 86400 {
		t.Fatalf("未接线时应退回 86400，得到 %d", got)
	}
}

// TestRenderRunnerEnvDeployWindow：role=deploy 注入 AG_DEPLOY_TIMEOUT（**秒**，runner 按整数
// 秒读）；先到者胜——Task env 显式给了就不覆盖。非 deploy 角色不注入。
func TestRenderRunnerEnvDeployWindow(t *testing.T) {
	s := &Scheduler{cfg: Config{DeployTimeout: 72 * time.Hour}}
	tk := &store.Task{}
	deploy := &store.RunnerRun{Seq: 1, Role: domain.RoleDeploy}

	env, _, err := s.renderRunnerEnv(context.Background(), tk, deploy, "")
	if err != nil {
		t.Fatalf("renderRunnerEnv: %v", err)
	}
	if env["AG_DEPLOY_TIMEOUT"] != "259200" {
		t.Fatalf("AG_DEPLOY_TIMEOUT = %q，应为 259200（秒）", env["AG_DEPLOY_TIMEOUT"])
	}

	// Task env 显式给了：先到者胜，平台不覆盖。
	taskEnv, _ := json.Marshal(map[string]string{"AG_DEPLOY_TIMEOUT": "3600"})
	env, _, err = s.renderRunnerEnv(context.Background(), &store.Task{Env: taskEnv}, deploy, "")
	if err != nil {
		t.Fatalf("renderRunnerEnv: %v", err)
	}
	if env["AG_DEPLOY_TIMEOUT"] != "3600" {
		t.Fatalf("Task env 显式值应胜出，得到 %q", env["AG_DEPLOY_TIMEOUT"])
	}

	// 非 deploy 角色不注入。
	env, _, err = s.renderRunnerEnv(context.Background(), tk, &store.RunnerRun{Seq: 1, Role: domain.RoleTest}, "")
	if err != nil {
		t.Fatalf("renderRunnerEnv: %v", err)
	}
	if _, ok := env["AG_DEPLOY_TIMEOUT"]; ok {
		t.Fatalf("非 deploy 角色不应注入部署窗口: %v", env)
	}

	// 未接线部署窗口：不注入（runner 读自己的缺省）。
	env, _, err = (&Scheduler{}).renderRunnerEnv(context.Background(), tk, deploy, "")
	if err != nil {
		t.Fatalf("renderRunnerEnv: %v", err)
	}
	if _, ok := env["AG_DEPLOY_TIMEOUT"]; ok {
		t.Fatalf("未接线时不应注入: %v", env)
	}
}

// TestDeployTimeoutFailureUsesWindow：超窗归类的 detail 要说清**到点的是哪个窗口**——
// timeout_seconds 是部署总窗口，runner_timeout_seconds 是该行冻结的 24h 上限。
func TestDeployTimeoutFailureUsesWindow(t *testing.T) {
	s, rr := deployTimeoutScheduler(t)
	s.cfg.DeployTimeout = 72 * time.Hour
	writeDeployState(t, s, rr, fixtures.Deploying())

	f := s.deployTimeoutFailure(rr, "watchdog")
	if f == nil || f.Code != domain.CodeDeployBlocked {
		t.Fatalf("应归 DEPLOY_BLOCKED，得到 %+v", f)
	}
	if f.Detail["timeout_seconds"] != 259200 {
		t.Errorf("timeout_seconds 应是部署窗口 259200，得到 %v", f.Detail["timeout_seconds"])
	}
	if f.Detail["runner_timeout_seconds"] != rr.TimeoutSeconds {
		t.Errorf("runner_timeout_seconds 应是行冻结时限 %d，得到 %v", rr.TimeoutSeconds, f.Detail["runner_timeout_seconds"])
	}
}
