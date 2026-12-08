// Package observe 是观测层的合并与诊断（观测功能工作包 B3）：
// Genet 快照 + K8s 快照 → 池视图 / PodGroup 视图 / 服务视图 / 阻塞面板。
//
// 纯计算：本包不发 HTTP——数据经 Composer 注入的两个快照出口
// （genet.Snapshooter / k8s.Observer）取得；单测直接喂构造好的快照。
// 响应结构即 openapi 契约（观测指南 §4，字段名逐字 snake_case）。
//
// 红线（§6）：降级互不连坐——Genet 不可用但 K8s 可用时，配额/服务清单不可用，
// 阻塞原因照常给；两列数字**不得**互相顶替；未知一律 -1，绝不冒充 0。
package observe

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ucm-system/testplane/server/internal/genet"
	"github.com/ucm-system/testplane/server/internal/k8s"
)

// ErrNotFound 表示观测层确认对象不存在（genet 可用且返回 404、且没有失败记录）。
var ErrNotFound = errors.New("observe: 对象不存在")

// 双源各自的取值来源标签（openapi DeviceSources）。
const (
	SourceGenetQueue  = "genet_queue"
	SourceK8sAlloc    = "k8s_node_allocatable"
	SourceK8sMinusReq = "k8s_node_allocatable_minus_requests"
	SourceK8sRequests = "k8s_node_requests"
	SourceUnknown     = "unknown"
)

// SourceState 是观测双源之一的对外状态（与 genet.SourceState 同形，避免上层
// 直接依赖 genet 的内部结构）。
type SourceState struct {
	Available bool    `json:"available"`
	Detail    *string `json:"detail"`
	Stale     bool    `json:"stale"`
}

// Sources 是响应的公共头：两个源各自的可用性。
type Sources struct {
	Genet SourceState `json:"genet"`
	K8s   SourceState `json:"k8s"`
}

// genetSourceOf 把 genet 快照的状态投影成对外 SourceState。
func genetSourceOf(g genet.Snapshot) SourceState {
	return SourceState{Available: g.Genet.Available, Detail: g.Genet.Detail, Stale: g.Genet.Stale}
}

// k8sSourceOf 把 k8s 快照的状态投影成对外 SourceState。
func k8sSourceOf(s k8s.ObserveSnapshot) SourceState {
	return SourceState{Available: s.Available, Detail: s.Detail, Stale: s.Stale}
}

// ---- 池视图（§4.1）----------------------------------------------------------

type PoolResponse struct {
	GeneratedAt time.Time `json:"generated_at"`
	Sources     Sources   `json:"sources"`
	Pool        Pool      `json:"pool"`
}

type Pool struct {
	Type             string            `json:"type"`
	Queue            string            `json:"queue"`
	QueueState       string            `json:"queue_state"`
	Enabled          bool              `json:"enabled"`
	Scheduler        string            `json:"scheduler"`
	MetricsAvailable bool              `json:"metrics_available"`
	Overused         bool              `json:"overused"`
	QueuePresent     bool              `json:"queue_present"`
	Nodes            PoolNodes         `json:"nodes"`
	Devices          []DeviceView      `json:"devices"`
	DevicesKnown     bool              `json:"devices_known"`
	Workloads        Workloads         `json:"workloads"`
	Allocated        map[string]string `json:"allocated"`
}

type PoolNodes struct {
	Total    int    `json:"total"`
	Ready    int    `json:"ready"`
	Selector string `json:"selector"`
	// SelectorWarning 在未配置池节点 selector（按"带加速卡的节点"自动识别）时给出提示，
	// 已配置则为空。自动识别没有"池"的概念：集群里其它业务、其它卡型的节点一样会被算进来，
	// 物理量与可调度余量随之偏大（现网踩过：8 卡的池显示成 48，还多出一种 GPU）。
	SelectorWarning string   `json:"selector_warning,omitempty"`
	Names           []string `json:"names"` // 最多 10 个（自证 selector 是否圈对了节点）
}

