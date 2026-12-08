package observe

import (
	"strings"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/genet"
	"github.com/ucm-system/testplane/server/internal/k8s"
)

// §7.1 表驱动 + §3.3 池视图规则。

func fixtureGenet() genet.Snapshot {
	enabled := true
	overused := false
	return genet.Snapshot{
		Genet: genet.SourceState{Available: true},
		Queue: &genet.QueueResponse{
			Enabled:          &enabled,
			SchedulerName:    "volcano",
			MetricsAvailable: &enabled,
			PoolType:         "exclusive",
			QueueName:        "genet-exclusive",
			Queue: &genet.Queue{
				Name: "genet-exclusive", State: "Open",
				Allocated:        genet.QuantityMap{"huawei.com/Ascend910": "12", "cpu": "96"},
				PhysicalCapacity: genet.QuantityMap{"huawei.com/Ascend910": "64"},
				Capability:       genet.QuantityMap{"huawei.com/Ascend910": "64"},
				Overused:         &overused,
				Running:          1, Inqueue: 2, Pending: 0, Unknown: 0, Completed: 5,
			},
		},
		PodGroups: []genet.PodGroupSummary{},
		Releases:  []genet.Release{},
	}
}

func fixtureK8s() k8s.ObserveSnapshot {
	return k8s.ObserveSnapshot{
		Available: true,
		Nodes: []k8s.NodeInfo{
			{Name: "npu-1", Ready: true, Allocatable: map[string]int64{"huawei.com/Ascend910": 8}},
			{Name: "npu-2", Ready: true, Allocatable: map[string]int64{"huawei.com/Ascend910": 8}},
			{Name: "gpu-1", Ready: true, Allocatable: map[string]int64{"nvidia.com/gpu": 8}},
		},
		ClusterRequests: map[string]int64{"huawei.com/Ascend910": 8},
		PodGroups: []k8s.PodGroupInfo{
			{Namespace: "genet-xl", Name: "qwen-pg", Phase: "Inqueue", Queue: "genet-exclusive"},
			{Namespace: "other-ns", Name: "job-pg", Phase: "Pending", Queue: "default"},
			{Namespace: "genet-xl", Name: "noq-pg", Phase: "Pending", Queue: ""},
		},
	}
}

// 两源物理一致 → mismatch=false；不等 → mismatch=true 且两个数都保留（§7.1-10 / 验收 7.2-6）。
func TestPool_MismatchDetection(t *testing.T) {
	g := fixtureGenet() // genet physical = 64
	k := fixtureK8s()   // k8s Ascend910 = 16（2 节点 × 8）

	pool := BuildPool(g, k, 0, time.Now()).Pool
	asc := findDevice(pool.Devices, "huawei.com/Ascend910")
	if asc == nil {
		t.Fatal("缺 Ascend910 设备")
	}
	if asc.Physical != 64 || !asc.Mismatch {
		t.Fatalf("physical=%d mismatch=%v，期望 64 + true（两源不一致）", asc.Physical, asc.Mismatch)
	}

	// 改成一致：mismatch=false。
	k.Nodes[0].Allocatable["huawei.com/Ascend910"] = 56
	k.Nodes[1].Allocatable["huawei.com/Ascend910"] = 8
	pool = BuildPool(g, k, 0, time.Now()).Pool
	asc = findDevice(pool.Devices, "huawei.com/Ascend910")
	if asc.Mismatch || asc.Physical != 64 {
		t.Fatalf("一致时 mismatch=%v physical=%d，期望 false/64", asc.Mismatch, asc.Physical)
	}
}

// Genet 没给 physical（池空 omitempty）→ 用 K8s 填充并标注来源（红线 #3、§3.3）。
func TestPool_PhysicalFilledFromK8s(t *testing.T) {
	g := fixtureGenet()
	g.Queue.Queue.PhysicalCapacity = genet.QuantityMap{} // 池空形态
	k := fixtureK8s()
	pool := BuildPool(g, k, 0, time.Now()).Pool
	asc := findDevice(pool.Devices, "huawei.com/Ascend910")
	if asc.Physical != 16 {
		t.Fatalf("physical = %d，期望 K8s 的 16", asc.Physical)
	}
	if asc.Sources.Physical != SourceK8sAlloc {
		t.Fatalf("physical 来源 = %q，期望 %s", asc.Sources.Physical, SourceK8sAlloc)
	}
	if asc.Mismatch {
		t.Fatal("Genet 缺 physical 时不该报 mismatch")
	}
}

