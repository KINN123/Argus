package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ucm-system/testplane/server/internal/artifactpath"
	"github.com/ucm-system/testplane/server/internal/deploystate/fixtures"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/ports"
	"github.com/ucm-system/testplane/server/internal/store"
)

// TestFailureFromOutcomeCodes 是失败归因的落库码验收（issue #259）：
// 执行器已经算对的码必须原样落库——Pod 异常终止优先于退出码，message 前缀里的
// IMAGE_PULL_FAILED / MOUNT_UNAVAILABLE 也要能还原，不能一律退化成
// RUNNER_NONZERO_EXIT / INTERNAL_ERROR。
func TestFailureFromOutcomeCodes(t *testing.T) {
	s := &Scheduler{}
	ec := func(v int32) *int32 { return &v }

	cases := []struct {
		name        string
		out         ports.JobOutcome
		wantCode    string
		wantRetry   bool
		wantReason  string // detail.k8s_reason（非空时断言）
		wantExit    int32  // detail.exit_code；<0 表示不断言
		wantMessage string // 非空时断言子串
	}{
		{
			// #259 现场：containerd 起不来容器 → StartError + exit 128。
			name: "StartError + exit 128 → EXECUTOR_POD_ERROR",
			out: ports.JobOutcome{
				Phase: "failed", ExitCode: ec(128), K8sReason: "StartError",
				Message: "EXECUTOR_POD_ERROR: failed to create containerd task: unable to freeze: unknown",
			},
			wantCode: domain.CodeExecutorPodError, wantRetry: true,
			wantReason: "StartError", wantExit: 128, wantMessage: "unable to freeze",
		},
		{
			name: "Evicted + exit 137 → EXECUTOR_POD_ERROR",
			out: ports.JobOutcome{
				Phase: "failed", ExitCode: ec(137), K8sReason: "Evicted",
				Message: "EXECUTOR_POD_ERROR: The node was low on resource: memory.",
			},
			wantCode: domain.CodeExecutorPodError, wantRetry: true, wantReason: "Evicted", wantExit: 137,
		},
		{
			name: "OOMKilled + exit 137 → EXECUTOR_POD_ERROR",
			out: ports.JobOutcome{
				Phase: "failed", ExitCode: ec(137), K8sReason: "OOMKilled",
				Message: "EXECUTOR_POD_ERROR: OOMKilled",
			},
			wantCode: domain.CodeExecutorPodError, wantRetry: true, wantReason: "OOMKilled", wantExit: 137,
		},
		{
			// Pod 异常但没有退出码（旧行为已对，锁住别回退）。
			name: "K8sReason 无退出码 → EXECUTOR_POD_ERROR",
			out: ports.JobOutcome{
				Phase: "failed", K8sReason: "Evicted", Message: "EXECUTOR_POD_ERROR: evicted",
			},
			wantCode: domain.CodeExecutorPodError, wantRetry: true, wantReason: "Evicted", wantExit: -1,
		},
		{
			// 控制器重启/Job 先被删时可能拿不到 K8sReason，但执行器已把码写进 message
			// 前缀；必须按 Pod 异常处理，不能被残留 result.json 改写成 runner 自报码。
			name: "只有 message 前缀 EXECUTOR_POD_ERROR → EXECUTOR_POD_ERROR",
			out: ports.JobOutcome{
				Phase: "failed", ExitCode: ec(128),
				Message: "EXECUTOR_POD_ERROR: failed to create containerd task: unable to freeze",
			},
			wantCode: domain.CodeExecutorPodError, wantRetry: true, wantExit: 128,
		},
		{
			// 同族缺口：执行器只把码写进 message 前缀，编排层必须还原（否则落 INTERNAL_ERROR）。
			name: "镜像拉取失败 → IMAGE_PULL_FAILED",
			out: ports.JobOutcome{
				Phase: "failed", Message: "IMAGE_PULL_FAILED: Back-off pulling image \"argus-runner-x:1.0.0\"",
			},
			wantCode: domain.CodeImagePullFailed, wantRetry: true, wantExit: -1,
		},
		{
			name: "挂载失败 → MOUNT_UNAVAILABLE",
			out: ports.JobOutcome{
				Phase: "failed", Message: "MOUNT_UNAVAILABLE: Unable to attach or mount volumes",
			},
			wantCode: domain.CodeMountUnavailable, wantRetry: false, wantExit: -1,
		},
		{
			name: "runner 自身非零退出 → RUNNER_NONZERO_EXIT（不可重试）",
			out: ports.JobOutcome{
				Phase: "failed", ExitCode: ec(2), Message: "RUNNER_NONZERO_EXIT: Error (exit code 2)",
			},
			wantCode: domain.CodeRunnerNonzeroExit, wantRetry: false, wantExit: 2,
		},
		{
			name:      "无退出码且无前缀 → INTERNAL_ERROR",
			out:       ports.JobOutcome{Phase: "failed", Message: "executor 报错"},
			wantCode:  domain.CodeInternalError,
			wantRetry: true, wantExit: -1,
		},
		{
			name: "退出码 0 却判失败 → INTERNAL_ERROR",
			out: ports.JobOutcome{
				Phase: "failed", ExitCode: ec(0), Message: "RUNNER_NONZERO_EXIT: job failed (no condition)",
			},
			wantCode: domain.CodeInternalError, wantRetry: true, wantExit: 0,
		},
		{
			name:      "unknown 相位 → INTERNAL_ERROR",
			out:       ports.JobOutcome{Phase: "unknown", Message: "lost track"},
			wantCode:  domain.CodeInternalError,
			wantRetry: true, wantExit: -1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := s.failureFromOutcome(nil, tc.out)
			if f.Code != tc.wantCode || f.Retryable != tc.wantRetry {
				t.Fatalf("code=%s retryable=%v，期望 %s/%v（%s）", f.Code, f.Retryable, tc.wantCode, tc.wantRetry, f.Message)
			}
			if tc.wantReason != "" && f.Detail["k8s_reason"] != tc.wantReason {
				t.Errorf("detail.k8s_reason = %v，期望 %s", f.Detail["k8s_reason"], tc.wantReason)
			}
			if tc.wantExit >= 0 && f.Detail["exit_code"] != tc.wantExit {
				t.Errorf("detail.exit_code = %v，期望 %d", f.Detail["exit_code"], tc.wantExit)
			}
			if f.Detail["phase"] != tc.out.Phase {
				t.Errorf("detail.phase = %v，期望 %s", f.Detail["phase"], tc.out.Phase)
			}
			if tc.wantMessage != "" && !strings.Contains(f.Message, tc.wantMessage) {
				t.Errorf("message = %q，应保留原文片段 %q", f.Message, tc.wantMessage)
			}
		})
	}
}