// PoolSelectorAutoDetectWarning 是未配置 AG_K8S_POOL_NODE_SELECTOR 时 PoolNodes.selector_warning
// 的文案（issue #247：带上自动识别到的节点数——让"池被放大了多少"一眼可见，提示可行动）。
func PoolSelectorAutoDetectWarning(totalNodes int) string {
	return fmt.Sprintf("未配置池节点 selector（AG_K8S_POOL_NODE_SELECTOR）：已按「带加速卡的节点」自动识别 %d 台节点，"+
		"集群里其它业务或其它卡型的节点也被算进池，物理量与可调度余量可能偏高；若只需统计某个 Genet 池，"+
		"请显式配置池节点的 labelSelector（observe.k8s.poolNodeSelector）", totalNodes)
}

type DeviceView struct {
	Type        string        `json:"type"`
	Short       string        `json:"short"`
	IsShare     bool          `json:"is_share"`
	Quota       int           `json:"quota"`       // -1 = 未知
	Physical    int           `json:"physical"`    // -1 = 未知
	Allocated   int           `json:"allocated"`   // -1 = 未知
	Schedulable int           `json:"schedulable"` // -1 = 未知 / 池里没有该键
	Overused    bool          `json:"overused"`
	Mismatch    bool          `json:"mismatch"`
	Sources     DeviceSources `json:"sources"`
}

type DeviceSources struct {
	Physical    string `json:"physical"`
	Quota       string `json:"quota"`
	Allocated   string `json:"allocated"`
	Schedulable string `json:"schedulable"`
}

type Workloads struct {
	Genet GenetWorkloadCounts `json:"genet"`
	K8s   K8sWorkloadCounts   `json:"k8s"`
}

// GenetWorkloadCounts 是队列整体口径（queue.*，§2.7 两个口径不得合并）。
type GenetWorkloadCounts struct {
	Running   int `json:"running"`
	Pending   int `json:"pending"`
	Inqueue   int `json:"inqueue"`
	Unknown   int `json:"unknown"`
	Completed int `json:"completed"`
}

// K8sWorkloadCounts 是本池 PodGroup 口径（按池队列过滤；池队列未知时全 -1）。
type K8sWorkloadCounts struct {
	Running int `json:"running"`
	Pending int `json:"pending"`
	Inqueue int `json:"inqueue"`
	Unknown int `json:"unknown"`
}

// ---- PodGroup / 服务 / 阻塞的公共结构（§4.2–4.5）------------------------------

type PGSummary struct {
	Running int `json:"running"`
	Inqueue int `json:"inqueue"`
	Pending int `json:"pending"`
	Unknown int `json:"unknown"`
}

type ConditionView struct {
	Type               string  `json:"type"`
	Status             string  `json:"status"`
	Reason             string  `json:"reason"`
	Message            string  `json:"message"`
	LastTransitionTime *string `json:"last_transition_time,omitempty"`
}

// Blocked 是诊断结论（§3.3 证据链对外统一结构）。
type Blocked struct {
	Layer       string     `json:"layer"`
	Kind        string     `json:"kind"`
	Reason      string     `json:"reason"`
	Source      string     `json:"source"`
	Since       *string    `json:"since,omitempty"`
	Hint        string     `json:"hint"`
	Evidence    []Evidence `json:"evidence"`
	Attribution string     `json:"attribution"`
}

// Evidence 是一条证据原文（source + at + text；原文透传，不翻译）。
type Evidence struct {
	Source string  `json:"source"`
	At     *string `json:"at"`
	Text   string  `json:"text"`
}

// 诊断 layer / kind / source / attribution 枚举（§3.3 逐字）。
const (
	LayerGenetDisabled = "genet_disabled"
	LayerGenetPool     = "genet_pool"
	LayerGenetRelease  = "genet_release"
	LayerVolcanoQueue  = "volcano_queue"
	LayerNodeResource  = "node_resource"
	LayerPod           = "pod"
	LayerUnknown       = "unknown"
)

