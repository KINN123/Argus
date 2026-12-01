package observe

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/genet"
	"github.com/ucm-system/testplane/server/internal/k8s"
)

// services_test.go：关联规则（attribution）、降级互不连坐、阻塞面板与详情端点语义。

func releaseFixture() genet.Release {
	return genet.Release{
		Name: "qwen3-32b-abc12", Namespace: "genet-xl", Status: "deployed",
		CallInfo: genet.CallInfo{
			Endpoint: genet.Endpoint{Status: "ready", URL: "http://x", Message: ""},
			Model:    "qwen3-32b",
		},
		Pods: []genet.ReleasePod{{Name: "qwen3-32b-abc12-engine-0", NodeName: "", Ready: false}},
	}
}

func k8sFixtureForService() k8s.ObserveSnapshot {
	return k8s.ObserveSnapshot{
		Available: true,
		Nodes:     []k8s.NodeInfo{{Name: "npu-1", Ready: true, Allocatable: map[string]int64{"huawei.com/Ascend910": 8}}},
		Pods: []k8s.PodInfo{
			{Namespace: "genet-xl", Name: "qwen3-32b-abc12-engine-0", Release: "qwen3-32b-abc12",
				NodeName: "", Phase: "Pending", WaitingReason: "ContainerCreating"},
		},
		PodGroups: []k8s.PodGroupInfo{
			{Namespace: "genet-xl", Name: "qwen3-32b-abc12-pg", Phase: "Inqueue", Queue: "genet-exclusive",
				Conditions: []k8s.ConditionInfo{{Type: "Unschedulable", Status: "True",
					Message: "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910."}}},
		},
		Events: []k8s.EventInfo{{
			Namespace: "genet-xl", Reason: "FailedScheduling", Kind: "Pod",
			Object: "qwen3-32b-abc12-engine-0", Count: 12,
			Message:  "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910.",
			LastTime: time.Date(2026, 11, 30, 7, 12, 44, 0, time.UTC),
		}},
	}
}

func genetWithRelease(rel genet.Release) genet.Snapshot {
	g := fixtureGenet()
	g.Releases = []genet.Release{rel}
	return g
}

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// attribution：名字匹配 → podgroup；ns 只有一个 PG → namespace_only；否则 none。
func TestServices_Attribution(t *testing.T) {
	g := genetWithRelease(releaseFixture())
	k := k8sFixtureForService()

	resp := BuildServices(g, k, nil, t0)
	if len(resp.Items) != 1 {
		t.Fatalf("items = %d", len(resp.Items))
	}
	item := resp.Items[0]
	if item.Attribution != AttrPodgroup {
		t.Fatalf("attribution = %q，期望 podgroup（PG 名含 release 名）", item.Attribution)
	}
	if item.Blocked == nil || item.Blocked.Kind != KindInsufficientDevice {
		t.Fatalf("blocked = %+v，期望 insufficient_device（FailedScheduling 优先）", item.Blocked)
	}
	if item.Blocked.Reason != "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910." {
		t.Fatalf("reason = %q（必须原文）", item.Blocked.Reason)
	}
	if item.Blocked.Source != EvK8sEvent {
		t.Fatalf("source = %q，期望 k8s_event", item.Blocked.Source)
	}
	if item.Scheduled {
		t.Fatal("Pod 未被调度，scheduled 应为 false（§2.9）")
	}
	if item.OwnedBy != "external" {
		t.Fatalf("owned_by = %q（无反查 → external，不许瞎猜）", item.OwnedBy)
	}
	if resp.Summary.Total != 1 || resp.Summary.Blocked != 1 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	// Pod 合并：K8s 补 waiting/phase。
	if len(item.Pods) != 1 || item.Pods[0].WaitingReason != "ContainerCreating" || item.Pods[0].Phase != "Pending" {
		t.Fatalf("pods = %+v", item.Pods)
	}

	// namespace_only：release 没有同名 PG，但 ns 里只有一个 PG。
	rel2 := releaseFixture()
	rel2.Name = "llama-8b"
	rel2.Namespace = "genet-xl"
	g2 := genetWithRelease(rel2)
	resp2 := BuildServices(g2, k, nil, t0)
	if resp2.Items[0].Attribution != AttrNamespaceOnly {
		t.Fatalf("attribution = %q，期望 namespace_only", resp2.Items[0].Attribution)
	}

	// none：ns 里没有 PG。
	rel3 := releaseFixture()
	rel3.Name = "mistral-7b"
	rel3.Namespace = "empty-ns"
	g3 := genetWithRelease(rel3)
	resp3 := BuildServices(g3, k, nil, t0)
	if resp3.Items[0].Attribution != AttrNone {
		t.Fatalf("attribution = %q，期望 none", resp3.Items[0].Attribution)
	}
}