// TestFailureFromOutcomeTimeoutRegression：timeout 相位仍走 RUNNER_TIMEOUT（#160 的时限细节不变）。
func TestFailureFromOutcomeTimeoutRegression(t *testing.T) {
	s := &Scheduler{}
	rr := &store.RunnerRun{TimeoutSeconds: 600}
	f := s.failureFromOutcome(rr, ports.JobOutcome{Phase: "timeout", Message: "took too long"})
	if f.Code != domain.CodeRunnerTimeout || !f.Retryable {
		t.Fatalf("timeout 归类错误: %+v", f)
	}
	if f.Detail["timeout_seconds"] != 600 || f.Detail["source"] != "executor" {
		t.Fatalf("应带冻结时限与来源: %+v", f.Detail)
	}
}

// deployTimeoutScheduler 起一个只带 StorageRoot 的 Scheduler（deployTimeoutFailure 只碰
// cfg / runnerDir / 文件 IO，不需要 store）。
func deployTimeoutScheduler(t *testing.T) (*Scheduler, *store.RunnerRun) {
	t.Helper()
	root := t.TempDir()
	s := &Scheduler{cfg: Config{StorageRoot: root}}
	rr := &store.RunnerRun{
		TaskID: "t-20261208-0001", AttemptNo: 1, Seq: 1,
		Role: domain.RoleDeploy, Name: "genet-deploy",
		InputRef: artifactpath.InputDir("genet-deploy") + "/", TimeoutSeconds: 86400,
	}
	return s, rr
}

