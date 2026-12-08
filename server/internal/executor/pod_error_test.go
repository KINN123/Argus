package executor

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// TestPodErrorClassification 是票 #22 的验收：
//   - Evicted / OOMKilled → EXECUTOR_POD_ERROR，且 K8s 原文原因保留；
//   - Unschedulable **不许**判失败（仍留排队态：classifyOutcome 返回 terminal=false）。
func TestPodErrorClassification(t *testing.T) {
	t.Run("evicted → EXECUTOR_POD_ERROR", func(t *testing.T) {
		pod := &corev1.Pod{Status: corev1.PodStatus{
			Phase:  corev1.PodFailed,
			Reason: "Evicted",
			ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					ExitCode: 137, Reason: "Evicted", Message: "The node was low on resource: memory.",
				}},
			}},
		}}
		out, terminal := classifyOutcome(nil, pod, time.Unix(1_700_000_000, 0))
		if !terminal {
			t.Fatal("Evicted 必须判终态")
		}
		if code := OutcomeCode(*out); code != CodeExecutorPodError {
			t.Fatalf("code = %q, 期望 %s", code, CodeExecutorPodError)
		}
		if out.K8sReason != "Evicted" {
			t.Fatalf("K8sReason = %q, 期望 Evicted", out.K8sReason)
		}
		if out.Phase != PhaseFailed {
			t.Fatalf("phase = %q, 期望 failed", out.Phase)
		}
	})

	t.Run("oomkilled → EXECUTOR_POD_ERROR", func(t *testing.T) {
		pod := &corev1.Pod{Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					ExitCode: 137, Reason: "OOMKilled",
				}},
			}},
		}}
		out, terminal := classifyOutcome(nil, pod, time.Unix(1_700_000_000, 0))
		if !terminal || OutcomeCode(*out) != CodeExecutorPodError {
			t.Fatalf("out = %+v code=%q", out, OutcomeCode(*out))
		}
		if out.K8sReason != "OOMKilled" {
			t.Fatalf("K8sReason = %q", out.K8sReason)
		}
	})

	t.Run("unschedulable 不判失败", func(t *testing.T) {
		pod := &corev1.Pod{Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:    corev1.PodScheduled,
				Status:  corev1.ConditionFalse,
				Reason:  "Unschedulable",
				Message: "0/3 nodes are available: 3 Insufficient nvidia.com/gpu.",
			}},
		}}
		if out, terminal := classifyOutcome(nil, pod, time.Unix(1_700_000_000, 0)); terminal {
			t.Fatalf("Unschedulable 必须留排队态，却判了终态: %+v", out)
		}
	})

	t.Run("runner 自身非零退出仍归 RUNNER_NONZERO_EXIT", func(t *testing.T) {
		pod := &corev1.Pod{Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					ExitCode: 1, Reason: "Error",
				}},
			}},
		}}
		out, terminal := classifyOutcome(nil, pod, time.Unix(1_700_000_000, 0))
		if !terminal || OutcomeCode(*out) != CodeRunnerNonZeroExit {
			t.Fatalf("out = %+v code=%q（不应被 Pod 错误码吞掉）", out, OutcomeCode(*out))
		}
	})
}

// issue #256：容器从未启动（节点侧 containerd 故障）→ EXECUTOR_POD_ERROR（可重试），
// 不再按非零退出码误归 RUNNER_NONZERO_EXIT（不可重试、引去查 runner）。
func TestPodErrorNeverStarted(t *testing.T) {
	t.Run("starterror → EXECUTOR_POD_ERROR", func(t *testing.T) {
		pod := &corev1.Pod{Status: corev1.PodStatus{
			Phase: corev1.PodFailed,
			ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					ExitCode: 128, Reason: "StartError",
					Message: "failed to create containerd task: OCI runtime create failed: unable to freeze: unknown",
				}},
			}},
		}}
		out, terminal := classifyOutcome(nil, pod, time.Unix(1_700_000_000, 0))
		if !terminal {
			t.Fatal("StartError 必须判终态")
		}
		if code := OutcomeCode(*out); code != CodeExecutorPodError {
			t.Fatalf("code = %q, 期望 %s（不可误归 RUNNER_NONZERO_EXIT）", code, CodeExecutorPodError)
		}
		if out.K8sReason != "StartError" {
			t.Fatalf("K8sReason = %q", out.K8sReason)
		}
		if !strings.Contains(out.Message, "unable to freeze") {
			t.Fatalf("message 应保留 runtime 原文: %q", out.Message)
		}
	})

	t.Run("createContainerError / runContainerError → EXECUTOR_POD_ERROR", func(t *testing.T) {
		for _, reason := range []string{"CreateContainerError", "RunContainerError"} {
			pod := &corev1.Pod{Status: corev1.PodStatus{
				ContainerStatuses: []corev1.ContainerStatus{{
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 128, Reason: reason,
					}},
				}},
			}}
			out, terminal := classifyOutcome(nil, pod, time.Unix(1_700_000_000, 0))
			if !terminal || OutcomeCode(*out) != CodeExecutorPodError {
				t.Fatalf("%s: out = %+v code=%q", reason, out, OutcomeCode(*out))
			}
		}
	})
}
