// observe.go 是集群侧观测采集（观测功能工作包 B2）：
// 节点 / Pod / PodGroup / Event / Queue，TTL + 单飞 + 退避，子项失败不整体失败。
//
// 形状照抄 internal/k8s/volcano.go（同一套缓存语义，指南 §9），不引 informer；
// Volcano 资源用 dynamic.Interface + unstructured（不引 volcano.sh/apis），
// Pod/Node/Event 用 clientset。依赖方向：快照 DTO 定义在本包，上层反向消费。
//
// 红线（观测指南 §6）：采集不可用 ≠ 空池。任何降级只产出 Available=false +
// 四态 detail（disabled/forbidden/unreachable），绝不渲染成"0 卡/无节点"。
package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// 观测层降级 detail（观测指南 §3.2）。
const (
	ObserveDisabled    = "disabled"    // 配置关闭（AG_OBSERVE_ENABLED=false）
	ObserveForbidden   = "forbidden"   // RBAC 拒绝（缺少只读权限）
	ObserveUnreachable = "unreachable" // 超时 / 连不上 / 其余错误
)

// ObserveOptions 是观测采集的构造参数。
type ObserveOptions struct {
	// Enabled=false 时直接降级 disabled，不打 API。
	Enabled bool
	// Namespaces 是观测的 namespace 列表；空或含 "*" = 全部。**必须包含 Genet 服务
	// 所在 ns**（否则服务侧 Pod/Event 采不到）。Pod/Event 按 it 列表；
	// ClusterRequests 永远全集群口径（红线 #7）。
	Namespaces []string
	// PoolNodeSelector 是池节点的 labelSelector；空 = 自动识别"有加速卡分配量的节点"。
	PoolNodeSelector string
	// ReserveRatio 是算可分配余量时的预留比例（0~0.5；越界取 0，配置层负责报错）。
	ReserveRatio float64
	// EventWindow 是事件回看窗口，默认 30m；窗口外丢弃（红线 #8）。
	EventWindow time.Duration
	// TTL 是快照缓存上限（默认 15s）、Timeout 单次采集超时（默认 10s）、
	// Backoff 连续失败退避（默认 60s）。
	TTL, Timeout, Backoff time.Duration
	// Now 是时钟（测试注入用）；Logger 可为空。
	Now    func() time.Time
	Logger *slog.Logger
}

