package k8s

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// ---- 测试脚手架 ----------------------------------------------------------

func npuNode(name string, cards int64) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				"huawei.com/Ascend910": *resource.NewQuantity(cards, resource.DecimalSI),
				"cpu":                  resource.MustParse("96"),
			},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

func gpuNode(name string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("8")},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

func plainNode(name string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{"cpu": resource.MustParse("16")},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

func pod(ns, name, release, node, phase string, gpuReq int64, waiting string) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns, Name: name,
			Labels: map[string]string{"app.kubernetes.io/instance": release},
		},
		Spec: corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{
			Phase:             corev1.PodPhase(phase),
			ContainerStatuses: []corev1.ContainerStatus{{RestartCount: 2}},
		},
	}
	if waiting != "" {
		p.Status.ContainerStatuses[0].State = corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: waiting, Message: "wait-" + waiting},
		}
	}
	if gpuReq > 0 {
		p.Spec.Containers = []corev1.Container{{
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					"huawei.com/Ascend910": *resource.NewQuantity(gpuReq, resource.DecimalSI),
				},
			},
		}}
	}
	return p
}

var eventSeq int

func event(ns, reason, kind, object, message string, at time.Time) *corev1.Event {
	eventSeq++
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: ns, Name: reason + "-" + object + "-" + itoa(eventSeq)},
		Reason:         reason,
		Message:        message,
		Count:          3,
		LastTimestamp:  metav1.Time{Time: at},
		InvolvedObject: corev1.ObjectReference{Kind: kind, Name: object},
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// ---- 正常路径 ------------------------------------------------------------

// TestObserve_BasicCollection 覆盖：节点自动识别、Pod/PG/事件投影、
// 事件白名单 + 时间窗（红线 #8）、ClusterRequests 全集群口径（红线 #7）。
func TestObserve_BasicCollection(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pgQwen := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": VolcanoAPIGroup + "/" + VolcanoAPIVersion,
		"kind":       "PodGroup",
		"metadata":   map[string]any{"name": "qwen-pg", "namespace": "genet-xl"},
		"spec":       map[string]any{"queue": "genet-exclusive"},
		"status": map[string]any{
			"phase": "Inqueue",
			"conditions": []any{map[string]any{
				"type": "Unschedulable", "status": "True",
				"message":            "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910.",
				"lastTransitionTime": now.Add(-5 * time.Minute).UTC().Format(time.RFC3339),
			}},
		},
	}}
	cs := clientfake.NewSimpleClientset(
		npuNode("npu-1", 8), npuNode("npu-2", 8), gpuNode("gpu-1"), plainNode("master-1"),
		pod("genet-xl", "qwen-engine-0", "qwen3-32b-abc12", "", "Pending", 8, "ContainerCreating"),
		pod("argus", "argus-job-xyz", "argus", "npu-1", "Running", 1, ""),
		event("genet-xl", "FailedScheduling", "Pod", "qwen-engine-0",
			"0/8 nodes are available: 8 Insufficient huawei.com/Ascend910.", now.Add(-2*time.Minute)),
		event("genet-xl", "Unrelated", "Pod", "qwen-engine-0", "无关事件", now.Add(-2*time.Minute)),
		event("genet-xl", "FailedMount", "Pod", "old-pod", "太老的事件", now.Add(-2*time.Hour)),
	)
	dyn := fakeVolcanoClient(pgQwen)
	o := NewObserver(cs, dyn, ObserveOptions{Enabled: true, Now: func() time.Time { return now }})

	snap := o.ObserveSnapshot(context.Background())
	if !snap.Available {
		t.Fatalf("期望可用，detail=%v", snap.Detail)
	}
	// 节点自动识别：npu×2 + gpu×1，master 没有加速卡 → 排除。
	if len(snap.Nodes) != 3 {
		t.Fatalf("nodes = %d，期望 3（自动识别带加速卡的节点）", len(snap.Nodes))
	}
	if snap.Nodes[0].Name != "gpu-1" || snap.Nodes[0].Allocatable["nvidia.com/gpu"] != 8 {
		t.Fatalf("首个节点错误: %+v", snap.Nodes[0])
	}
	if !snap.Nodes[0].Ready {
		t.Fatal("Ready 应为 true")
	}

	// Pod 投影。
	var qwen *PodInfo
	for i := range snap.Pods {
		if snap.Pods[i].Name == "qwen-engine-0" {
			qwen = &snap.Pods[i]
		}
	}
	if qwen == nil {
		t.Fatalf("缺 qwen-engine-0: %+v", snap.Pods)
	}
	if qwen.Release != "qwen3-32b-abc12" || qwen.Phase != "Pending" || qwen.Restarts != 2 {
		t.Fatalf("Pod 投影错误: %+v", qwen)
	}
	if qwen.WaitingReason != "ContainerCreating" || qwen.WaitingMessage != "wait-ContainerCreating" {
		t.Fatalf("waiting 投影错误: %+v", qwen)
	}
	if qwen.Requests["huawei.com/Ascend910"] != 8 {
		t.Fatalf("requests 应含加速卡 8: %+v", qwen.Requests)
	}

	// 事件白名单 + 时间窗：FailedScheduling 收，Unrelated/超窗丢（红线 #8）。
	if len(snap.Events) != 1 || snap.Events[0].Reason != "FailedScheduling" {
		t.Fatalf("events = %+v，期望只收 1 条 FailedScheduling", snap.Events)
	}
	if snap.Events[0].Count != 3 || snap.Events[0].Object != "qwen-engine-0" {
		t.Fatalf("事件投影错误: %+v", snap.Events[0])
	}

	// PodGroup（观测 ns = 全部时按 namespace="" 一次 list）。
	if len(snap.PodGroups) != 1 {
		t.Fatalf("pod_groups = %d，期望 1（fake 里只有 qwen-pg）", len(snap.PodGroups))
	}
	pg := snap.PodGroups[0]
	if pg.Queue != "genet-exclusive" || pg.Phase != "Inqueue" {
		t.Fatalf("PodGroup 投影错误: %+v", pg)
	}
	if got := pg.Reason(); got != "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910." {
		t.Fatalf("Reason = %q", got)
	}
	wantSince := pg.Conditions[len(pg.Conditions)-1].LastTransitionTime.UTC()
	if !pg.Since().Equal(wantSince) {
		t.Fatalf("Since 应取最后一个 condition 的 lastTransitionTime: %v", pg.Since())
	}

	// ClusterRequests 全集群口径：genet-xl 的 8 + argus 的 1 = 9（红线 #7）。
	if snap.ClusterRequests["huawei.com/Ascend910"] != 9 {
		t.Fatalf("ClusterRequests = %+v，期望 Ascend910=9", snap.ClusterRequests)
	}
}

