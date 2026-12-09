package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/config"
	"github.com/ucm-system/testplane/server/internal/dbtest"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// 集成测试：真 PG（AG_TEST_DATABASE_URL），没设就如实 skip。
// 覆盖 v2 契约的主链路：健康/元信息、Runner 目录、提交（校验 + dry_run + 202）、
// Task 列表/详情、部署快照（外接模式 deploy:null）、deploy/logs（0 Pod → 200+message）、
// clean 重放 409、取消/重试前置条件、产物路径穿越 400。

// fakeCatalog 是 Runner 注册表的假实现（不落库，resolve 全内存）。
type fakeCatalog struct {
	specs map[string]domain.RunnerSpec
	list  map[string][]domain.RunnerSpec
}

func (f *fakeCatalog) Resolve(_ context.Context, name, version string) (domain.RunnerSpec, error) {
	if version == "" {
		for k, sp := range f.specs {
			if strings.HasPrefix(k, name+"@") {
				return sp, nil
			}
		}
		return domain.RunnerSpec{}, fmt.Errorf("runner not found: %s: %w", name, domain.ErrNotFound)
	}
	if sp, ok := f.specs[name+"@"+version]; ok {
		return sp, nil
	}
	return domain.RunnerSpec{}, fmt.Errorf("runner not found: %s@%s: %w", name, version, domain.ErrNotFound)
}

func (f *fakeCatalog) List(_ context.Context, role string, _ bool) ([]domain.RunnerSpec, error) {
	if role == "" {
		var out []domain.RunnerSpec
		for _, sp := range f.list[domain.RolePreCheck] {
			out = append(out, sp)
		}
		return out, nil
	}
	return f.list[role], nil
}

func itTestCatalog() *fakeCatalog {
	c := &fakeCatalog{specs: map[string]domain.RunnerSpec{}, list: map[string][]domain.RunnerSpec{}}
	add := func(sp domain.RunnerSpec) {
		c.specs[sp.Name+"@"+sp.Version] = sp
		c.list[sp.Role] = append(c.list[sp.Role], sp)
	}
	deploy := domain.RunnerSpec{Name: "service-deploy", Version: "1.0.0", Role: domain.RoleDeploy,
		OnFailure: domain.OnFailureAbortTask, Entry: []string{"/runner/run.sh"},
		InputFormat: domain.InputFormatYAML, Image: "registry/argus/service-deploy:1.0.0"}
	clean := domain.RunnerSpec{Name: "service-clean", Version: "1.0.0", Role: domain.RoleClean,
		OnFailure: domain.OnFailureAbortTask, Entry: []string{"/runner/run.sh"},
		InputFormat: domain.InputFormatText, Image: "registry/argus/service-clean:1.0.0"}
	probe := domain.RunnerSpec{Name: "endpoint-probe", Version: "1.0.0", Role: domain.RolePreCheck,
		OnFailure: domain.OnFailureAbortTask, Entry: []string{"/runner/run.sh"},
		InputFormat: domain.InputFormatJSONL, Image: "registry/argus/endpoint-probe:1.0.0"}
	acc := domain.RunnerSpec{Name: "aisbench-acc", Version: "1.0.0", Role: domain.RoleTest,
		OnFailure: domain.OnFailureContinue, Entry: []string{"/runner/run.sh"},
		InputFormat: domain.InputFormatJSONL, Image: "registry/argus/aisbench-acc:1.0.0",
		Parameters: []domain.Param{{Name: "dataset", Type: "string", Required: true}}}
	add(deploy)
	add(clean)
	add(probe)
	add(acc)
	return c
}