const (
	KindVolcanoDisabled         = "volcano_disabled"
	KindInstallFailed           = "install_failed"
	KindReleaseFailed           = "release_failed"
	KindEndpointBlocked         = "endpoint_blocked"
	KindEndpointNotReady        = "endpoint_not_ready"
	KindImagePull               = "image_pull"
	KindMountFailed             = "mount_failed"
	KindCrashLoop               = "crash_loop"
	KindInsufficientDevice      = "insufficient_device"
	KindInsufficientCPUMem      = "insufficient_cpu_mem"
	KindTaintOrAffinity         = "taint_or_affinity"
	KindQueueClosed             = "queue_closed"
	KindQueueCapabilityExceeded = "queue_capability_exceeded"
	KindQueueNotFound           = "queue_not_found"
	KindPoolEmpty               = "pool_empty"
	KindUnclassified            = "unclassified"
)

// 证据 source（§3.3 枚举 + "pod"：容器 waiting 状态不是事件，但也是 K8s 一手事实；
// 单列出来比谎称 k8s_event 诚实）。
const (
	EvK8sEvent              = "k8s_event"
	EvPod                   = "pod"
	EvPodgroup              = "podgroup"
	EvGenetPodgroup         = "genet_podgroup"
	EvGenetRelease          = "genet_release"
	EvGenetOperationHistory = "genet_operation_history"
	EvGenetQueue            = "genet_queue"
)

// attribution 枚举：关联不精确必须如实标注（红线 #10）。
const (
	AttrRelease       = "release"
	AttrPodgroup      = "podgroup"
	AttrNamespaceOnly = "namespace_only"
	AttrNone          = "none"
)

// blockedLayerRank 是 /blocked 的排序键（§4.5：layer 顺序，同层保持原序）。
func blockedLayerRank(layer string) int {
	switch layer {
	case LayerGenetDisabled:
		return 0
	case LayerGenetPool:
		return 1
	case LayerGenetRelease:
		return 2
	case LayerVolcanoQueue:
		return 3
	case LayerNodeResource:
		return 4
	case LayerPod:
		return 5
	default:
		return 6
	}
}

// ---- Composer ----------------------------------------------------------------

// GenetSnapshooter 是 Genet 快照出口（实现：*genet.Snapshooter）。
type GenetSnapshooter interface {
	Snapshot(ctx context.Context) genet.Snapshot
}

// K8sSnapshooter 是 K8s 快照出口（实现：*k8s.Observer）。
type K8sSnapshooter interface {
	ObserveSnapshot(ctx context.Context) k8s.ObserveSnapshot
}

// GenetDirect 是服务详情需要的直连出口（不走 20s 快照缓存）。
type GenetDirect interface {
	Release(ctx context.Context, name string) (*genet.Release, error)
	FailedOperationMessage(ctx context.Context, release string) (string, error)
}

// Options 是 Composer 参数。
type Options struct {
	// ReserveRatio 是可调度余量的预留比例（0~0.5，配置层已校验）。
	ReserveRatio float64
	// TaskByRelease 按 release 名反查平台任务（owned_by=argus 判定用）；
	// 反查不到就 external，不要瞎猜（§4.3）。nil = 全部 external。
	TaskByRelease func(ctx context.Context, release string) (string, bool)
	// Now 是时钟（测试注入用）。
	Now func() time.Time
	// BlockedLimit 是 /blocked 的默认返回条数（§4.5 默认 50）。
	BlockedLimit int
}

// Composer 装配两个快照出口并产出四类视图。任一出口为 nil = 该源降级 disabled。
type Composer struct {
	genet  GenetSnapshooter
	k8s    K8sSnapshooter
	direct GenetDirect
	opt    Options
}

func NewComposer(g GenetSnapshooter, k K8sSnapshooter, d GenetDirect, o Options) *Composer {
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	if o.BlockedLimit <= 0 {
		o.BlockedLimit = 50
	}
	return &Composer{genet: g, k8s: k, direct: d, opt: o}
}

// genetSnap 取 Genet 快照（未接线 → disabled 快照）。
func (c *Composer) genetSnap(ctx context.Context) genet.Snapshot {
	if c == nil || c.genet == nil {
		var s genet.Snapshot
		s.PodGroups = []genet.PodGroupSummary{}
		s.Releases = []genet.Release{}
		return s
	}
	return c.genet.Snapshot(ctx)
}