func (o ObserveOptions) withDefaults() ObserveOptions {
	if o.EventWindow <= 0 {
		o.EventWindow = 30 * time.Minute
	}
	if o.TTL <= 0 {
		o.TTL = 15 * time.Second
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	if o.Backoff <= 0 {
		o.Backoff = 60 * time.Second
	}
	if o.ReserveRatio < 0 || o.ReserveRatio > 0.5 {
		o.ReserveRatio = 0
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

// ConditionInfo 是 Pod / PodGroup condition 的投影（原文透传，不翻译）。
type ConditionInfo struct {
	Type               string     `json:"type"`
	Status             string     `json:"status"`
	Reason             string     `json:"reason"`
	Message            string     `json:"message"`
	LastTransitionTime *time.Time `json:"last_transition_time,omitempty"`
}

// NodeInfo 是池节点投影（allocatable 只留可解析的数值键）。
type NodeInfo struct {
	Name        string            `json:"name"`
	Ready       bool              `json:"ready"`
	Allocatable map[string]int64  `json:"allocatable"`
	Labels      map[string]string `json:"labels,omitempty"`
	Taints      []string          `json:"taints,omitempty"`
}

// PodInfo 是 Pod 投影（阻塞诊断要的字段）。
type PodInfo struct {
	Namespace      string           `json:"namespace"`
	Name           string           `json:"name"`
	Release        string           `json:"release"` // label app.kubernetes.io/instance → release → 空
	NodeName       string           `json:"node_name"`
	Phase          string           `json:"phase"`
	Restarts       int32            `json:"restarts"`
	WaitingReason  string           `json:"waiting_reason,omitempty"`
	WaitingMessage string           `json:"waiting_message,omitempty"`
	Requests       map[string]int64 `json:"requests,omitempty"` // 只留加速卡键（可调度余量用）
	Conditions     []ConditionInfo  `json:"conditions,omitempty"`
	Created        time.Time        `json:"created,omitempty"`
}

// PodGroupInfo 是 Volcano PodGroup 投影。
type PodGroupInfo struct {
	Namespace  string          `json:"namespace"`
	Name       string          `json:"name"`
	Phase      string          `json:"phase"`
	Queue      string          `json:"queue"` // spec.queue 原文（空 = 没写，池过滤时跳过）
	Conditions []ConditionInfo `json:"conditions,omitempty"`
	Created    time.Time       `json:"created,omitempty"`
}

// Reason 是 conditions 逆序取第一个非空 message，回退 reason（Jenkins 口径，§2.8）。
func (g PodGroupInfo) Reason() string {
	for i := len(g.Conditions) - 1; i >= 0; i-- {
		if msg := strings.TrimSpace(g.Conditions[i].Message); msg != "" {
			return msg
		}
	}
	for i := len(g.Conditions) - 1; i >= 0; i-- {
		if r := strings.TrimSpace(g.Conditions[i].Reason); r != "" {
			return r
		}
	}
	return ""
}

// Since 是"卡了多久"的起点：最后一个 condition 的 lastTransitionTime（没有则零值）。
func (g PodGroupInfo) Since() time.Time {
	if len(g.Conditions) == 0 || g.Conditions[len(g.Conditions)-1].LastTransitionTime == nil {
		return g.Created
	}
	return *g.Conditions[len(g.Conditions)-1].LastTransitionTime
}

// EventInfo 是白名单内的 K8s 事件投影。
type EventInfo struct {
	Namespace string    `json:"namespace"`
	Reason    string    `json:"reason"`
	Message   string    `json:"message"`
	Kind      string    `json:"kind"` // involvedObject.kind：Pod / PodGroup
	Object    string    `json:"object"`
	Count     int32     `json:"count"`
	LastTime  time.Time `json:"last_time,omitempty"`
}

// QueueInfo 是 Volcano Queue 投影（配额与已分配，原文量纲不换算）。
type QueueInfo struct {
	Name       string            `json:"name"`
	State      string            `json:"state"`
	Capability map[string]string `json:"capability,omitempty"`
	Allocated  map[string]string `json:"allocated,omitempty"`
}

// ObserveSnapshot 是一次集群观测快照。Available=false 时各列表为空——绝不回放旧值
// （与 Genet 快照同一纪律）。ClusterRequests 为 nil 表示"全集群 Pod 请求量未知"
// （全集群 list 失败），与"已知为 0"区分：余量未知就给 -1，不许虚高（红线 #7）。
type ObserveSnapshot struct {
	Available bool      `json:"available"`
	Detail    *string   `json:"detail"`
	Stale     bool      `json:"stale"`
	At        time.Time `json:"at"`

	Nodes     []NodeInfo     `json:"nodes"`
	Pods      []PodInfo      `json:"pods"`
	PodGroups []PodGroupInfo `json:"pod_groups"`
	Events    []EventInfo    `json:"events"`
	Queues    []QueueInfo    `json:"queues"`

	Namespaces []string `json:"namespaces"` // 实际生效的观测 ns（空 = 全部）
	Selector   string   `json:"selector"`   // 池节点 selector（空 = 自动识别）

	ClusterRequests map[string]int64 `json:"cluster_requests,omitempty"`
}

// Observer 是 B2 的采集器（TTL + 单飞 + 退避）。
type Observer struct {
	cs  kubernetes.Interface
	dyn dynamic.Interface
	opt ObserveOptions

	mu         sync.Mutex
	snap       ObserveSnapshot
	at         time.Time
	loaded     bool
	inflight   chan struct{}
	retryAfter time.Time
	failStreak int
}

// NewObserver 注入现成客户端构造（单测用 fake）。
// cs / dyn 为 nil 不 panic：对应子项降级，其余照常。
func NewObserver(cs kubernetes.Interface, dyn dynamic.Interface, opt ObserveOptions) *Observer {
	return &Observer{cs: cs, dyn: dyn, opt: opt.withDefaults()}
}

// NewObserverFromEnv 按与 executor 相同的凭据链（client.go）构造 clientset + dynamic。
func NewObserverFromEnv(o Options, oo ObserveOptions) (*Observer, error) {
	o = o.withDefaults()
	cfg, err := restConfig(o)
	if err != nil {
		return nil, err
	}
	if o.QPS > 0 {
		cfg.QPS = o.QPS
	}
	if o.Burst > 0 {
		cfg.Burst = o.Burst
	}
	cfg.UserAgent = o.UserAgent
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s: observe clientset: %w", err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s: observe dynamic client: %w", err)
	}
	return NewObserver(cs, dyn, oo), nil
}

// ObserveSnapshot 实现 B2 出口：TTL 命中回缓存；未命中单飞刷新；失败退避。
func (o *Observer) ObserveSnapshot(ctx context.Context) ObserveSnapshot {
	if o == nil {
		return observeUnavailable(ObserveUnreachable, false)
	}
	if !o.opt.Enabled {
		return observeUnavailable(ObserveDisabled, false)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	o.mu.Lock()
	if o.loaded && o.opt.Now().Sub(o.at) < o.opt.TTL {
		snap := o.snap
		o.mu.Unlock()
		return snap
	}
	if o.inflight != nil {
		done := o.inflight
		o.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		o.mu.Lock()
		snap := o.currentLocked()
		o.mu.Unlock()
		return snap
	}
	if !o.retryAfter.IsZero() && o.opt.Now().Before(o.retryAfter) {
		snap := o.currentLocked()
		o.mu.Unlock()
		return snap
	}
	done := make(chan struct{})
	o.inflight = done
	o.mu.Unlock()

	snap, err := o.refresh(ctx)

	o.mu.Lock()
	o.inflight = nil
	wasAvailable := o.loaded && o.snap.Available
	if err != nil && wasAvailable {
		snap.Stale = true
	}
	o.snap = snap
	o.at = o.opt.Now()
	o.loaded = true
	if err != nil {
		o.retryAfter = o.at.Add(o.opt.Backoff)
		o.failStreak++
		if o.failStreak == 1 {
			o.opt.Logger.Warn("K8s 观测快照降级",
				"detail", derefDetail(snap.Detail), "err", err,
				"retry_after", o.opt.Backoff.String())
		}
	} else {
		o.retryAfter = time.Time{}
		o.failStreak = 0
	}
	close(done)
	out := o.snap
	o.mu.Unlock()
	return out
}

func (o *Observer) currentLocked() ObserveSnapshot {
	if o.loaded {
		return o.snap
	}
	return observeUnavailable(ObserveUnreachable, false)
}

// observeUnavailable 是唯一的整体降级出口（空数据 + detail）。
func observeUnavailable(detail string, stale bool) ObserveSnapshot {
	d := detail
	return ObserveSnapshot{
		Available: false, Detail: &d, Stale: stale,
		Nodes: nil, Pods: nil, PodGroups: nil, Events: nil, Queues: nil,
	}
}

// refresh 采集一轮。子项失败只让该子项为空；**全部**子项失败才整体降级
// （观测指南 §3.2 行为要求 3）。Forbidden 单列 detail。
func (o *Observer) refresh(parent context.Context) (ObserveSnapshot, error) {
	ctx, cancel := context.WithTimeout(parent, o.opt.Timeout)
	defer cancel()

	snap := ObserveSnapshot{
		At:         o.opt.Now(),
		Namespaces: o.observedNamespaces(),
		Selector:   o.opt.PoolNodeSelector,
	}
	if o.cs == nil {
		return observeUnavailable(ObserveUnreachable, false),
			errors.New("k8s: observe clientset 未配置")
	}

	var (
		errs      []error
		attempted int
		forbidden bool
	)
	noteErr := func(err error) {
		attempted++
		if err == nil {
			return
		}
		if apierrors.IsForbidden(err) {
			forbidden = true
		}
		errs = append(errs, err)
	}

	// 1) 节点（池口径）。
	nodes, err := o.listPoolNodes(ctx)
	noteErr(err)
	if err == nil {
		snap.Nodes = nodes
	}

	// 2) Pod（观测 ns）。
	pods, err := o.listPods(ctx)
	noteErr(err)
	if err == nil {
		snap.Pods = pods
	}

	// 3) 事件（观测 ns + 白名单 + 时间窗）。
	events, err := o.listEvents(ctx, snap.Namespaces, o.opt.Now())
	noteErr(err)
	if err == nil {
		snap.Events = events
	}

	// 4) Volcano Queue（cluster-scoped；CRD 缺失 → 空列表 + 子项失败）。
	queues, err := o.listQueues(ctx)
	noteErr(err)
	if err == nil {
		snap.Queues = queues
	}

	// 5) PodGroup（观测 ns）。
	groups, err := o.listPodGroups(ctx)
	noteErr(err)
	if err == nil {
		snap.PodGroups = groups
	}

	// 6) ClusterRequests：**全集群** Pod 请求量（红线 #7）。观测 ns = 全部时
	//    复用第 2 步结果；收窄时额外做一次全集群 list——失败就置 nil（余量未知），
	//    绝不拿"只统计观测 ns"的数去算可分配余量（那会虚高）。
	if allNamespaces(snap.Namespaces) {
		if pods != nil {
			snap.ClusterRequests = sumRequests(pods)
		}
	} else {
		crs, cerr := o.listAllPods(ctx)
		if cerr != nil {
			noteErr(cerr)
			snap.ClusterRequests = nil
		} else {
			snap.ClusterRequests = sumRequests(crs)
		}
	}

	if attempted > 0 && len(errs) == attempted {
		detail := ObserveUnreachable
		if forbidden {
			detail = ObserveForbidden
		}
		return observeUnavailable(detail, false),
			fmt.Errorf("k8s: observe 全部子项失败（%d 项）: %w", attempted, errors.Join(errs...))
	}
	snap.Available = true
	return snap, nil
}

// observedNamespaces 归一配置：空 / `*` → nil（全部）。
func (o *Observer) observedNamespaces() []string {
	seen := map[string]struct{}{}
	var out []string
	for _, ns := range o.opt.Namespaces {
		ns = strings.TrimSpace(ns)
		if ns == "" || ns == "*" {
			return nil
		}
		if _, dup := seen[ns]; dup {
			continue
		}
		seen[ns] = struct{}{}
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}

func allNamespaces(ns []string) bool { return len(ns) == 0 }

// listPoolNodes 按 PoolNodeSelector 过滤；selector 为空时自动识别
// "allocatable 里有加速卡（且不是份额键）"的节点。
func (o *Observer) listPoolNodes(ctx context.Context) ([]NodeInfo, error) {
	listOpts := metav1.ListOptions{}
	if sel := strings.TrimSpace(o.opt.PoolNodeSelector); sel != "" {
		listOpts.LabelSelector = sel
	}
	list, err := o.cs.CoreV1().Nodes().List(ctx, listOpts)
	if err != nil {
		return nil, err
	}
	out := make([]NodeInfo, 0, len(list.Items))
	for i := range list.Items {
		n := &list.Items[i]
		info := nodeInfo(n)
		if o.opt.PoolNodeSelector == "" && !isAcceleratorNode(info) {
			continue
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func nodeInfo(n *corev1.Node) NodeInfo {
	info := NodeInfo{
		Name:        n.Name,
		Allocatable: map[string]int64{},
		Labels:      n.Labels,
	}
	for i := range n.Status.Conditions {
		if n.Status.Conditions[i].Type == corev1.NodeReady {
			info.Ready = n.Status.Conditions[i].Status == corev1.ConditionTrue
		}
	}
	for k, v := range n.Status.Allocatable {
		if q, err := resource.ParseQuantity(v.String()); err == nil {
			info.Allocatable[string(k)] = q.Value()
		}
	}
	for _, t := range n.Spec.Taints {
		if t.Value != "" {
			info.Taints = append(info.Taints, t.Key+"="+t.Value+":"+string(t.Effect))
		} else {
			info.Taints = append(info.Taints, t.Key+":"+string(t.Effect))
		}
	}
	return info
}

// isAcceleratorNode 判断节点是否带加速卡分配量（自动识别池节点）。
func isAcceleratorNode(n NodeInfo) bool {
	for k, v := range n.Allocatable {
		if v > 0 && IsAcceleratorResourceKey(k) && !IsShareResourceKey(k) {
			return true
		}
	}
	return false
}

// IsAcceleratorResourceKey / IsShareResourceKey：设备键口径与 Genet 侧一致
// （键名小写含 gpu/ascend/npu；share 键是 Genet 的虚拟份额，节点上不会出现，防御式排除）。
func IsAcceleratorResourceKey(k string) bool {
	lk := strings.ToLower(k)
	return strings.Contains(lk, "gpu") || strings.Contains(lk, "ascend") || strings.Contains(lk, "npu")
}

func IsShareResourceKey(k string) bool {
	lk := strings.ToLower(k)
	return strings.HasPrefix(lk, "genet.io/share-") || strings.Contains(lk, "/share-")
}

// podInfo 投影。Release 归属优先 label app.kubernetes.io/instance，其次 release
// （观测指南 §3.2 行为要求 5）；都没有留空（关联阶段按名字前缀兜底）。
func podInfo(p *corev1.Pod) PodInfo {
	info := PodInfo{
		Namespace: p.Namespace,
		Name:      p.Name,
		NodeName:  p.Spec.NodeName,
		Phase:     string(p.Status.Phase),
		Created:   p.CreationTimestamp.Time.UTC(),
	}
	if info.Release = p.Labels["app.kubernetes.io/instance"]; info.Release == "" {
		info.Release = p.Labels["release"]
	}
	var restarts int32
	for i := range p.Status.ContainerStatuses {
		restarts += p.Status.ContainerStatuses[i].RestartCount
		cs := p.Status.ContainerStatuses[i].State.Waiting
		if cs != nil && info.WaitingReason == "" {
			info.WaitingReason = cs.Reason
			info.WaitingMessage = cs.Message
		}
	}
	info.Restarts = restarts
	for i := range p.Status.Conditions {
		c := p.Status.Conditions[i]
		cond := ConditionInfo{Type: string(c.Type), Status: string(c.Status), Reason: c.Reason, Message: c.Message}
		if !c.LastTransitionTime.IsZero() {
			t := c.LastTransitionTime.UTC()
			cond.LastTransitionTime = &t
		}
		info.Conditions = append(info.Conditions, cond)
	}
	info.Requests = podRequests(p)
	return info
}

// podRequests 累加容器 requests 里**加速卡键**的数量（cpu/memory 不进这里——
// 可调度余量只按设备键算）。
func podRequests(p *corev1.Pod) map[string]int64 {
	out := map[string]int64{}
	for i := range p.Spec.Containers {
		for k, v := range p.Spec.Containers[i].Resources.Requests {
			if !IsAcceleratorResourceKey(string(k)) || IsShareResourceKey(string(k)) {
				continue
			}
			q, err := resource.ParseQuantity(v.String())
			if err != nil {
				continue
			}
			out[string(k)] += q.Value()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sumRequests 全集群口径的按设备累加请求量（红线 #7）。终态 Pod（Succeeded/Failed）
// 不占资源，不计入。
func sumRequests(pods []PodInfo) map[string]int64 {
	out := map[string]int64{}
	for i := range pods {
		if pods[i].Phase == "Succeeded" || pods[i].Phase == "Failed" {
			continue
		}
		for k, v := range pods[i].Requests {
			out[k] += v
		}
	}
	return out
}

// listPods 按观测 ns 列 Pod（空 = 全部一次 list）。
func (o *Observer) listPods(ctx context.Context) ([]PodInfo, error) {
	if allNamespaces(o.observedNamespaces()) {
		return o.listAllPods(ctx)
	}
	var out []PodInfo
	for _, ns := range o.observedNamespaces() {
		list, err := o.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for i := range list.Items {
			out = append(out, podInfo(&list.Items[i]))
		}
	}
	return out, nil
}

func (o *Observer) listAllPods(ctx context.Context) ([]PodInfo, error) {
	list, err := o.cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]PodInfo, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, podInfo(&list.Items[i]))
	}
	return out, nil
}

// observeEventReasons 是事件白名单（观测指南 §3.2 行为要求 1）。
// 不做白名单的话集群全部事件都会进内存（红线 #8）。
var observeEventReasons = map[string]struct{}{
	"FailedScheduling":       {},
	"FailedMount":            {},
	"FailedAttachVolume":     {},
	"FailedCreatePodSandBox": {},
	"Failed":                 {},
	"BackOff":                {},
	"Unhealthy":              {},
	"Evicted":                {},
	"Preempted":              {},
}

// listEvents 收白名单事件：只收 involvedObject.kind ∈ {Pod, PodGroup} 且
// 时间落在 EventWindow 内的。
func (o *Observer) listEvents(ctx context.Context, namespaces []string, now time.Time) ([]EventInfo, error) {
	perNS := func(ns string) ([]EventInfo, error) {
		list, err := o.cs.CoreV1().Events(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		var out []EventInfo
		for i := range list.Items {
			ev := &list.Items[i]
			if _, ok := observeEventReasons[ev.Reason]; !ok {
				continue
			}
			kind := ev.InvolvedObject.Kind
			if kind != "Pod" && kind != "PodGroup" {
				continue
			}
			last := ev.LastTimestamp.Time
			if last.IsZero() {
				last = ev.FirstTimestamp.Time
			}
			if last.IsZero() && !ev.EventTime.IsZero() {
				last = ev.EventTime.Time
			}
			if last.IsZero() || now.Sub(last) > o.opt.EventWindow || last.After(now.Add(time.Minute)) {
				continue
			}
			out = append(out, EventInfo{
				Namespace: ev.Namespace,
				Reason:    ev.Reason,
				Message:   ev.Message,
				Kind:      kind,
				Object:    ev.InvolvedObject.Name,
				Count:     ev.Count,
				LastTime:  last.UTC(),
			})
		}
		return out, nil
	}
	if allNamespaces(namespaces) {
		return perNS("")
	}
	var out []EventInfo
	for _, ns := range namespaces {
		items, err := perNS(ns)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

// listQueues 列 Volcano Queue（cluster-scoped）。
func (o *Observer) listQueues(ctx context.Context) ([]QueueInfo, error) {
	if o.dyn == nil {
		return nil, errors.New("k8s: observe dynamic client 未配置")
	}
	list, err := o.dyn.Resource(VolcanoQueueGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]QueueInfo, 0, len(list.Items))
	for i := range list.Items {
		u := &list.Items[i]
		out = append(out, QueueInfo{
			Name:       u.GetName(),
			State:      nestedString(u, "status", "state"),
			Capability: nestedStringMap(u, "spec", "capability"),
			Allocated:  nestedStringMap(u, "status", "allocated"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// listPodGroups 列观测 ns 的 Volcano PodGroup。
func (o *Observer) listPodGroups(ctx context.Context) ([]PodGroupInfo, error) {
	if o.dyn == nil {
		return nil, errors.New("k8s: observe dynamic client 未配置")
	}
	perNS := func(ns string) ([]PodGroupInfo, error) {
		list, err := o.dyn.Resource(VolcanoPodGroupGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		out := make([]PodGroupInfo, 0, len(list.Items))
		for i := range list.Items {
			out = append(out, observePodGroup(&list.Items[i]))
		}
		return out, nil
	}
	if allNamespaces(o.observedNamespaces()) {
		return perNS("")
	}
	var out []PodGroupInfo
	for _, ns := range o.observedNamespaces() {
		items, err := perNS(ns)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

func observePodGroup(u *unstructured.Unstructured) PodGroupInfo {
	g := PodGroupInfo{
		Namespace: u.GetNamespace(),
		Name:      u.GetName(),
		Phase:     nestedString(u, "status", "phase"),
		Queue:     nestedString(u, "spec", "queue"),
		Created:   u.GetCreationTimestamp().Time.UTC(),
	}
	if conds, ok := conditionsOf(u); ok {
		g.Conditions = conds
	}
	return g
}

// conditionsOf 抽 status.conditions[]（缺字段不是错误）。
func conditionsOf(u *unstructured.Unstructured) ([]ConditionInfo, bool) {
	raw, found, err := unstructured.NestedSlice(u.Object, "status", "conditions")
	if err != nil || !found || len(raw) == 0 {
		return nil, false
	}
	out := make([]ConditionInfo, 0, len(raw))
	for i := range raw {
		m, ok := raw[i].(map[string]any)
		if !ok {
			continue
		}
		cond := ConditionInfo{
			Type:    nestedStringAny(m, "type"),
			Status:  nestedStringAny(m, "status"),
			Reason:  nestedStringAny(m, "reason"),
			Message: nestedStringAny(m, "message"),
		}
		if ts, ok := nestedTime(m, "lastTransitionTime"); ok {
			cond.LastTransitionTime = &ts
		}
		out = append(out, cond)
	}
	return out, true
}

func nestedStringAny(m map[string]any, key string) string {
	if v, ok, _ := unstructured.NestedString(m, key); ok {
		return v
	}
	return ""
}

func nestedTime(m map[string]any, key string) (time.Time, bool) {
	s := nestedStringAny(m, key)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}

func derefDetail(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