// integrationServer 起一个真 DB + 假目录的 Server（v2 形状）。
func integrationServer(t *testing.T) (*Server, *store.Store, func()) {
	t.Helper()
	dsn, err := dbtest.URL("api")
	if err != nil {
		t.Fatalf("准备测试库: %v", err)
	}
	if dsn == "" {
		t.Skip("未设置 AG_TEST_DATABASE_URL")
	}
	st, err := store.New(context.Background(), dsn, 4)
	if err != nil {
		t.Fatalf("连接测试库: %v", err)
	}
	cfg := &config.Config{
		APIPrefix:            "/api/v1",
		AuthMode:             "dev",
		StorageRoot:          t.TempDir(),
		RunnerTimeoutDefault: 4 * time.Hour,
		RunnerTimeoutMax:     24 * time.Hour,
		TaskMaxRunners:       200,
		AttemptMax:           3,
		MaxGlobalConcurrency: 20,
		SSEReplayWindow:      24 * time.Hour,
	}
	srv := New(Deps{
		Config:   cfg,
		Store:    st,
		Machines: store.NewMachines(st, nil),
		Catalog:  itTestCatalog(),
	})
	return srv, st, func() { st.Close() }
}

// do 是便捷请求：dev 模式 Bearer + admin 角色。
func (s *Server) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer qa-admin")
	if body != "" && method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("响应不是 JSON: %v: %s", err, rec.Body.String())
	}
	return m
}

const manifestJSON = `{"task":{"name":"it-demo","service":{"url":"http://10.0.0.10:8000/v1","model_name":"Qwen3-32B"},
 "precheck":"auto",
 "runners":[{"name":"acc","runner":"aisbench-acc","version":"1.0.0","execution":{"profile":"k8s-npu"},
   "input":"{\"dataset\":\"/data/a\"}\n"}]}}`

func TestIT_HealthAndMeta(t *testing.T) {
	srv, _, cleanup := integrationServer(t)
	defer cleanup()
	h := srv.Handler()

	for _, path := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRequest(http.MethodGet, path, nil)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, rec)
		if out.Code != http.StatusOK {
			t.Fatalf("%s 应 200: %d %s", path, out.Code, out.Body.String())
		}
	}

	rec := srv.do(t, http.MethodGet, "/api/v1/meta", "")
	if rec.Code != 200 {
		t.Fatalf("meta 应 200: %d", rec.Code)
	}
	m := decodeBody(t, rec)
	if m["api_version"] != "v1" {
		t.Fatalf("api_version 应为 v1: %v", m["api_version"])
	}

	rec = srv.do(t, http.MethodGet, "/api/v1/me", "")
	if rec.Code != 200 {
		t.Fatalf("me 应 200: %d", rec.Code)
	}
	me := decodeBody(t, rec)
	if me["user"] != "qa-admin" {
		t.Fatalf("dev Bearer 身份应为 subject: %v", me["user"])
	}
}