// k8sSnap 取 K8s 快照（未接线 → disabled 快照）。
func (c *Composer) k8sSnap(ctx context.Context) k8s.ObserveSnapshot {
	if c == nil || c.k8s == nil {
		return k8s.NewObserver(nil, nil, k8s.ObserveOptions{Enabled: false}).ObserveSnapshot(ctx)
	}
	return c.k8s.ObserveSnapshot(ctx)
}

func (c *Composer) now() time.Time {
	if c == nil || c.opt.Now == nil {
		return time.Now().UTC()
	}
	return c.opt.Now().UTC()
}

// Pool 实现 GET /api/v1/pool 的数据装配。
func (c *Composer) Pool(ctx context.Context) PoolResponse {
	g := c.genetSnap(ctx)
	k := c.k8sSnap(ctx)
	return BuildPool(g, k, c.opt.ReserveRatio, c.now())
}

// PodGroups 实现 GET /api/v1/podgroups。
func (c *Composer) PodGroups(ctx context.Context) PodGroupsResponse {
	g := c.genetSnap(ctx)
	k := c.k8sSnap(ctx)
	return BuildPodGroups(g, k, c.now())
}

// Services 实现 GET /api/v1/services。
func (c *Composer) Services(ctx context.Context) ServicesResponse {
	g := c.genetSnap(ctx)
	k := c.k8sSnap(ctx)
	return BuildServices(g, k, c.opt.TaskByRelease, c.now())
}

// Service 实现 GET /api/v1/services/{release}（对象不存在 → ErrNotFound）。
func (c *Composer) Service(ctx context.Context, name string) (ServiceDetail, error) {
	g := c.genetSnap(ctx)
	k := c.k8sSnap(ctx)
	return c.buildServiceDetail(ctx, g, k, name)
}

// Blocked 实现 GET /api/v1/blocked。
func (c *Composer) Blocked(ctx context.Context, limit int) BlockedResponse {
	g := c.genetSnap(ctx)
	k := c.k8sSnap(ctx)
	return BuildBlocked(g, k, c.opt.TaskByRelease, limit, c.now())
}

// ---- 池视图构建（§3.3 池视图规则）----------------------------------------------