// owned_by=argus：反查 hook 命中时给 task_id。
func TestServices_OwnedByArgus(t *testing.T) {
	g := genetWithRelease(releaseFixture())
	k := k8sFixtureForService()
	hook := func(ctx context.Context, release string) (string, bool) {
		if release == "qwen3-32b-abc12" {
			return "t-20261201-0001", true
		}
		return "", false
	}
	resp := BuildServices(g, k, hook, t0)
	if resp.Items[0].OwnedBy != "argus" || resp.Items[0].TaskID != "t-20261201-0001" {
		t.Fatalf("owned_by/task_id = %q/%q", resp.Items[0].OwnedBy, resp.Items[0].TaskID)
	}
}

// 降级互不连坐：Genet 不可用 → 服务清单为空但 K8s 的 PG/阻塞诊断照常（红线，§3.3）。
func TestDegradation_GenetDownK8sUp(t *testing.T) {
	g := genet.Snapshot{PodGroups: []genet.PodGroupSummary{}, Releases: []genet.Release{}}
	k := k8sFixtureForService()

	resp := BuildPodGroups(g, k, t0)
	// 池队列未知 → 不给 K8s 条目（红线 #6：宁缺毋滥），summary 全 -1。
	if len(resp.Items) != 0 {
		t.Fatalf("池队列未知时 items 应为空: %+v", resp.Items)
	}
	if resp.Summary.Inqueue != -1 {
		t.Fatalf("summary 应为 -1（未知）: %+v", resp.Summary)
	}
	if resp.Sources.K8s.Available != true || resp.Sources.Genet.Available != false {
		t.Fatalf("sources = %+v", resp.Sources)
	}

	svcs := BuildServices(g, k, nil, t0)
	if len(svcs.Items) != 0 {
		t.Fatalf("Genet 不可用时服务清单为空: %+v", svcs.Summary)
	}
	if svcs.Summary.Total != -1 {
		t.Fatalf("Genet 不可用时 summary 应为 -1（未知 ≠ 无服务，红线 #1）: %+v", svcs.Summary)
	}
}

// Genet 可用但 K8s 不可用 → 服务清单照常给出；K8s 数字清空（不连坐的另一半）。
func TestDegradation_K8sDownGenetUp(t *testing.T) {
	g := genetWithRelease(releaseFixture())
	k := k8s.ObserveSnapshot{Available: false, Detail: strPtr(k8s.ObserveUnreachable)}

	svcs := BuildServices(g, k, nil, t0)
	if len(svcs.Items) != 1 {
		t.Fatalf("Genet 可用时服务清单照常: %d", len(svcs.Items))
	}
	if svcs.Items[0].Blocked != nil {
		// 没有 K8s 事件/PG 证据，Pod 用 Genet 的 nodeName（空）→ 未调度 →
		// 无任何信号 → unclassified（reason 兜底文案）。
		if svcs.Items[0].Blocked.Kind != KindUnclassified {
			t.Fatalf("blocked = %+v", svcs.Items[0].Blocked)
		}
	}
}

