package runnerpod

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeSource struct {
	pods   []corev1.Pod
	events []corev1.Event
	err    error
}

func (f *fakeSource) ListPods(context.Context, string, string) ([]corev1.Pod, error) {
	return f.pods, f.err
}
func (f *fakeSource) ListEvents(context.Context, string, string) ([]corev1.Event, error) {
	return f.events, nil
}

func pendingPod(waitingReason string, createdAgo time.Duration) corev1.Pod {
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "argus-t-1-1-3-abcde", Namespace: "argus",
			CreationTimestamp: metav1.NewTime(time.Now().Add(-createdAgo)),
		},
		Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "runner"}}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodPending,
			Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}},
		},
	}
	if waitingReason != "" {
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: "runner", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waitingReason}},
		}}
	}
	return pod
}

func TestDisabledWhenNoSource(t *testing.T) {
	o := New(nil, "argus")
	s := o.SnapshotOf(context.Background(), "t-1", 1, 3)
	if s.Available || s.Reason != "disabled" {
		t.Fatalf("无 Source 应 disabled: %+v", s)
	}
	var nilOb *Observer
	if nilOb.SnapshotOf(context.Background(), "t-1", 1, 3).Available {
		t.Fatal("nil Observer 也应 disabled（不 panic）")
	}
}

func TestUnreachableIsDataNotError(t *testing.T) {
	o := New(&fakeSource{err: errors.New("dial tcp: i/o timeout")}, "argus")
	s := o.SnapshotOf(context.Background(), "t-1", 1, 3)
	if s.Available || s.Reason != "unreachable" {
		t.Fatalf("K8s 不可达应 available=false reason=unreachable: %+v", s)
	}
	o2 := New(&fakeSource{err: errors.New("pods is forbidden: User cannot list")}, "argus")
	if r := o2.SnapshotOf(context.Background(), "t-1", 1, 3).Reason; r != "forbidden" {
		t.Fatalf("403 应 reason=forbidden: %q", r)
	}
}

func TestNoPodYetIsAvailable(t *testing.T) {
	o := New(&fakeSource{}, "argus")
	s := o.SnapshotOf(context.Background(), "t-1", 1, 3)
	if !s.Available || s.Pod != nil || s.Phase != "" {
		t.Fatalf("没 Pod 也是有效观测: %+v", s)
	}
	if s.Blocking != "job_not_submitted_or_pod_not_created" {
		t.Fatalf("blocking = %q", s.Blocking)
	}
}

func TestBlockingPriority(t *testing.T) {
	cases := []struct {
		name string
		pod  corev1.Pod
		want string
	}{
		{"容器等待原因最优先", pendingPod("ImagePullBackOff", time.Minute), "ImagePullBackOff"},
		{"PodInitializing 也算", pendingPod("PodInitializing", 10*time.Second), "PodInitializing"},
		{"Pending 无容器状态 = 还没调度", pendingPod("", 30*time.Second), "pending"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := New(&fakeSource{pods: []corev1.Pod{c.pod}}, "argus")
			s := o.SnapshotOf(context.Background(), "t-1", 1, 3)
			if s.Blocking != c.want {
				t.Fatalf("blocking = %q, want %q", s.Blocking, c.want)
			}
			if s.Phase != "Pending" {
				t.Fatalf("phase = %q", s.Phase)
			}
			if s.Pod == nil || s.Pod.Name != "argus-t-1-1-3-abcde" || s.Pod.Namespace != "argus" || s.Pod.Node != "node-1" {
				t.Fatalf("pod 定位信息缺失: %+v", s.Pod)
			}
		})
	}
}

func TestUnscheduledCondition(t *testing.T) {
	pod := pendingPod("", time.Minute)
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}
	o := New(&fakeSource{pods: []corev1.Pod{pod}}, "argus")
	if got := o.SnapshotOf(context.Background(), "t-1", 1, 3).Blocking; got != "unscheduled: Unschedulable" {
		t.Fatalf("blocking = %q", got)
	}
}

func TestRunningReadyHasNoBlocking(t *testing.T) {
	pod := pendingPod("", time.Minute)
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "runner", Ready: true, RestartCount: 2}}
	o := New(&fakeSource{pods: []corev1.Pod{pod}}, "argus")
	s := o.SnapshotOf(context.Background(), "t-1", 1, 3)
	if s.Blocking != "" {
		t.Fatalf("Running+Ready 不该报 blocking: %q", s.Blocking)
	}
	if s.Pod == nil || !s.Pod.Ready || len(s.Pod.Containers) != 1 || s.Pod.Containers[0].RestartCount != 2 {
		t.Fatalf("容器状态缺失: %+v", s.Pod)
	}
}

func TestEventsNewestFirstAndCapped(t *testing.T) {
	now := time.Now()
	var evs []corev1.Event
	for i := 0; i < MaxEvents+5; i++ {
		evs = append(evs, corev1.Event{
			Reason: "Pulling", Message: "msg", Count: 1, Type: "Normal",
			LastTimestamp: metav1.NewTime(now.Add(-time.Duration(i) * time.Second)),
		})
	}
	// 一条太旧的（窗口外）必须被滤掉
	evs = append(evs, corev1.Event{Reason: "Scheduled", LastTimestamp: metav1.NewTime(now.Add(-MaxEventAge - time.Minute))})
	o := New(&fakeSource{pods: []corev1.Pod{pendingPod("", time.Second)}, events: evs}, "argus")
	s := o.SnapshotOf(context.Background(), "t-1", 1, 3)
	if len(s.Events) != MaxEvents {
		t.Fatalf("events = %d, want %d", len(s.Events), MaxEvents)
	}
	if s.Events[0].Reason != "Pulling" || !s.Events[0].At.After(s.Events[1].At) {
		t.Fatalf("应按时间倒序: %+v", s.Events[:2])
	}
	for _, e := range s.Events {
		if e.Reason == "Scheduled" {
			t.Fatal("窗口外的旧事件不该出现")
		}
	}
}