// BuildPool 纯计算：Genet 设备口径起始，与 K8s 逐键对齐。
func BuildPool(g genet.Snapshot, ks k8s.ObserveSnapshot, reserve float64, now time.Time) PoolResponse {
	pool := Pool{
		Nodes:     PoolNodes{Names: []string{}},
		Devices:   []DeviceView{},
		Allocated: map[string]string{},
		Workloads: Workloads{
			Genet: GenetWorkloadCounts{Running: -1, Pending: -1, Inqueue: -1, Unknown: -1, Completed: -1},
			K8s:   K8sWorkloadCounts{Running: -1, Pending: -1, Inqueue: -1, Unknown: -1},
		},
	}
	resp := PoolResponse{GeneratedAt: now.UTC(), Pool: pool}
	resp.Sources = Sources{Genet: genetSourceOf(g), K8s: k8sSourceOf(ks)}

	// 节点（K8s 池口径；观测层已按 selector / 自动识别过滤）。
	pool.Nodes.Total = len(ks.Nodes)
	pool.Nodes.Selector = ks.Selector
	// 自动识别（selector 为空）不是错误，但必须让人看见它在生效：否则"池"悄悄等于全集群加速卡节点。
	if ks.Selector == "" && ks.Available {
		pool.Nodes.SelectorWarning = PoolSelectorAutoDetectWarning(len(ks.Nodes))
	}
	pool.Nodes.Names = make([]string, 0, min(10, len(ks.Nodes)))
	for i := range ks.Nodes {
		if ks.Nodes[i].Ready {
			pool.Nodes.Ready++
		}
		if len(pool.Nodes.Names) < 10 {
			pool.Nodes.Names = append(pool.Nodes.Names, ks.Nodes[i].Name)
		}
	}
	pool.Nodes.Names = append([]string{}, pool.Nodes.Names...)

	// K8s 侧每个键的物理总量与"是否有节点带该键"。
	k8sPhysical := map[string]int64{}
	k8sHasKey := map[string]bool{}
	for i := range ks.Nodes {
		for key, v := range ks.Nodes[i].Allocatable {
			if !k8s.IsAcceleratorResourceKey(key) || k8s.IsShareResourceKey(key) {
				continue
			}
			k8sPhysical[key] += v
			if v > 0 {
				k8sHasKey[key] = true
			}
		}
	}

	overused := false
	if q := g.Queue; q != nil && q.Queue != nil {
		pool.Type = q.PoolType
		if pool.Queue == "" {
			pool.Queue = q.Queue.Name
		}
		pool.QueueState = q.Queue.State
		pool.Overused = q.Queue.Overused != nil && *q.Queue.Overused
		overused = pool.Overused
		pool.QueuePresent = true
	}
	if q := g.Queue; q != nil {
		pool.Queue = firstNonEmpty(pool.Queue, q.QueueName)
		pool.Type = firstNonEmpty(pool.Type, q.PoolType)
		pool.Scheduler = q.SchedulerName
		pool.Enabled = q.Enabled != nil && *q.Enabled
		pool.MetricsAvailable = q.MetricsAvailable != nil && *q.MetricsAvailable
	}

	// devices：Genet 起始，K8s 对齐（§3.3）。
	genetDevices, genetKnown := genet.DevicesFromQueue(queueOf(g))
	seen := map[string]int{}
	for _, d := range genetDevices {
		dv := DeviceView{
			Type: d.Type, Short: d.Short, IsShare: d.IsShare,
			Quota: d.Quota, Physical: d.Physical, Allocated: d.Allocated,
			Overused: overused,
			Sources: DeviceSources{
				Physical:  sourceOrUnknown(d.Physical >= 0, SourceGenetQueue),
				Quota:     sourceOrUnknown(d.Quota >= 0, SourceGenetQueue),
				Allocated: sourceOrUnknown(d.Allocated >= 0, SourceGenetQueue),
			},
		}
		if dv.Sources.Physical == SourceGenetQueue && k8sHasKey[d.Type] {
			// 两边都有物理口径：不等 → mismatch，两个数都保留（§3.3 / 验收 7.2-6）。
			if int64(d.Physical) != k8sPhysical[d.Type] {
				dv.Mismatch = true
			}
		}
		if dv.Sources.Physical == SourceUnknown && k8sHasKey[d.Type] {
			// Genet 没给 physical（池空 omitempty，红线 #3）→ 用 K8s 填充并标注来源。
			dv.Physical = int(k8sPhysical[d.Type])
			dv.Sources.Physical = SourceK8sAlloc
		}
		if dv.Sources.Allocated == SourceUnknown && k8sHasKey[d.Type] && ks.ClusterRequests != nil {
			// Genet 的 allocated 表只列**已占用**的键（Volcano CRD 原样透传），池空闲时
			// 加速卡键整个缺席——缺键在这里是 0 不是未知（issue #241：同瓦片上物理/
			// 配额/可调度全已知、唯独已分配未知，且可调度恰由 K8s requests 推得）。
			// 与上面 Physical 的回退对称：用 K8s Σ requests 填充并标注来源；
			// 整张 allocated 表缺失 / queue 为 null 仍是 -1（Genet 降级 ≠ 0，红线 #1）。
			dv.Allocated = int(ks.ClusterRequests[d.Type])
			dv.Sources.Allocated = SourceK8sRequests
		}
		if !d.IsShare {
			fillSchedulable(&dv, k8sPhysical, k8sHasKey, ks.ClusterRequests, reserve)
		} else {
			// 份额键是 Genet 的虚拟资源，K8s 侧没有对应 allocatable——不适用。
			dv.Schedulable = -1
			dv.Sources.Schedulable = SourceUnknown
		}
		seen[d.Type] = len(pool.Devices)
		pool.Devices = append(pool.Devices, dv)
	}

	// K8s 独有的加速卡键也要补进 devices（否则会漏掉 nvidia.com/gpu，§3.3）。
	for _, key := range sortedKeys(k8sHasKey) {
		if _, ok := seen[key]; ok {
			continue
		}
		dv := DeviceView{
			Type: key, Short: genet.ShortName(key), IsShare: false,
			Quota: -1, Physical: -1, Allocated: -1,
			Sources: DeviceSources{
				Physical:  SourceUnknown,
				Quota:     SourceUnknown,
				Allocated: SourceUnknown,
			},
		}
		fillSchedulable(&dv, k8sPhysical, k8sHasKey, ks.ClusterRequests, reserve)
		// K8s 独有键：物理来自 K8s。
		dv.Physical = int(k8sPhysical[key])
		dv.Sources.Physical = SourceK8sAlloc
		pool.Devices = append(pool.Devices, dv)
	}
	sortDeviceViews(pool.Devices)
	pool.DevicesKnown = len(pool.Devices) > 0 || genetKnown

	// workloads：两个口径分开（§2.7 红线 #5/#6）。
	if q := g.Queue; q != nil && q.Queue != nil {
		pool.Workloads.Genet = GenetWorkloadCounts{
			Running: int(q.Queue.Running), Pending: int(q.Queue.Pending),
			Inqueue: int(q.Queue.Inqueue), Unknown: int(q.Queue.Unknown),
			Completed: int(q.Queue.Completed),
		}
	}
	if poolQueue := poolQueueName(g); poolQueue != "" {
		kc := K8sWorkloadCounts{}
		for i := range ks.PodGroups {
			pg := ks.PodGroups[i]
			if pg.Queue == "" || pg.Queue != poolQueue {
				continue // 红线 #6：不按池队列过滤会把集群其它业务算进池负载
			}
			switch pg.Phase {
			case "Running":
				kc.Running++
			case "Inqueue":
				kc.Inqueue++
			case "Pending":
				kc.Pending++
			default:
				kc.Unknown++
			}
		}
		pool.Workloads.K8s = kc
	}

	// allocated 展示（cpu/memory 等非加速卡键，原文透传）。
	if q := g.Queue; q != nil && q.Queue != nil {
		for k, v := range q.Queue.Allocated {
			if !genet.IsAcceleratorKey(k) {
				pool.Allocated[k] = v
			}
		}
	}

	resp.Pool = pool
	return resp
}