func TestIT_SubmitValidationsAndAccept(t *testing.T) {
	srv, st, cleanup := integrationServer(t)
	defer cleanup()
	if err := st.SeedDefaults(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// deploy XOR service：两者都给 → 400 VALIDATION_ERROR。
	bad := strings.Replace(manifestJSON, `"precheck":"auto",`,
		`"precheck":"auto","deploy":{"provider":"genet","spec":"model: x"},`, 1)
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", bad)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("deploy XOR service 应 400: %d %s", rec.Code, rec.Body.String())
	}
	errBody := decodeBody(t, rec)
	if errBody["code"] != "VALIDATION_ERROR" {
		t.Fatalf("错误码应为 VALIDATION_ERROR: %v", errBody["code"])
	}

	// runners 0 条 → 202（D-77：可为 0，只跑 deploy/precheck/clean，验证服务能否启动）。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks", `{"task":{"name":"x","service":{"url":"http://a:1"},"runners":[]}}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("0 runners 应 202（D-77）: %d %s", rec.Code, rec.Body.String())
	}

	// dry_run：200 + valid。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks?dry_run=true", manifestJSON)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry_run 应 200: %d %s", rec.Code, rec.Body.String())
	}
	if v, _ := decodeBody(t, rec)["valid"].(bool); !v {
		t.Fatalf("dry_run.valid 应为 true")
	}

	// 正式提交：202 + 注入的 precheck 在 runners[]。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks", manifestJSON)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	acc := decodeBody(t, rec)
	taskID, _ := acc["task"].(map[string]any)["id"].(string)
	if !strings.HasPrefix(taskID, "t-") {
		t.Fatalf("task id 形态错误: %v", taskID)
	}
	runners, _ := acc["runners"].([]any)
	if len(runners) != 2 {
		t.Fatalf("外接 auto 应注入 precheck：期望 2 行，得到 %d", len(runners))
	}

	// 列表 + 详情。
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks", "")
	if rec.Code != 200 {
		t.Fatalf("列表应 200: %d", rec.Code)
	}
	list := decodeBody(t, rec)
	// 共享测试库下其他 IT 的 Task 也会在列表里；断言"包含本 Task"而非精确条数。
	found := false
	for _, it := range list["items"].([]any) {
		if m, _ := it.(map[string]any); m != nil && m["id"] == taskID {
			found = true
		}
	}
	if !found {
		t.Fatalf("列表应含本 Task %s: %v", taskID, list)
	}

	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID, "")
	if rec.Code != 200 {
		t.Fatalf("详情应 200: %d %s", rec.Code, rec.Body.String())
	}
	detail := decodeBody(t, rec)
	if detail["status"] != "queued" {
		t.Fatalf("落库后应已 queued: %v", detail["status"])
	}

	// D-87 派生 input_file：新 Task 的 input_ref 是可读 Runner 目录，读时补 params.<ext>
	// （ext 按冻结 name@version 的 input_format 查注册表；两个 runner 都是 jsonl）。
	runnersDetail, _ := detail["runners"].([]any)
	if len(runnersDetail) != 2 {
		t.Fatalf("详情应有 2 条执行记录: %v", detail["runners"])
	}
	for i, it := range runnersDetail {
		rr, _ := it.(map[string]any)
		inputRef, _ := rr["input_ref"].(string)
		if !strings.HasPrefix(inputRef, "input/") || strings.Contains(inputRef, "attempts/") {
			t.Fatalf("runners[%d].input_ref 应使用 D-87 可读布局: %v", i, rr["input_ref"])
		}
		want := strings.TrimSuffix(inputRef, "/") + "/params.jsonl"
		if got, _ := rr["input_file"].(string); got != want {
			t.Fatalf("runners[%d].input_file 应为 %s: %v", i, want, rr["input_file"])
		}
	}

	// 单条执行记录端点同样补派生。
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/runners/2", "")
	if rec.Code != 200 {
		t.Fatalf("runner 详情应 200: %d %s", rec.Code, rec.Body.String())
	}
	wantInputFile, _ := runnersDetail[1].(map[string]any)["input_file"].(string)
	if got, _ := decodeBody(t, rec)["input_file"].(string); got != wantInputFile {
		t.Fatalf("GET runners/2 的 input_file 应为 %s: %v", wantInputFile, got)
	}

	// dry_run 校验：jsonl 语法错误 → 400 且 issues 带行号。
	badInput := strings.Replace(manifestJSON, `{\"dataset\":\"/data/a\"}\n`, `{bad json}\n`, 1)
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks?dry_run=true", badInput)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("坏输入应 400: %d %s", rec.Code, rec.Body.String())
	}
	detail2, _ := decodeBody(t, rec)["detail"].(map[string]any)
	if detail2 == nil {
		t.Fatalf("错误应带 detail.issues")
	}

	// 取消：202 cancelling。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/cancel", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("取消应 202: %d %s", rec.Code, rec.Body.String())
	}
	// 重复取消：200 幂等。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/cancel", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("重复取消应 200: %d", rec.Code)
	}

	// 重试：cancelling 非终态 → 409 CONFLICT。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/retry", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("非终态重试应 409: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIT_DeploySnapshotExternalMode(t *testing.T) {
	srv, st, cleanup := integrationServer(t)
	defer cleanup()
	if err := st.SeedDefaults(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks?dry_run=false", manifestJSON)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)

	// 外接模式：deploy null + pods []。
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/deploy", "")
	if rec.Code != 200 {
		t.Fatalf("deploy 快照应 200: %d", rec.Code)
	}
	m := decodeBody(t, rec)
	if m["deploy"] != nil {
		t.Fatalf("外接模式 deploy 应为 null: %v", m["deploy"])
	}

	// 外接模式 deploy/logs：200 + message（不是 404）。
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/deploy/logs", "")
	if rec.Code != 200 {
		t.Fatalf("外接模式 deploy/logs 应 200: %d %s", rec.Code, rec.Body.String())
	}
	if msg, _ := decodeBody(t, rec)["message"].(string); msg == "" {
		t.Fatalf("应带 message 说明")
	}
}