// 未配置池节点 selector 时池视图必须提示"自动识别在生效"：自动识别会把集群里所有带加速卡的
// 节点都算进池（含其它卡型），不提示的话没人知道物理量为什么偏大。
func TestPool_SelectorWarningOnlyWhenAutoDetecting(t *testing.T) {
	k := fixtureK8s() // selector 为空 = 自动识别：2 台 NPU + 1 台 GPU 都进了池
	pool := BuildPool(fixtureGenet(), k, 0, time.Now()).Pool
	if pool.Nodes.Total != 3 || findDevice(pool.Devices, "nvidia.com/gpu") == nil {
		t.Fatalf("自动识别应圈进全部加速卡节点：nodes=%d devices=%+v", pool.Nodes.Total, pool.Devices)
	}
	// issue #247：文案带自动识别到的节点数（3 台 = 2 NPU + 1 GPU），提示可行动。
	if pool.Nodes.SelectorWarning == "" || !strings.Contains(pool.Nodes.SelectorWarning, "自动识别 3 台节点") {
		t.Fatalf("selector_warning = %q，应带节点数与配置指引", pool.Nodes.SelectorWarning)
	}

	// 配置了 selector：观测层只返回圈中的节点，不再提示。
	k.Selector = "genet.io/node-pool=non-shared"
	k.Nodes = k.Nodes[:1]
	pool = BuildPool(fixtureGenet(), k, 0, time.Now()).Pool
	if pool.Nodes.Total != 1 || pool.Nodes.Selector != "genet.io/node-pool=non-shared" || pool.Nodes.SelectorWarning != "" {
		t.Fatalf("已配置 selector：nodes=%d selector=%q warning=%q", pool.Nodes.Total, pool.Nodes.Selector, pool.Nodes.SelectorWarning)
	}

	// K8s 源不可用：没有"自动识别"在生效，不给提示。
	k = fixtureK8s()
	k.Available = false
	if pool := BuildPool(fixtureGenet(), k, 0, time.Now()).Pool; pool.Nodes.SelectorWarning != "" {
		t.Fatal("K8s 源不可用时不应提示")
	}
}

// 可调度余量 = allocatable − 全集群请求 − floor(allocatable×reserve)，下限 0。
func TestPool_SchedulableWithReserve(t *testing.T) {
	g := fixtureGenet()
	k := fixtureK8s() // Ascend910: 16 张，请求 8
	pool := BuildPool(g, k, 0.5, time.Now()).Pool
	asc := findDevice(pool.Devices, "huawei.com/Ascend910")
	// 16 − 8 − floor(16*0.5)=8 → 0
	if asc.Schedulable != 0 {
		t.Fatalf("schedulable = %d，期望 0（16−8−8，下限 0）", asc.Schedulable)
	}
	if asc.Sources.Schedulable != SourceK8sMinusReq {
		t.Fatalf("schedulable 来源 = %q", asc.Sources.Schedulable)
	}
	pool = BuildPool(g, k, 0, time.Now()).Pool
	if got := findDevice(pool.Devices, "huawei.com/Ascend910").Schedulable; got != 8 {
		t.Fatalf("无预留时 schedulable = %d，期望 8", got)
	}

	// 全集群请求量未知（nil）→ -1（红线 #7）。
	k.ClusterRequests = nil
	pool = BuildPool(g, k, 0, time.Now()).Pool
	if got := findDevice(pool.Devices, "huawei.com/Ascend910").Schedulable; got != -1 {
		t.Fatalf("requests 未知时 schedulable = %d，期望 -1", got)
	}
}

// K8s 独有的加速卡键要补进 devices（§3.3）；份额键不适用 schedulable（红线 #4）。
func TestPool_K8sOnlyKeyAndShareKey(t *testing.T) {
	g := fixtureGenet()
	g.Queue.Queue.Allocated["genet.io/share-huawei.com-Ascend910"] = "32"
	g.Queue.Queue.Capability["genet.io/share-huawei.com-Ascend910"] = "32"
	g.Queue.Queue.PhysicalCapacity["genet.io/share-huawei.com-Ascend910"] = "32"
	k := fixtureK8s()

	pool := BuildPool(g, k, 0, time.Now()).Pool
	if d := findDevice(pool.Devices, "nvidia.com/gpu"); d == nil {
		t.Fatal("K8s 独有的 nvidia.com/gpu 应补进 devices")
	} else if d.Physical != 8 || d.Sources.Physical != SourceK8sAlloc {
		t.Fatalf("K8s 独有键投影错误: %+v", d)
	}
	share := findDevice(pool.Devices, "genet.io/share-huawei.com-Ascend910")
	if share == nil || !share.IsShare {
		t.Fatalf("份额键应单独成项: %+v", pool.Devices)
	}
	if share.Schedulable != -1 {
		t.Fatalf("份额键 schedulable 应为 -1（不适用），得到 %d", share.Schedulable)
	}
	// 排序：物理键在前、份额键在后。
	if pool.Devices[len(pool.Devices)-1].Type != "genet.io/share-huawei.com-Ascend910" {
		t.Fatalf("份额键应排最后: %+v", pool.Devices)
	}
}