// fillSchedulable 计算可调度余量：allocatable − 全集群请求 − floor(allocatable×reserve)，
// 下限 0；池里（K8s 节点）没有该键 → -1；全集群请求量未知（requests=nil，
// 全集群 Pod list 失败）→ -1——绝不拿"只统计观测 ns"的数算余量（红线 #7）。
func fillSchedulable(dv *DeviceView, k8sPhysical map[string]int64, k8sHasKey map[string]bool,
	requests map[string]int64, reserve float64) {
	if !k8sHasKey[dv.Type] || requests == nil {
		dv.Schedulable = -1
		dv.Sources.Schedulable = SourceUnknown
		return
	}
	alloc := k8sPhysical[dv.Type]
	sched := alloc - requests[dv.Type] - int64(float64(alloc)*reserve)
	if sched < 0 {
		sched = 0
	}
	dv.Schedulable = int(sched)
	dv.Sources.Schedulable = SourceK8sMinusReq
}

func sourceOrUnknown(ok bool, src string) string {
	if ok {
		return src
	}
	return SourceUnknown
}

func queueOf(g genet.Snapshot) *genet.Queue {
	if g.Queue == nil {
		return nil
	}
	return g.Queue.Queue
}

// poolQueueName 是"池队列名"（Genet 的 queueName；queue 对象未创建时也给——
// PodGroup 过滤需要它）。Genet 不可用返回 ""。
func poolQueueName(g genet.Snapshot) string {
	if g.Queue == nil {
		return ""
	}
	name := g.Queue.QueueName
	if g.Queue.Queue != nil {
		name = firstNonEmpty(name, g.Queue.Queue.Name)
	}
	return strings.TrimSpace(name)
}

// sortDeviceViews 与 genet.SortDevices 同一排序规则：物理键在前、份额键在后，
// 然后按 type 字典序（§3.1 硬性要求）。
func sortDeviceViews(ds []DeviceView) {
	sort.SliceStable(ds, func(i, j int) bool {
		if ds[i].IsShare != ds[j].IsShare {
			return !ds[i].IsShare
		}
		return ds[i].Type < ds[j].Type
	})
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