func TestIT_CleanReplayConflicts(t *testing.T) {
	srv, st, cleanup := integrationServerWithReplay(t)
	defer cleanup()
	if err := st.SeedDefaults(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", manifestJSON)
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)

	// Task 非终态 → 409 task_running。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/clean", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("非终态 clean 重放应 409: %d %s", rec.Code, rec.Body.String())
	}
	detail, _ := decodeBody(t, rec)["detail"].(map[string]any)
	if reason, _ := detail["reason"].(string); reason != "task_running" {
		t.Fatalf("detail.reason 应为 task_running: %v", detail)
	}
}

func TestIT_RunnerCatalogEndpoints(t *testing.T) {
	srv, st, cleanup := integrationServer(t)
	defer cleanup()
	// 注册表是启动期扫描落库的；这里直接 Upsert 两条做目录读（K-3 无运行时注册端点）。
	row := &store.Runner{
		Name: "aisbench-acc", Version: "1.0.0", Role: "test", OnFailure: "continue",
		Entry: []byte(`["/runner/run.sh"]`), InputFormat: "jsonl",
		Image:       "registry/argus/aisbench-acc:1.0.0",
		Resources:   []byte(`{"cpu":"1","memory":"256Mi"}`),
		Concurrency: []byte(`{}`), Mounts: []byte(`[]`), K8s: []byte(`{}`),
		Parameters: []byte(`[]`), Exports: []byte(`[]`), Consumes: []byte(`[]`),
		EnvDecl: []byte(`{}`), SourceFile: "runners/aisbench-acc/runner.yaml",
		ContentSHA: "deadbeef", RegisteredBy: "it",
	}
	if err := st.Runners.Upsert(context.Background(), nil, row); err != nil {
		t.Fatalf("upsert runner: %v", err)
	}

	rec := srv.do(t, http.MethodGet, "/api/v1/runners?role=test", "")
	if rec.Code != 200 {
		t.Fatalf("目录应 200: %d", rec.Code)
	}
	list := decodeBody(t, rec)
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("test 角色应有 1 条: %v", list)
	}
	first, _ := items[0].(map[string]any)
	if first["latest"] != true {
		t.Fatalf("默认视图条目应 latest=true")
	}
	// D-90：未声明 input_view 时字段为 null（不是空串），前端据此判断不挂载结构化视图。
	if v, ok := first["input_view"]; !ok || v != nil {
		t.Fatalf("未声明 input_view 应回 null: %v", first["input_view"])
	}

	// 声明了 input_view 的 YAML runner：目录与详情都要回显。
	view := "uc-stack-v3"
	yamlRow := &store.Runner{
		Name: "genet-deploy", Version: "1.0.10", Role: "deploy", OnFailure: "abort_task",
		Entry: []byte(`["/runner/run.sh"]`), InputFormat: "yaml", InputView: &view,
		Image:       "registry/argus/genet-deploy:1.0.10",
		Resources:   []byte(`{"cpu":"1","memory":"512Mi"}`),
		Concurrency: []byte(`{}`), Mounts: []byte(`[]`), K8s: []byte(`{}`),
		Parameters: []byte(`[]`), Exports: []byte(`[]`), Consumes: []byte(`[]`),
		EnvDecl: []byte(`{}`), SourceFile: "runners/genet-deploy/runner.yaml",
		ContentSHA: "cafebabe", RegisteredBy: "it",
	}
	if err := st.Runners.Upsert(context.Background(), nil, yamlRow); err != nil {
		t.Fatalf("upsert yaml runner: %v", err)
	}
	rec = srv.do(t, http.MethodGet, "/api/v1/runners/genet-deploy", "")
	if rec.Code != 200 {
		t.Fatalf("详情应 200: %d", rec.Code)
	}
	if v, _ := decodeBody(t, rec)["input_view"].(string); v != view {
		t.Fatalf("input_view 应回显 %q: %v", view, decodeBody(t, rec)["input_view"])
	}

	rec = srv.do(t, http.MethodGet, "/api/v1/runners/aisbench-acc", "")
	if rec.Code != 200 {
		t.Fatalf("详情应 200: %d", rec.Code)
	}
	if v, _ := decodeBody(t, rec)["version"].(string); v != "1.0.0" {
		t.Fatalf("版本不符: %v", decodeBody(t, rec)["version"])
	}

	rec = srv.do(t, http.MethodGet, "/api/v1/runners/aisbench-acc/versions/1.0.0", "")
	if rec.Code != 200 {
		t.Fatalf("指定版本应 200: %d", rec.Code)
	}
	rec = srv.do(t, http.MethodGet, "/api/v1/runners/aisbench-acc/versions/9.9.9", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的版本应 404: %d", rec.Code)
	}
}

