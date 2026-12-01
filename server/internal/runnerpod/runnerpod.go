// Package runnerpod 给出**单个 runner 执行记录对应的 Pod 快照**（#D，用户 2026-12-01：
// 「runner 没就绪时日志区是个 error，应该是 warning + 返回 pod name / 命名空间 / 事件 / 是否阻塞」）。
//
// 定位：日志端点只在「有日志」时才有内容；Pod Pending / 拉镜像 / 调度不上时用户只看到一个
// 红叉。本包把那个空窗期说清楚：Pod 在哪、什么阶段、卡在什么条件上、最近发生了什么事件。
//
// 边界（§6 观测层红线）：**降级是数据不是错误**——K8s 不可达 / 未接线 → 返回 available=false
// 的快照（HTTP 200），绝不 5xx；只有对象不存在才由 API 层判 404。
package runnerpod

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Labels 是 Job / Pod 上定位执行记录的标签（与 executor 渲染的 LabelTask / LabelAttempt /
// LabelRunnerSeq 同名；这里不 import executor，保持 api → runnerpod 的依赖方向干净）。
const (
	LabelTask      = "argus.io/task-id"
	LabelAttempt   = "argus.io/attempt"
	LabelRunnerSeq = "argus.io/runner-seq"
)

// Snapshot 是 GET /tasks/{id}/runners/{seq}/pod 的应答体。
type Snapshot struct {
	// Available=false 表示观测不可用（K8s 未接线 / 不可达 / 权限不足），其余字段为空。
	Available bool `json:"available"`
	// Reason 在 Available=false 时说明原因：disabled | unreachable | forbidden。
	Reason string `json:"reason,omitempty"`
	// Phase 是 Job 对应 Pod 的阶段；没有 Pod（Job 还没建 / 刚提交）时为空串。
	Phase string `json:"phase"`
	// Blocking 在 Pod 卡住时给出**最可能的原因**（用户最关心的那一个）；空串 = 没在卡。
	Blocking string `json:"blocking,omitempty"`
	Pod      *Pod   `json:"pod,omitempty"`
	// Events 是该 Pod 最近的事件（按时间倒序，最多 MaxEvents 条）。
	Events []Event `json:"events"`
}

// Pod 是定位信息（用户拿它去 kubectl describe）。
type Pod struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Node      string `json:"node,omitempty"`
	Ready     bool   `json:"ready"`
	// CreatedAt 是 Pod 创建时间（没有 Pod 时为零值）。
	CreatedAt time.Time `json:"created_at"`
	// QueuedFor 是 Pod 创建至今的时长（秒）—— Pending 超过几分钟就是在排队 / 拉不上镜像。
	QueuedForSeconds int64 `json:"queued_for_seconds"`
	// Containers 是容器等待原因（ImagePullBackOff / ContainerCreating / PodInitializing…）。
	Containers []Container `json:"containers"`
}

// Container 是容器级等待状态。
type Container struct {
	Name   string `json:"name"`
	Ready  bool   `json:"ready"`
	Reason string `json:"reason,omitempty"`
	// RestartCount 累计重启次数。
	RestartCount int32 `json:"restart_count"`
}

// Event 是 K8s 事件的精简投影（只留定位问题要用的）。
type Event struct {
	At      time.Time `json:"at"`
	Reason  string    `json:"reason"`
	Message string    `json:"message"`
	Count   int32     `json:"count"`
	Type    string    `json:"type"`
}

// MaxEvents 是返回事件的上限（最近 N 条）。
const MaxEvents = 20

// MaxEventAge 是事件窗口（只看最近这段时间；太旧的对「现在为什么卡」没帮助）。
const MaxEventAge = 30 * time.Minute

// Source 是 K8s 访问的最小面（实现：client-go；测试用假实现）。
type Source interface {
	// ListPods 按 namespace 列 Pod；labelSelector 可为空。
	ListPods(ctx context.Context, namespace, labelSelector string) ([]corev1.Pod, error)
	// ListEvents 按 namespace 列事件（involvedObject.kind=Pod）。
	ListEvents(ctx context.Context, namespace, labelSelector string) ([]corev1.Event, error)
}

// Observer 产出 Snapshot。
type Observer struct {
	src       Source
	namespace string
	now       func() time.Time
}

// New 构造 Observer。src 为 nil → 永远返回 disabled 快照（api 进程未接 K8s 的部署形态）。
func New(src Source, namespace string) *Observer {
	return &Observer{src: src, namespace: namespace, now: func() time.Time { return time.Now().UTC() }}
}