func writeDeployState(t *testing.T, s *Scheduler, rr *store.RunnerRun, raw []byte) {
	t.Helper()
	dir := s.runnerDir(rr.TaskID, rr.AttemptNo, rr.Seq, artifactpath.NameForLayout(rr.AttemptNo, rr.InputRef, rr.Name))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deploy-state.json"), raw, 0o640); err != nil {
		t.Fatal(err)
	}
}

// TestDeployTimeoutFailure：部署超窗按最近一份 deploy-state 快照归类
// DEPLOY_BLOCKED(detail.reason=timeout)（execution.md §9.3「超窗」/ ARCHITECTURE §7.4），
// 而不是 RUNNER_TIMEOUT → platformTimeout → Task failed。
func TestDeployTimeoutFailure(t *testing.T) {
	t.Run("deploying 快照 → DEPLOY_BLOCKED(timeout)", func(t *testing.T) {
		s, rr := deployTimeoutScheduler(t)
		writeDeployState(t, s, rr, fixtures.Deploying())
		f := s.deployTimeoutFailure(rr, "watchdog")
		if f == nil || f.Code != domain.CodeDeployBlocked || !f.Retryable {
			t.Fatalf("超窗应归 DEPLOY_BLOCKED（可重试），得到 %+v", f)
		}
		if f.Detail["reason"] != "timeout" || f.Detail["deploy_phase"] != "deploying" {
			t.Errorf("detail = %+v，期望 reason=timeout deploy_phase=deploying", f.Detail)
		}
		if f.Detail["source"] != "watchdog" || f.Detail["timeout_seconds"] != 86400 {
			t.Errorf("detail 应带来源与冻结时限: %+v", f.Detail)
		}
	})

	t.Run("快照已自报 DEPLOY_FAILED → 采纳自报", func(t *testing.T) {
		s, rr := deployTimeoutScheduler(t)
		writeDeployState(t, s, rr, fixtures.CallFailed())
		f := s.deployTimeoutFailure(rr, "executor")
		if f == nil || f.Code != domain.CodeDeployFailed || f.Retryable {
			t.Fatalf("应采纳快照自报的 DEPLOY_FAILED（不可重试），得到 %+v", f)
		}
	})

	t.Run("ready 快照 → nil（回退 RUNNER_TIMEOUT）", func(t *testing.T) {
		s, rr := deployTimeoutScheduler(t)
		writeDeployState(t, s, rr, fixtures.Ready())
		if f := s.deployTimeoutFailure(rr, "watchdog"); f != nil {
			t.Fatalf("部署其实已 ready，不应误判成服务不可用，得到 %+v", f)
		}
	})

	t.Run("无快照 / 坏快照 → nil", func(t *testing.T) {
		s, rr := deployTimeoutScheduler(t)
		if f := s.deployTimeoutFailure(rr, "watchdog"); f != nil {
			t.Fatalf("无快照应返回 nil，得到 %+v", f)
		}
		writeDeployState(t, s, rr, fixtures.Malformed())
		if f := s.deployTimeoutFailure(rr, "watchdog"); f != nil {
			t.Fatalf("坏快照应返回 nil（§9.5 坏文件不判失败），得到 %+v", f)
		}
	})

	t.Run("非 deploy 角色 / 无存储根 → nil", func(t *testing.T) {
		s, rr := deployTimeoutScheduler(t)
		writeDeployState(t, s, rr, fixtures.Deploying())
		rr.Role = domain.RoleClean
		if f := s.deployTimeoutFailure(rr, "watchdog"); f != nil {
			t.Fatalf("clean 超窗不走部署归类，得到 %+v", f)
		}
		rr.Role = domain.RoleDeploy
		s.cfg.StorageRoot = ""
		if f := s.deployTimeoutFailure(rr, "watchdog"); f != nil {
			t.Fatalf("无存储根应返回 nil，得到 %+v", f)
		}
		if f := s.deployTimeoutFailure(nil, "watchdog"); f != nil {
			t.Fatalf("rr=nil 应返回 nil，得到 %+v", f)
		}
	})
}