// 阻塞面板：layer 排序 + pool_empty 仅在无其它结论时给（§7.1-9：K8s 不可用不得产生 pool_empty）。
func TestBlocked_PanelOrderingAndPoolEmpty(t *testing.T) {
	g := genetWithRelease(releaseFixture())
	k := k8sFixtureForService()
	resp := BuildBlocked(g, k, nil, 50, t0)
	if len(resp.Items) == 0 {
		t.Fatal("应有阻塞条目")
	}
	// 池级结论在有 subject 结论时不给。
	for _, it := range resp.Items {
		if it.Kind == KindPoolEmpty || it.Kind == KindVolcanoDisabled {
			t.Fatalf("有 subject 结论时不该给池级结论: %+v", it)
		}
	}
	// layer 排序。
	last := -1
	for _, it := range resp.Items {
		r := blockedLayerRank(it.Layer)
		if r < last {
			t.Fatalf("layer 排序错误: %+v", resp.Items)
		}
		last = r
	}

	// 空池 + 无其它结论 → pool_empty。
	g2 := fixtureGenet()
	g2.Releases = []genet.Release{}
	k2 := k8s.ObserveSnapshot{Available: true, Nodes: []k8s.NodeInfo{}}
	resp2 := BuildBlocked(g2, k2, nil, 50, t0)
	if len(resp2.Items) != 1 || resp2.Items[0].Kind != KindPoolEmpty {
		t.Fatalf("空池应给 pool_empty: %+v", resp2.Items)
	}

	// §7.1-9：K8s Available=false → 不得产生 pool_empty。
	k3 := k8s.ObserveSnapshot{Available: false}
	g3 := fixtureGenet()
	g3.Releases = []genet.Release{}
	resp3 := BuildBlocked(g3, k3, nil, 50, t0)
	for _, it := range resp3.Items {
		if it.Kind == KindPoolEmpty {
			t.Fatal("K8s 不可用时不得产生 pool_empty（§7.1-9）")
		}
	}

	// genet_disabled（enabled=false）→ 池级 genet_disabled。
	enabled := false
	g4 := fixtureGenet()
	g4.Queue.Enabled = &enabled
	g4.Releases = []genet.Release{}
	resp4 := BuildBlocked(g4, k2, nil, 50, t0)
	if len(resp4.Items) != 1 || resp4.Items[0].Kind != KindVolcanoDisabled {
		t.Fatalf("enabled=false 应给 volcano_disabled: %+v", resp4.Items)
	}
}

// limit 语义：非法忽略（默认 50），超限截断。
func TestBlocked_Limit(t *testing.T) {
	g := genetWithRelease(releaseFixture())
	k := k8sFixtureForService()
	resp := BuildBlocked(g, k, nil, 0, t0)
	if len(resp.Items) == 0 || len(resp.Items) > 50 {
		t.Fatalf("limit=0 → 默认 50: %d 条", len(resp.Items))
	}
	resp = BuildBlocked(g, k, nil, 1, t0)
	if len(resp.Items) > 1 {
		t.Fatalf("limit=1 应截断: %d 条", len(resp.Items))
	}
}