// storeSkipper 直接用 store 落跳过（API IT 不接真编排层——Job 删除由 Scheduler 自己测）。
type storeSkipper struct{ st *store.Store }

func (s *storeSkipper) SkipRunner(ctx context.Context, k domain.RunnerKey, actor string) (*store.SkipResult, error) {
	return s.st.SkipRunnerRun(ctx, k, actor)
}

// TestIT_SkipRunner 覆盖 POST /tasks/{id}/runners/{seq}/skip 的契约（D-84）：
//  1. 未接线 → 503；（viewer 403 由路由组 requireRole 保证——dev 模式任意 Bearer 都是 admin，这里测不了）
//  2. pending → 202 skipped(manual_skip)；再跳 → 200 幂等
//  3. 已 succeeded → 409；Task 终态 succeeded（skipped 不计入 executed）；审计 runner.skip
func TestIT_SkipRunner(t *testing.T) {
	srv, st, cleanup := integrationServer(t)
	defer cleanup()
	if err := st.SeedDefaults(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}

	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", manifestJSON)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)

	// 未接线 → 503
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/runners/2/skip", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("编排层未接线应 503，得到 %d %s", rec.Code, rec.Body.String())
	}
	srv.skipper = &storeSkipper{st: st}

	// 管道推进：seq1 → queued（外接模式无 deploy，seq1 = precheck）
	m := store.NewMachines(st, nil)
	if _, err := m.Tasks.Enqueue(context.Background(), taskID, "it"); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, err := m.Tasks.BeginPipeline(context.Background(), taskID, "it"); err != nil {
		t.Fatalf("begin pipeline: %v", err)
	}
	if _, err := m.Runners.Queue(context.Background(), domain.RunnerKey{TaskID: taskID, AttemptNo: 1, Seq: 1}); err != nil {
		t.Fatalf("queue seq1: %v", err)
	}

	// 跳过 seq2（acc，此时 pending）：202
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/runners/2/skip", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("跳过 pending runner 应 202: %d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["status"] != "skipped" || body["reason"] != domain.SkipManual || body["applied"] != true {
		t.Fatalf("应答体不符: %v", body)
	}
	// 幂等：200
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/runners/2/skip", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("重复跳过应 200 幂等，得到 %d", rec.Code)
	}
	// 已是其他终态（succeeded）→ 409：把 seq1 跑成功后试跳
	if _, err := m.Runners.Prepare(context.Background(), domain.RunnerKey{TaskID: taskID, AttemptNo: 1, Seq: 1}, store.PrepareParams{}); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if _, err := m.Runners.Start(context.Background(), domain.RunnerKey{TaskID: taskID, AttemptNo: 1, Seq: 1}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := st.FinishRunnerRun(context.Background(), store.RunnerFinish{
		Key: domain.RunnerKey{TaskID: taskID, AttemptNo: 1, Seq: 1}, Succeeded: true,
		ExitCode: ptrIntAPI(0), ResultRef: "attempts/1/runners/1/result.json",
	}); err != nil {
		t.Fatalf("finish: %v", err)
	}
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/runners/1/skip", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("已 succeeded 的 runner 跳过应 409，得到 %d", rec.Code)
	}
	// 详情里 seq2 是 skipped(manual_skip)，seq1 succeeded → Task 落终态 succeeded（skipped 不计入 executed）
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID, "")
	detail := decodeBody(t, rec)
	if detail["status"] != "succeeded" {
		t.Fatalf("Task 应 succeeded（skipped 不影响成败），得到 %v", detail["status"])
	}
	for _, it := range detail["runners"].([]any) {
		rr := it.(map[string]any)
		if rr["seq"] == float64(2) {
			if rr["status"] != "skipped" || rr["status_reason"] != domain.SkipManual {
				t.Fatalf("seq2 应 skipped(manual_skip): %v", rr)
			}
		}
	}
	// 审计
	var n int
	if err := st.Pool().QueryRow(context.Background(),
		`SELECT count(*) FROM audit_log WHERE action = 'runner.skip' AND object_id = $1`, taskID).Scan(&n); err == nil && n != 1 {
		t.Fatalf("audit_log 应有 1 条 runner.skip，得到 %d", n)
	}
}

