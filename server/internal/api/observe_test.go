package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/config"
	"github.com/ucm-system/testplane/server/internal/genet"
	"github.com/ucm-system/testplane/server/internal/k8s"
	"github.com/ucm-system/testplane/server/internal/observe"
)

// 观测端点（B4）：降级返回 200、未接线不出现 0 卡（红线 #1/#11）、404 语义、limit 语义。

func observeTestServer(t *testing.T, p ObserveProvider) *Server {
	t.Helper()
	cfg := &config.Config{
		APIPrefix:            "/api/v1",
		AuthMode:             "dev",
		Env:                  "dev",
		StorageRoot:          t.TempDir(),
		RunnerTimeoutDefault: time.Hour,
		RunnerTimeoutMax:     24 * time.Hour,
		TaskMaxRunners:       200,
		AttemptMax:           3,
		MaxGlobalConcurrency: 4,
		DeployTimeout:        72 * time.Hour,
	}
	return New(Deps{Config: cfg, Observe: p})
}

func getObserve(t *testing.T, srv *Server, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer dev")
	srv.Handler().ServeHTTP(rec, req)
	var body map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("响应不是 JSON: %v\n%s", err, rec.Body.String())
		}
	}
	return rec.Code, body
}

// 未接线：全部端点 200 + 双源 disabled + 绝不出现"0 卡"（§3.4 / 红线 #1）。
func TestObserve_UnwiredDegrades(t *testing.T) {
	srv := observeTestServer(t, nil)

	code, body := getObserve(t, srv, "/api/v1/pool")
	if code != http.StatusOK {
		t.Fatalf("降级必须返回 200，得到 %d（红线 #11）", code)
	}
	src := body["sources"].(map[string]any)
	for _, name := range []string{"genet", "k8s"} {
		s := src[name].(map[string]any)
		if s["available"] != false || s["detail"] != "disabled" {
			t.Fatalf("sources.%s = %+v，期望 disabled", name, s)
		}
	}
	pool := body["pool"].(map[string]any)
	if pool["devices_known"] != false {
		t.Fatalf("devices_known = %v，期望 false（不可用 ≠ 0 卡）", pool["devices_known"])
	}
	if devs, ok := pool["devices"].([]any); !ok || len(devs) != 0 {
		t.Fatalf("devices 应为空数组: %v", pool["devices"])
	}

	for _, path := range []string{"/api/v1/podgroups", "/api/v1/services", "/api/v1/blocked"} {
		code, _ := getObserve(t, srv, path)
		if code != http.StatusOK {
			t.Fatalf("%s 降级应 200，得到 %d", path, code)
		}
	}
	// 未接线的详情端点：404（对象未知）。
	code, _ = getObserve(t, srv, "/api/v1/services/whatever")
	if code != http.StatusNotFound {
		t.Fatalf("未接线详情应 404，得到 %d", code)
	}
}

// fakeObserveProvider 是 Provider 接口的测试替身。
type fakeObserveProvider struct {
	pool    observe.PoolResponse
	pgs     observe.PodGroupsResponse
	svcs    observe.ServicesResponse
	detail  observe.ServiceDetail
	err     error
	blocked observe.BlockedResponse
	lastLim int
}

func (f *fakeObserveProvider) Pool(ctx context.Context) observe.PoolResponse { return f.pool }
func (f *fakeObserveProvider) PodGroups(ctx context.Context) observe.PodGroupsResponse {
	return f.pgs
}
func (f *fakeObserveProvider) Services(ctx context.Context) observe.ServicesResponse {
	return f.svcs
}
func (f *fakeObserveProvider) Service(ctx context.Context, name string) (observe.ServiceDetail, error) {
	return f.detail, f.err
}
func (f *fakeObserveProvider) Blocked(ctx context.Context, limit int) observe.BlockedResponse {
	f.lastLim = limit
	return f.blocked
}

func TestObserve_WiredPassthrough(t *testing.T) {
	p := &fakeObserveProvider{}
	p.pool = observe.PoolResponse{
		Pool: observe.Pool{
			Devices: []observe.DeviceView{{
				Type: "huawei.com/Ascend910", Short: "Ascend910",
				Quota: -1, Physical: 64, Allocated: -1, Schedulable: 56,
				Sources: observe.DeviceSources{
					Physical: observe.SourceK8sAlloc, Quota: observe.SourceUnknown,
					Allocated: observe.SourceUnknown, Schedulable: observe.SourceK8sMinusReq,
				},
			}},
			DevicesKnown: true,
		},
	}
	srv := observeTestServer(t, p)
	code, body := getObserve(t, srv, "/api/v1/pool")
	if code != http.StatusOK {
		t.Fatalf("code = %d", code)
	}
	pool := body["pool"].(map[string]any)
	if pool["devices_known"] != true {
		t.Fatal("devices_known 应透传")
	}
	devs := pool["devices"].([]any)
	d0 := devs[0].(map[string]any)
	// -1 语义：前端渲染 —（红线 #1 双保险的后端半边）。
	if d0["quota"] != float64(-1) || d0["allocated"] != float64(-1) {
		t.Fatalf("quota/allocated = %v/%v，期望 -1", d0["quota"], d0["allocated"])
	}
	if d0["schedulable"] != float64(56) {
		t.Fatalf("schedulable = %v", d0["schedulable"])
	}
}