// 服务详情：404 + 失败记录 → install_failed；404 无记录 → ErrNotFound；
// Genet 不可达 → 回退快照缓存。
func TestServiceDetail_NotFoundAndFallback(t *testing.T) {
	g := genetWithRelease(releaseFixture())
	k := k8sFixtureForService()

	// direct 返回 404 且有失败记录。
	direct := &fakeDirect{err: fmt.Errorf("%w: helm release not found", genet.ErrNotFound), opMsg: "Error: failed to render chart"}
	c := NewComposer(&fakeGenetSrc{g}, &fakeK8sSrc{k}, direct, Options{Now: func() time.Time { return t0 }})
	d, err := c.Service(context.Background(), "missing-rel")
	if err != nil {
		t.Fatalf("err = %v，期望 install_failed 详情", err)
	}
	if d.FailureMessage != "Error: failed to render chart" {
		t.Fatalf("failure_message = %q", d.FailureMessage)
	}
	if d.Blocked == nil || d.Blocked.Kind != KindInstallFailed {
		t.Fatalf("blocked = %+v", d.Blocked)
	}

	// 404 无失败记录 → ErrNotFound。
	direct2 := &fakeDirect{err: genetNotFoundErr()}
	c2 := NewComposer(&fakeGenetSrc{g}, &fakeK8sSrc{k}, direct2, Options{Now: func() time.Time { return t0 }})
	if _, err := c2.Service(context.Background(), "missing-rel"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v，期望 ErrNotFound", err)
	}

	// direct 不可达 → 回退快照里的 release（raw 来自快照项的原样 JSON）。
	gRel := genetWithRelease(releaseFixture())
	gRel.Releases[0].Raw = []byte(`{"name":"qwen3-32b-abc12","status":"deployed"}`)
	direct3 := &fakeDirect{err: errors.New("genet: 网络错误: dial tcp: connection refused")}
	c3 := NewComposer(&fakeGenetSrc{gRel}, &fakeK8sSrc{k}, direct3, Options{Now: func() time.Time { return t0 }})
	d3, err := c3.Service(context.Background(), "qwen3-32b-abc12")
	if err != nil {
		t.Fatalf("快照回退失败: %v", err)
	}
	if d3.Name != "qwen3-32b-abc12" || len(d3.Raw) == 0 {
		t.Fatalf("详情字段缺失: %+v", d3.ServiceItem)
	}

	// 完全找不到 + 无 direct → ErrNotFound。
	c4 := NewComposer(&fakeGenetSrc{g}, &fakeK8sSrc{k}, nil, Options{Now: func() time.Time { return t0 }})
	if _, err := c4.Service(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v，期望 ErrNotFound", err)
	}
}

// 详情端点：正常路径带 raw / podgroups / events。
func TestServiceDetail_FullShape(t *testing.T) {
	g := genetWithRelease(releaseFixture())
	k := k8sFixtureForService()
	rel := releaseFixture()
	rel.Raw = []byte(`{"name":"qwen3-32b-abc12","status":"deployed"}`)
	g.Releases = []genet.Release{rel}

	c := NewComposer(&fakeGenetSrc{g}, &fakeK8sSrc{k}, &fakeDirect{rel: &rel}, Options{Now: func() time.Time { return t0 }})
	d, err := c.Service(context.Background(), "qwen3-32b-abc12")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(d.Raw) == 0 || len(d.Events) != 1 || len(d.PodGroups) != 1 {
		t.Fatalf("raw=%d events=%d podgroups=%d", len(d.Raw), len(d.Events), len(d.PodGroups))
	}
	if d.Events[0].Reason != "FailedScheduling" || d.Events[0].Count != 12 {
		t.Fatalf("events = %+v", d.Events)
	}
}

func strPtr(s string) *string { return &s }

func genetNotFoundErr() error {
	return fmt.Errorf("%w: helm release not found", genet.ErrNotFound)
}

type fakeGenetSrc struct{ s genet.Snapshot }

func (f *fakeGenetSrc) Snapshot(ctx context.Context) genet.Snapshot { return f.s }

type fakeK8sSrc struct{ s k8s.ObserveSnapshot }

func (f *fakeK8sSrc) ObserveSnapshot(ctx context.Context) k8s.ObserveSnapshot { return f.s }

type fakeDirect struct {
	rel   *genet.Release
	err   error
	opMsg string
}

func (f *fakeDirect) Release(ctx context.Context, name string) (*genet.Release, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.rel, nil
}

func (f *fakeDirect) FailedOperationMessage(ctx context.Context, release string) (string, error) {
	return f.opMsg, nil
}