func ptrIntAPI(i int) *int { return &i }

func TestIT_FilesPathTraversalRejected(t *testing.T) {
	srv, st, cleanup := integrationServer(t)
	defer cleanup()
	if err := st.SeedDefaults(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", manifestJSON)
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)

	for _, bad := range []string{"../etc/passwd", "/etc/passwd", "C:/boot.ini", "a//b"} {
		rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/files?path="+bad, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("path %q 应 400: %d %s", bad, rec.Code, rec.Body.String())
		}
	}
}

// integrationServerWithRequiredDeploySecret 与 integrationServer 同构，但 service-deploy /
// service-clean 额外声明必填的 GENET_API_KEY（对齐真实 genet-deploy / genet-clean 的 runner.yaml），
// 用于平台默认绑定的集成验证。
func integrationServerWithRequiredDeploySecret(t *testing.T) (*Server, *store.Store, func()) {
	t.Helper()
	c := itTestCatalog()
	for _, name := range []string{"service-deploy", "service-clean"} {
		spec := c.specs[name+"@1.0.0"]
		spec.Env = map[string]domain.EnvVar{"GENET_API_KEY": {Required: true, Secret: true}}
		c.specs[name+"@1.0.0"] = spec
	}
	srv, st, cleanup := integrationServer(t)
	srv.assemble.Catalog = c
	return srv, st, cleanup
}