// 两个 workload 口径分开（§2.7 红线 #5/#6）：队列整体 vs 按池队列过滤的 PodGroup。
func TestPool_WorkloadsTwoCalibers(t *testing.T) {
	g := fixtureGenet() // queue: running=1 inqueue=2
	k := fixtureK8s()   // 池队列过滤后: inqueue=1（job-pg 是 default 队列、noq-pg 空 queue，都跳过）
	pool := BuildPool(g, k, 0, time.Now()).Pool
	if pool.Workloads.Genet.Inqueue != 2 {
		t.Fatalf("Genet 口径 inqueue = %d，期望 2（队列整体）", pool.Workloads.Genet.Inqueue)
	}
	if pool.Workloads.K8s.Inqueue != 1 {
		t.Fatalf("K8s 口径 inqueue = %d，期望 1（按池队列过滤）", pool.Workloads.K8s.Inqueue)
	}
	if pool.Workloads.K8s.Pending != 0 {
		t.Fatalf("K8s 口径 pending = %d，期望 0", pool.Workloads.K8s.Pending)
	}

	// Genet 不可用 → 池队列未知 → K8s 口径 -1（不给假 0）。
	g2 := genet.Snapshot{PodGroups: []genet.PodGroupSummary{}, Releases: []genet.Release{}}
	pool = BuildPool(g2, k, 0, time.Now()).Pool
	if pool.Workloads.K8s.Inqueue != -1 || pool.Workloads.Genet.Running != -1 {
		t.Fatalf("Genet 不可用时口径应全 -1: %+v", pool.Workloads)
	}
	// nodes 用 K8s 数据（降级互不连坐）。
	if pool.Nodes.Total != 3 {
		t.Fatalf("K8s 可用时 nodes.total 应为 3，得到 %d", pool.Nodes.Total)
	}
	// allocated（cpu/memory 展示）Genet 不可用 → 空 map。
	if len(pool.Allocated) != 0 {
		t.Fatalf("allocated 应为空: %+v", pool.Allocated)
	}
}

// 池空 / queue 为 null：devices_known=false，不出现 0 卡（红线 #1 / §7.1-e）。
func TestPool_EmptyPool(t *testing.T) {
	g := fixtureGenet()
	g.Queue.Queue = nil // 队列尚未创建
	k := k8s.ObserveSnapshot{Available: true}
	resp := BuildPool(g, k, 0, time.Now())
	if resp.Pool.DevicesKnown {
		t.Fatal("devices_known 应为 false")
	}
	if len(resp.Pool.Devices) != 0 {
		t.Fatalf("devices 应为空: %+v", resp.Pool.Devices)
	}
	if resp.Pool.QueuePresent {
		t.Fatal("queue_present 应为 false（队列尚未创建 ≠ 空闲）")
	}
}

func findDevice(devices []DeviceView, key string) *DeviceView {
	for i := range devices {
		if devices[i].Type == key {
			return &devices[i]
		}
	}
	return nil
}

// issue #241：Genet 的 allocated 表只列**已占用**的键（Volcano CRD 原样透传），
// 池空闲时加速卡键整个缺席——缺键回退 K8s Σ requests 并标注来源，不得显示为
// 未知（—），否则同瓦片上物理/配额/可调度全已知、唯独已分配未知，容量环永不出现。
func TestPool_AllocatedFilledFromK8sWhenIdle(t *testing.T) {
	g := fixtureGenet()
	g.Queue.Queue.Allocated = genet.QuantityMap{"cpu": "0", "memory": "0"} // 池空闲形态：无加速卡键
	k := fixtureK8s()
	pool := BuildPool(g, k, 0, time.Now()).Pool
	asc := findDevice(pool.Devices, "huawei.com/Ascend910")
	if asc.Allocated != 8 {
		t.Fatalf("allocated = %d，期望 K8s Σ requests 的 8", asc.Allocated)
	}
	if asc.Sources.Allocated != SourceK8sRequests {
		t.Fatalf("allocated 来源 = %q，期望 %s", asc.Sources.Allocated, SourceK8sRequests)
	}
	if asc.Schedulable < 0 {
		t.Fatalf("schedulable = %d，物理 16 - 请求 8 不应为未知", asc.Schedulable)
	}
}