// 详情 404：provider 返回 observe.ErrNotFound → 404 NOT_FOUND。
func TestObserve_ServiceDetailNotFound(t *testing.T) {
	p := &fakeObserveProvider{err: observe.ErrNotFound}
	srv := observeTestServer(t, p)
	code, body := getObserve(t, srv, "/api/v1/services/not-exist")
	if code != http.StatusNotFound {
		t.Fatalf("code = %d，期望 404（验收 7.2）", code)
	}
	if body["code"] != "NOT_FOUND" {
		t.Fatalf("code 字段 = %v", body["code"])
	}
}

// limit 语义：缺省 50；非法忽略（仍 50）。
func TestObserve_BlockedLimit(t *testing.T) {
	p := &fakeObserveProvider{}
	srv := observeTestServer(t, p)
	getObserve(t, srv, "/api/v1/blocked")
	if p.lastLim != 50 {
		t.Fatalf("默认 limit = %d，期望 50", p.lastLim)
	}
	getObserve(t, srv, "/api/v1/blocked?limit=abc")
	if p.lastLim != 50 {
		t.Fatalf("非法 limit 应忽略: %d", p.lastLim)
	}
	getObserve(t, srv, "/api/v1/blocked?limit=7")
	if p.lastLim != 7 {
		t.Fatalf("合法 limit 应生效: %d", p.lastLim)
	}
}

// Composer（假源）走 Provider 接口的端到端：契约字段与降级形状。
func TestObserve_ComposerThroughAPI(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 47, 32, 0, time.UTC)
	c := observe.NewComposer(&fakeGenetSnapshot{g: observeGenetFixture()},
		&fakeK8sSnapshot{s: observeK8sFixture()}, nil,
		observe.Options{Now: func() time.Time { return now }})
	srv := observeTestServer(t, c)

	code, body := getObserve(t, srv, "/api/v1/pool")
	if code != http.StatusOK {
		t.Fatalf("code = %d", code)
	}
	if body["generated_at"] != "2026-12-01T12:47:32Z" {
		t.Fatalf("generated_at = %v", body["generated_at"])
	}
	pool := body["pool"].(map[string]any)
	if pool["queue"] != "genet-exclusive" || pool["queue_state"] != "Open" {
		t.Fatalf("queue 字段错误: %+v", pool)
	}

	_, blocked := getObserve(t, srv, "/api/v1/blocked?limit=50")
	items := blocked["items"].([]any)
	if len(items) == 0 {
		t.Fatal("应有阻塞条目")
	}
	first := items[0].(map[string]any)
	if first["layer"] == "" || first["kind"] == "" || first["subject"] == "" {
		t.Fatalf("blocked item 字段缺失: %+v", first)
	}
}

// ---- observe.Compose 的假源（api 包内自足）-----------------------------------

func observeGenetFixture() genet.Snapshot {
	enabled := true
	return genet.Snapshot{
		Genet: genet.SourceState{Available: true},
		Queue: &genet.QueueResponse{
			Enabled: &enabled, SchedulerName: "volcano",
			PoolType: "exclusive", QueueName: "genet-exclusive",
			Queue: &genet.Queue{
				Name: "genet-exclusive", State: "Open",
				Allocated:        genet.QuantityMap{"huawei.com/Ascend910": "12", "cpu": "96"},
				PhysicalCapacity: genet.QuantityMap{"huawei.com/Ascend910": "64"},
				Running:          1, Inqueue: 2,
			},
		},
		Releases: []genet.Release{{
			Name: "qwen3-32b-abc12", Namespace: "genet-xl", Status: "deployed",
			Pods: []genet.ReleasePod{{Name: "qwen3-32b-abc12-engine-0"}},
		}},
		PodGroups: []genet.PodGroupSummary{},
	}
}

func observeK8sFixture() k8s.ObserveSnapshot {
	return k8s.ObserveSnapshot{
		Available: true,
		Nodes: []k8s.NodeInfo{
			{Name: "npu-1", Ready: true, Allocatable: map[string]int64{"huawei.com/Ascend910": 8}},
			{Name: "npu-2", Ready: true, Allocatable: map[string]int64{"huawei.com/Ascend910": 8}},
		},
		ClusterRequests: map[string]int64{"huawei.com/Ascend910": 8},
		PodGroups: []k8s.PodGroupInfo{
			{Namespace: "genet-xl", Name: "qwen3-32b-abc12-pg", Phase: "Inqueue", Queue: "genet-exclusive",
				Conditions: []k8s.ConditionInfo{{Type: "Unschedulable", Status: "True",
					Message: "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910."}}},
		},
		Events: []k8s.EventInfo{{
			Namespace: "genet-xl", Reason: "FailedScheduling", Kind: "Pod",
			Object:  "qwen3-32b-abc12-engine-0",
			Message: "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910.",
		}},
	}
}

type fakeGenetSnapshot struct{ g genet.Snapshot }

func (f *fakeGenetSnapshot) Snapshot(ctx context.Context) genet.Snapshot { return f.g }

type fakeK8sSnapshot struct{ s k8s.ObserveSnapshot }

func (f *fakeK8sSnapshot) ObserveSnapshot(ctx context.Context) k8s.ObserveSnapshot { return f.s }