// SnapshotOf 定位 (taskID, attemptNo, seq) 的 Pod 并产出快照。
// 只读；任何错误都收成 available=false 的快照（不向上抛）。
func (o *Observer) SnapshotOf(ctx context.Context, taskID string, attemptNo, seq int) Snapshot {
	if o == nil || o.src == nil {
		return Snapshot{Available: false, Reason: "disabled", Events: []Event{}}
	}
	now := o.now()
	sel := LabelTask + "=" + taskID + "," + LabelAttempt + "=" + itoa(attemptNo) + "," + LabelRunnerSeq + "=" + itoa(seq)

	pods, err := o.src.ListPods(ctx, o.namespace, sel)
	if err != nil {
		return Snapshot{Available: false, Reason: classifyErr(err), Events: []Event{}}
	}
	snap := Snapshot{Available: true, Events: []Event{}}
	if len(pods) == 0 {
		// Job 还没建 / 刚提交 controller 还没起 Pod：这本身是有效观测（「还没 Pod」≠「观测不到」）
		snap.Phase = ""
		snap.Blocking = "job_not_submitted_or_pod_not_created"
		return snap
	}
	// 同一执行记录正常只有一个 Pod（restartPolicy=Never）；多个就取最新的
	pod := &pods[0]
	for i := range pods {
		if pods[i].CreationTimestamp.Time.After(pod.CreationTimestamp.Time) {
			pod = &pods[i]
		}
	}
	snap.Phase = string(pod.Status.Phase)
	snap.Pod = podOf(pod, now)
	snap.Blocking = blockingOf(pod, now)

	events, err := o.src.ListEvents(ctx, o.namespace, "involvedObject.name="+pod.Name+",involvedObject.kind=Pod")
	if err == nil {
		snap.Events = eventsOf(events, now)
	}
	return snap
}

// Disabled 快照（K8s 未接线）。
func Disabled() Snapshot { return Snapshot{Available: false, Reason: "disabled", Events: []Event{}} }

func podOf(pod *corev1.Pod, now time.Time) *Pod {
	out := &Pod{
		Name:             pod.Name,
		Namespace:        pod.Namespace,
		Node:             pod.Spec.NodeName,
		CreatedAt:        pod.CreationTimestamp.Time.UTC(),
		QueuedForSeconds: int64(now.Sub(pod.CreationTimestamp.Time).Seconds()),
		Containers:       []Container{},
	}
	statuses := make(map[string]corev1.ContainerStatus, len(pod.Status.ContainerStatuses))
	for _, cs := range pod.Status.ContainerStatuses {
		statuses[cs.Name] = cs
	}
	for _, c := range pod.Spec.Containers {
		cs, ok := statuses[c.Name]
		cc := Container{Name: c.Name}
		if ok {
			cc.Ready = cs.Ready
			cc.RestartCount = cs.RestartCount
			if cs.State.Waiting != nil {
				cc.Reason = cs.State.Waiting.Reason
			} else if cs.State.Terminated != nil {
				cc.Reason = cs.State.Terminated.Reason
			}
		}
		out.Containers = append(out.Containers, cc)
		if cs.Ready {
			out.Ready = true
		}
	}
	if !out.Ready && pod.Status.Phase == corev1.PodRunning {
		out.Ready = false
	}
	return out
}

// blockingOf 给出「卡在哪」的一句话：按用户排障的优先级排——容器等待原因 > 调度条件 > 阶段。
func blockingOf(pod *corev1.Pod, now time.Time) string {
	// 1) 容器级等待（最具体：ImagePullBackOff / CreateContainerConfigError / PodInitializing）
	for _, cs := range pod.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" {
			return w.Reason
		}
	}
	// 2) Pending 但没有容器状态 = 还没调度上：看 PodScheduled 条件
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
			if cond.Reason != "" {
				return "unscheduled: " + cond.Reason
			}
			return "unscheduled"
		}
	}
	// 3) 阶段级
	switch pod.Status.Phase {
	case corev1.PodPending:
		return "pending"
	case corev1.PodUnknown:
		return "unknown"
	case "", corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed:
		return ""
	}
	return ""
}

func eventsOf(evs []corev1.Event, now time.Time) []Event {
	out := make([]Event, 0, len(evs))
	for i := range evs {
		ev := &evs[i]
		at := ev.LastTimestamp.Time
		if at.IsZero() {
			at = ev.FirstTimestamp.Time
		}
		if at.IsZero() && !ev.EventTime.IsZero() {
			at = ev.EventTime.Time
		}
		if !at.IsZero() && now.Sub(at) > MaxEventAge {
			continue
		}
		out = append(out, Event{
			At: at.UTC(), Reason: ev.Reason, Message: ev.Message, Count: ev.Count, Type: ev.Type,
		})
	}
	// 最近在前（K8s 返回顺序不保证，必须显式排；稳定排序保住同时间事件的相对顺序）
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if len(out) > MaxEvents {
		out = out[:MaxEvents]
	}
	return out
}
func classifyErr(err error) string {
	s := err.Error()
	if strings.Contains(s, "forbidden") || strings.Contains(s, "403") {
		return "forbidden"
	}
	return "unreachable"
}

func itoa(n int) string { return strconv.Itoa(n) }