// 观测 ns 收窄时：Pod/PG/Event 只看观测 ns，ClusterRequests 仍全集群（红线 #7）。
func TestObserve_NarrowNamespacesKeepClusterRequests(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pg1 := podGroupObject("qwen-pg", "genet-xl", "genet-exclusive", "Inqueue", now, "", "")
	pg2 := podGroupObject("job-pg", "other-ns", "default", "Pending", now, "", "")
	cs := clientfake.NewSimpleClientset(
		npuNode("npu-1", 8),
		pod("genet-xl", "qwen-engine-0", "qwen", "", "Pending", 8, ""),
		pod("argus", "argus-job-xyz", "argus", "npu-1", "Running", 4, ""),
	)
	dyn := fakeVolcanoClient(pg1, pg2)
	o := NewObserver(cs, dyn, ObserveOptions{
		Enabled: true, Namespaces: []string{"genet-xl"}, Now: func() time.Time { return now },
	})
	snap := o.ObserveSnapshot(context.Background())
	if !snap.Available {
		t.Fatalf("期望可用: %+v", snap)
	}
	if len(snap.Namespaces) != 1 || snap.Namespaces[0] != "genet-xl" {
		t.Fatalf("namespaces = %v", snap.Namespaces)
	}
	// Pod 只看 genet-xl。
	for _, p := range snap.Pods {
		if p.Namespace == "argus" {
			t.Fatalf("观测 ns 收窄后不应含 argus 的 Pod: %+v", p)
		}
	}
	if len(snap.Pods) != 1 {
		t.Fatalf("pods = %d，期望 1", len(snap.Pods))
	}
	// ClusterRequests 必须包含 argus ns 的 4 张卡。
	if snap.ClusterRequests["huawei.com/Ascend910"] != 12 {
		t.Fatalf("ClusterRequests = %+v，期望 8+4=12（全集群口径）", snap.ClusterRequests)
	}
}

// 子项失败不整体失败（观测指南 §3.2 行为要求 3）；Pod 采不到时 ClusterRequests
// 置 nil（余量未知，不许虚高）。
func TestObserve_SubItemFailureKeepsAvailable(t *testing.T) {
	now := time.Now().UTC()
	cs := clientfake.NewSimpleClientset(npuNode("npu-1", 8), npuNode("npu-2", 8))
	dyn := fakeVolcanoClient(podGroupObject("pg", "ns", "q", "Pending", now, "", ""))
	cs.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	o := NewObserver(cs, dyn, ObserveOptions{Enabled: true, Now: func() time.Time { return now }})
	snap := o.ObserveSnapshot(context.Background())
	if !snap.Available {
		t.Fatalf("单点失败不应整体降级: %+v", snap)
	}
	if snap.Pods != nil {
		t.Fatal("失败的子项应为空")
	}
	if len(snap.Nodes) != 2 || len(snap.PodGroups) != 1 {
		t.Fatalf("其余子项照常: nodes=%d pgs=%d", len(snap.Nodes), len(snap.PodGroups))
	}
	if snap.ClusterRequests != nil {
		t.Fatalf("Pod 采不到时 ClusterRequests 应为 nil，得到 %+v", snap.ClusterRequests)
	}
}

// 全部子项失败 → 整体降级；RBAC 拒绝 → detail=forbidden。
func TestObserve_AllFailedDegrades(t *testing.T) {
	now := time.Now().UTC()
	cs := clientfake.NewSimpleClientset()
	dyn := fakeVolcanoClient()
	forbidden := apierrors.NewForbidden(schema.GroupResource{Group: "", Resource: "pods"}, "", errors.New("rbac"))
	cs.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden
	})
	dyn.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden
	})
	o := NewObserver(cs, dyn, ObserveOptions{Enabled: true, Now: func() time.Time { return now }})
	snap := o.ObserveSnapshot(context.Background())
	if snap.Available {
		t.Fatal("全部子项失败应整体降级")
	}
	if snap.Detail == nil || *snap.Detail != ObserveForbidden {
		t.Fatalf("detail = %v，期望 forbidden", snap.Detail)
	}
	if snap.Nodes != nil || snap.Pods != nil || snap.PodGroups != nil {
		t.Fatal("降级时不携带旧数据")
	}
}

func TestObserve_Disabled(t *testing.T) {
	o := NewObserver(nil, nil, ObserveOptions{Enabled: false})
	snap := o.ObserveSnapshot(context.Background())
	if snap.Available || snap.Detail == nil || *snap.Detail != ObserveDisabled {
		t.Fatalf("disabled: %+v", snap)
	}
}