// TestIT_DefaultSecretBinding：Runner 声明的必填 secret 环境变量在提交体没给时，
// 按已登记的同名凭据引用自动绑定（平台默认绑定）——用户不必手填 GENET_API_KEY。
// 绑定项在详情里只回显引用名（凭据位置属内部拓扑，07 §2.3）；显式提交体始终优先。
func TestIT_DefaultSecretBinding(t *testing.T) {
	srv, st, cleanup := integrationServerWithRequiredDeploySecret(t)
	defer cleanup()
	if err := st.SeedDefaults(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}

	manifest := `{"task":{"name":"it-default-secret","deploy":{"runner":"service-deploy","version":"1.0.0","input":"model: x"},"precheck":"auto","runners":[]}}`

	// 先验证"没有登记引用又没显式给"：提交期就报出来（以前要到 runner 运行才失败）。
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", manifest)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺必填凭据应 400: %d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	issues, _ := body["detail"].(map[string]any)["issues"].([]any)
	found := false
	for _, is := range issues {
		m, _ := is.(map[string]any)
		if m["code"] == "SECRET_REQUIRED" && strings.Contains(fmt.Sprint(m["message"]), "GENET_API_KEY") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应有 SECRET_REQUIRED 且点名 GENET_API_KEY：%s", rec.Body.String())
	}

	// 登记 name=GENET_API_KEY 的凭据引用（值只在 Secret Store 侧维护，平台不收，C-10）。
	rec = srv.do(t, http.MethodPost, "/api/v1/admin/secrets",
		`{"name":"GENET_API_KEY","namespace":"argus","secret_name":"argus-genet","key":"api-key","description":"genet key"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("登记凭据引用应 201: %d %s", rec.Code, rec.Body.String())
	}

	// dry-run：default_secrets 告诉调用方"不用自己填"。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks?dry_run=true", manifest)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry_run 应 200: %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := decodeBody(t, rec)["default_secrets"].([]any); len(got) != 1 || got[0] != "GENET_API_KEY" {
		t.Fatalf("dry_run.default_secrets = %v，应为 [GENET_API_KEY]", decodeBody(t, rec)["default_secrets"])
	}

	// 正式提交：202 应答同样带 default_secrets。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks", manifest)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := decodeBody(t, rec)["default_secrets"].([]any); len(got) != 1 || got[0] != "GENET_API_KEY" {
		t.Fatalf("202.default_secrets = %v", decodeBody(t, rec)["default_secrets"])
	}
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)

	// 任务详情：secret_env 有绑定，且回显被遮蔽成引用名（不回显 <Secret>/<key> 位置）。
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID, "")
	if rec.Code != 200 {
		t.Fatalf("详情应 200: %d", rec.Code)
	}
	envs, _ := decodeBody(t, rec)["secret_env"].([]any)
	if len(envs) != 1 {
		t.Fatalf("secret_env = %v，应恰一条（deploy + clean 共用 Task 级绑定）", decodeBody(t, rec)["secret_env"])
	}
	binding, _ := envs[0].(map[string]any)
	if binding["name"] != "GENET_API_KEY" || binding["secret_ref"] != "GENET_API_KEY" || binding["source"] != "platform" {
		t.Fatalf("默认绑定应 {name, secret_ref=引用名, source=platform}：%v", binding)
	}

	// 显式提交体优先：不再标记 platform，回显原值。
	rec = srv.do(t, http.MethodPost, "/api/v1/tasks",
		`{"task":{"name":"it-explicit-secret","deploy":{"runner":"service-deploy","version":"1.0.0","input":"model: x"},"precheck":"auto","runners":[],"secrets":{"GENET_API_KEY":"team-a/genet-key"}}}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("显式 secrets 提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := decodeBody(t, rec)["default_secrets"].([]any); len(got) != 0 {
		t.Fatalf("显式给了 secrets 时 default_secrets 应为空：%v", got)
	}
	taskID, _ = decodeBody(t, rec)["task"].(map[string]any)["id"].(string)
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID, "")
	envs, _ = decodeBody(t, rec)["secret_env"].([]any)
	binding, _ = envs[0].(map[string]any)
	if binding["secret_ref"] != "team-a/genet-key" || binding["source"] != nil {
		t.Fatalf("显式引用应原样回显且无 source：%v", binding)
	}

}
