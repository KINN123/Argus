package api

// 部署 POD 日志"持续采集到 clean 完成"的端到端用例（D-59 / execution.md §7.2）：
// 真 PG + 真编排层 + 假执行器 + 可推送台词的假 Pod 日志源，把使用方的硬要求整条走一遍——
// 服务 Pod 日志从 deploy runner 起来开始采，deploy 成功后继续，取消后继续，
// argusd 重启后能接回来，直到 clean 跑完才停。没设 AG_TEST_DATABASE_URL 就 skip。

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/artifactpath"
	"github.com/ucm-system/testplane/server/internal/config"
	"github.com/ucm-system/testplane/server/internal/dbtest"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/orchestrator"
	"github.com/ucm-system/testplane/server/internal/ports"
	"github.com/ucm-system/testplane/server/internal/store"
)

const (
	collectPodName  = "arg-x-engine-0"
	collectNS       = "genet-infer"
	collectManifest = `{"task":{"name":"it-collect","deploy":{"runner":"service-deploy","version":"1.0.0",` +
		`"input":"model: x"},"precheck":"auto","runners":[]}}`
)

// collectSource 是可推送台词的 PodLogSource：测试随时 push，所有在跟的流立刻写出一行。
// 新开的流只收到之后的台词（不回放），"文件不再增长"才能断得干净。
type collectSource struct {
	mu   sync.Mutex
	pods []ports.PodInfo
	subs map[chan string]struct{}
}

func newCollectSource() *collectSource { return &collectSource{subs: map[chan string]struct{}{}} }

func (c *collectSource) setPods(pods []ports.PodInfo) {
	c.mu.Lock()
	c.pods = pods
	c.mu.Unlock()
}

func (c *collectSource) ListPods(context.Context, string) ([]ports.PodInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ports.PodInfo(nil), c.pods...), nil
}

func (c *collectSource) StreamLogs(ctx context.Context, _, _, _ string, opts ports.LogStreamOptions) (io.ReadCloser, error) {
	if opts.Previous {
		return io.NopCloser(strings.NewReader("")), nil
	}
	ch := make(chan string, 256)
	c.mu.Lock()
	c.subs[ch] = struct{}{}
	c.mu.Unlock()
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		for {
			select {
			case line := <-ch:
				if _, err := pw.Write([]byte(time.Now().UTC().Format(time.RFC3339Nano) + " " + line + "\n")); err != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		<-ctx.Done()
		c.mu.Lock()
		delete(c.subs, ch)
		c.mu.Unlock()
	}()
	return pr, nil
}

func (c *collectSource) push(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for ch := range c.subs {
		select {
		case ch <- line:
		default:
		}
	}
}

// collectPushUntil 反复推送一行直到它落盘（follower 可能还没开流，单次 push 会落空）。
func collectPushUntil(t *testing.T, src *collectSource, logPath, line string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		src.push(line)
		if collectFileHas(logPath, line) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	raw, _ := os.ReadFile(logPath)
	t.Fatalf("日志未出现 %q；%s 内容：\n%s", line, logPath, raw)
}

// collectAssertFrozen 断言采集已停止：继续推送也不会再写进这个文件。
func collectAssertFrozen(t *testing.T, src *collectSource, logPath string) {
	t.Helper()
	before := collectSizeOf(t, logPath)
	for i := 0; i < 5; i++ {
		src.push("must-not-be-collected")
		time.Sleep(20 * time.Millisecond)
	}
	if after := collectSizeOf(t, logPath); after != before {
		t.Fatalf("采集停止后日志仍在增长：%d → %d\n%s", before, after, collectRead(t, logPath))
	}
}

func collectFileHas(path, sub string) bool {
	raw, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(raw), sub)
}

func collectSizeOf(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return st.Size()
}

func collectRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func collectRuns(t *testing.T, st *store.Store, taskID string) []store.RunnerRun {
	t.Helper()
	runs, err := st.RunnerRuns.ListByAttempt(context.Background(), nil, taskID, 1)
	if err != nil {
		t.Fatalf("ListByAttempt: %v", err)
	}
	return runs
}

func collectRun(t *testing.T, st *store.Store, taskID string, role string) store.RunnerRun {
	t.Helper()
	for _, rr := range collectRuns(t, st, taskID) {
		if rr.Role == role {
			return rr
		}
	}
	t.Fatalf("Task %s 没有 role=%s 的执行行", taskID, role)
	return store.RunnerRun{}
}

func collectOutcome(jobName string, exit int32) ports.JobOutcome {
	return collectOutcomeOf(jobName, "succeeded", exit)
}

func collectOutcomeOf(jobName, phase string, exit int32) ports.JobOutcome {
	return ports.JobOutcome{
		Handle:   ports.JobHandle{Namespace: "argus", JobName: jobName},
		Phase:    phase,
		ExitCode: &exit,
	}
}

// startCollectedDeploy 提交一个部署模式的 Task、启动 deploy 行，并让采集器开始把服务 Pod 日志
// 落到可读布局目录。返回 Task ID 与该 Pod 的日志文件路径。
func startCollectedDeploy(t *testing.T, srv *Server, st *store.Store, src *collectSource, root string, orch *orchestrator.Scheduler) (string, string) {
	t.Helper()
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", collectManifest)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)
	if err := orch.DispatchOnce(context.Background()); err != nil {
		t.Fatalf("DispatchOnce: %v", err)
	}
	if rr := collectRun(t, st, taskID, domain.RoleDeploy); rr.Status != string(domain.RunnerRunning) {
		t.Fatalf("deploy 行 = %s，应为 running", rr.Status)
	}
	deployDir := filepath.Join(root, taskID, filepath.FromSlash(artifactpath.RunnerDir("service-deploy")))
	if err := os.MkdirAll(deployDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployDir, "deploy-state.json"), []byte(
		`{"runner":"service-deploy","namespace":"`+collectNS+`","release_name":"arg-x","phase":"ready",`+
			`"label_selector":"helm-release-name=arg-x","pods":[{"name":"`+collectPodName+`","node":"npu-7","ready":true}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	src.setPods([]ports.PodInfo{{
		Name: collectPodName, Namespace: collectNS, Phase: "Running", Node: "npu-7", Ready: true,
		Labels:     map[string]string{"helm-release-name": "arg-x"},
		Containers: []ports.ContainerInfo{{Name: "engine"}},
	}})
	podLog := filepath.Join(deployDir, "logs", collectPodName+".log")
	collectPushUntil(t, src, podLog, "line-while-deploying")
	return taskID, podLog
}

// newCollectEnv 建独立测试库上的环境；deploy runner 声明 clean_runner，提交时才会注入 clean 行。
func newCollectEnv(t *testing.T) (*Server, *store.Store, *collectSource, string) {
	t.Helper()
	dsn, err := dbtest.URL("api_collect")
	if err != nil {
		t.Fatalf("准备测试库: %v", err)
	}
	if dsn == "" {
		t.Skip("未设置 AG_TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.New(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("连接测试库: %v", err)
	}
	if err := st.SeedDefaults(ctx); err != nil {
		st.Close()
		t.Fatalf("seed: %v", err)
	}
	cat := itTestCatalog()
	deploy := cat.specs["service-deploy@1.0.0"]
	deploy.CleanRunner = "service-clean"
	cat.specs["service-deploy@1.0.0"] = deploy
	root := t.TempDir()
	cfg := &config.Config{
		APIPrefix:            "/api/v1",
		AuthMode:             "dev",
		StorageRoot:          root,
		RunnerTimeoutDefault: 4 * time.Hour,
		RunnerTimeoutMax:     24 * time.Hour,
		TaskMaxRunners:       200,
		AttemptMax:           3,
		MaxGlobalConcurrency: 20,
		SSEReplayWindow:      24 * time.Hour,
	}
	srv := New(Deps{Config: cfg, Store: st, Machines: store.NewMachines(st, nil), Catalog: cat})
	t.Cleanup(func() { st.Close() })
	return srv, st, newCollectSource(), root
}

// cancelSpyExecutor 在 stub 之上记录 Cancel 调用：取消必须真的去删 Job。
type cancelSpyExecutor struct {
	stubExecutor
	mu        sync.Mutex
	cancelled []string
}

func (e *cancelSpyExecutor) Cancel(_ context.Context, h ports.JobHandle) error {
	e.mu.Lock()
	e.cancelled = append(e.cancelled, h.JobName)
	e.mu.Unlock()
	return nil
}

// wasCancelled 等一小会儿再回答（删 Job 是编排层异步发起的）。
func (e *cancelSpyExecutor) wasCancelled(jobName string) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		found := false
		for _, name := range e.cancelled {
			if name == jobName {
				found = true
			}
		}
		e.mu.Unlock()
		if found {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// cancelledJobs 返回已请求删除的 Job 名快照（不等待），用于断言"某个 Job 没有被删"。
func (e *cancelSpyExecutor) cancelledJobs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.cancelled...)
}

// collectWaitStoppedMarker 等采集器在指定文件里写入停止标记（采集停止是异步收尾）。
func collectWaitStoppedMarker(t *testing.T, podLog, marker string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !collectFileHas(podLog, marker) {
		time.Sleep(10 * time.Millisecond)
	}
	return collectRead(t, podLog)
}

// newCollectScheduler 起一个"argusd 进程"：Run 只用它的启停语义（启动推进、退出时停采集），
// 推进与对账由用例显式驱动（各 ticker 拉到 1h，避免后台节拍干扰断言）。
// tune 可调整个别配置（如缩短取消收口的兜底窗口）。返回的 stop 等价于进程退出：停 Watch、停采集并等待收尾。
func newCollectScheduler(t *testing.T, st *store.Store, src *collectSource, root string, exec ports.Executor,
	tune ...func(*orchestrator.Config)) (*orchestrator.Scheduler, func()) {
	t.Helper()
	cfg := orchestrator.Config{
		Namespace: "argus", StorageRoot: root,
		DispatchInterval: time.Hour, WatchdogInterval: time.Hour, ReconcileInterval: time.Hour,
		GCInterval: time.Hour, DeploySampleInterval: time.Hour,
		// 共享测试库（api_collect）里留着被中断运行造成的幽灵 running 行，全局并发预算
		// 会被它们占满，新任务的 deploy 永远排不上队（MaxGlobalConcurrency 默认 20）。
		// 测试一次只跑一条管道，把上限放到不可能撞上。
		MaxGlobalConcurrency: 500,
	}
	for _, f := range tune {
		f(&cfg)
	}
	orch, err := orchestrator.New(orchestrator.Options{
		Store: st, Machines: store.NewMachines(st, nil), Executor: exec, PodLogs: src,
		Config: cfg,
		Logf:   t.Logf,
	})
	if err != nil {
		t.Fatalf("orchestrator.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = orch.Run(ctx)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return orch, stop
}

func TestIT_ServiceLogsCollectedUntilCleanFinished(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	ctx := context.Background()

	// deploy 行启动即起采集会话；runner 写出 deploy-state.json 后会话解析定位键并发现 Pod。
	exec := &cancelSpyExecutor{}
	orch, stop := newCollectScheduler(t, st, src, root, exec)
	taskID, podLog := startCollectedDeploy(t, srv, st, src, root, orch)
	deploy := collectRun(t, st, taskID, domain.RoleDeploy)

	// deploy 成功退出（服务 ready）：采集不能停，后续 precheck 期间日志继续追加。
	if err := orch.JobFinished(ctx, collectOutcome(deploy.JobID, 0)); err != nil {
		t.Fatalf("deploy JobFinished: %v", err)
	}
	if err := orch.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce(precheck): %v", err)
	}
	if rr := collectRun(t, st, taskID, domain.RolePreCheck); rr.Status != string(domain.RunnerRunning) {
		t.Fatalf("precheck 行 = %s，应为 running", rr.Status)
	}
	collectPushUntil(t, src, podLog, "line-after-deploy-ready")

	// 取消走线上同一条路径：POST /tasks/{id}/cancel 只落意图（Task → cancelling、进行中的 runner
	// 打 cancel_requested、未开始的 skip、clean 保持 pending）；Job 由 controller 在下一轮推进时删除，
	// 执行记录随之落 canceled，clean 置 queued 等调度器派发。服务此时还活着，日志必须继续采。
	precheck := collectRun(t, st, taskID, domain.RolePreCheck)
	res := srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/cancel", "")
	if res.Code != http.StatusAccepted {
		t.Fatalf("取消应 202: %d %s", res.Code, res.Body.String())
	}
	if rr := collectRun(t, st, taskID, domain.RolePreCheck); rr.Status != string(domain.RunnerRunning) || !rr.CancelRequested {
		t.Fatalf("取消接口只落意图：precheck 应仍为 running 且带 cancel_requested，得到 %s / %v", rr.Status, rr.CancelRequested)
	}
	if err := orch.AdvanceOnce(ctx); err != nil {
		t.Fatalf("AdvanceOnce: %v", err)
	}
	if rr := collectRun(t, st, taskID, domain.RolePreCheck); rr.Status != string(domain.RunnerCanceled) {
		t.Fatalf("controller 推进后 precheck 行 = %s，应为 canceled", rr.Status)
	}
	if !exec.wasCancelled(precheck.JobID) {
		t.Fatalf("取消后必须删除进行中的 Job（%s），否则它会一直跑到自己结束", precheck.JobID)
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCancelling) {
		t.Fatalf("取消后 Task = %s，应为 cancelling", tk.Status)
	}
	if rr := collectRun(t, st, taskID, domain.RoleClean); rr.Status != string(domain.RunnerQueued) {
		t.Fatalf("取消后 clean 行 = %s，应为 queued", rr.Status)
	}
	collectPushUntil(t, src, podLog, "line-after-cancel")

	// argusd 在 clean 跑完之前重启：旧会话收尾并留下停止标记，新进程在启动序列里把采集接回来
	// （cancelling 的 Task 也必须兜底，否则重启后的取消路径会提前断采）。
	stop()
	if !collectFileHas(podLog, "--- [collection stopped: argusd shutting down at ") {
		t.Fatalf("进程退出时应给在采文件补停止标记：\n%s", collectRead(t, podLog))
	}
	orch, _ = newCollectScheduler(t, st, src, root, exec)
	// 不显式调 ReconcileOnce：采集恢复必须是进程启动序列的一部分（线上重启后到第一次对账节拍
	// 最长 30s，期间 clean 可能已经跑完），这里只依赖 Run 的启动动作。
	collectPushUntil(t, src, podLog, "line-after-restart")

	// 重启后的调度循环必须能派发 cancelling Task 下排队中的 clean（C-4.2 / C-6.1）。
	if err := orch.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce(clean): %v", err)
	}
	clean := collectRun(t, st, taskID, domain.RoleClean)
	if clean.Status != string(domain.RunnerRunning) {
		t.Fatalf("clean 行 = %s，应为 running（cancelling 下 queued 的 clean 必须被派发）", clean.Status)
	}
	collectPushUntil(t, src, podLog, "line-while-cleaning")

	// clean 跑着的时候推进节拍照常运行（线上约每秒一次）。Task 不能抢先落 canceled：否则
	// effectCloseActive 会把运行中的 clean 改写成 canceled，采集也在 clean 结束前停止
	// （真机联调时 clean 不到一秒就跑完，才没有暴露成服务部署泄漏）。
	if err := orch.AdvanceOnce(ctx); err != nil {
		t.Fatalf("AdvanceOnce(while cleaning): %v", err)
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCancelling) {
		t.Fatalf("clean 运行期间 Task = %s，应保持 cancelling 等 clean 结束", tk.Status)
	}
	if rr := collectRun(t, st, taskID, domain.RoleClean); rr.Status != string(domain.RunnerRunning) {
		t.Fatalf("clean 运行期间执行记录被改写成 %s，应为 running", rr.Status)
	}
	collectPushUntil(t, src, podLog, "line-cleaning-still-running")

	// clean 完成：写 clean finished 并停止；之后不再增长。
	if err := orch.JobFinished(ctx, collectOutcome(clean.JobID, 0)); err != nil {
		t.Fatalf("clean JobFinished: %v", err)
	}
	content := collectWaitStoppedMarker(t, podLog, "--- [collection stopped: clean finished at ")
	if !strings.Contains(content, "--- [collection stopped: clean finished at ") {
		t.Fatalf("clean 完成后应写入 clean finished 停止标记：\n%s", content)
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCanceled) {
		t.Fatalf("clean 完成后 Task = %s，应为 canceled", tk.Status)
	}
	collectAssertFrozen(t, src, podLog)

	// 读取端与采集端必须指向同一个目录：/deploy/logs 读得到这份日志，/deploy 读得到 Pod 快照。
	rec := srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/deploy/logs?pod="+collectPodName, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("deploy/logs 应 200: %d %s", rec.Code, rec.Body.String())
	}
	logs := decodeBody(t, rec)
	entries, _ := logs["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("entries = %v，应有一条", logs["entries"])
	}
	if text, _ := entries[0].(map[string]any)["text"].(string); !strings.Contains(text, "line-while-cleaning") {
		t.Fatalf("/deploy/logs 应读到可读布局目录下的日志，得到：\n%s", text)
	}
	rec = srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/deploy", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("deploy 快照应 200: %d %s", rec.Code, rec.Body.String())
	}
	if pods, _ := decodeBody(t, rec)["pods"].([]any); len(pods) != 1 {
		t.Fatalf("/deploy 的 pods 应来自归档副本 deploy-state.json，得到 %v", decodeBody(t, rec))
	}
}

// TestIT_ServiceLogsStopWhenCleanFails：clean **失败**同样是 clean 行终态——采集照常写
// clean finished 并停止，Task 照常落 canceled（clean 失败只记 cleanup_failed，不改终态）。
// 失败路径的收尾不带执行行，编排层必须自己按 key 补取，否则停止原因会退化成别的标记。
func TestIT_ServiceLogsStopWhenCleanFails(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	ctx := context.Background()
	orch, _ := newCollectScheduler(t, st, src, root, &cancelSpyExecutor{})
	taskID, podLog := startCollectedDeploy(t, srv, st, src, root, orch)
	deploy := collectRun(t, st, taskID, domain.RoleDeploy)
	if err := orch.JobFinished(ctx, collectOutcome(deploy.JobID, 0)); err != nil {
		t.Fatalf("deploy JobFinished: %v", err)
	}

	// 取消：刚放行的 precheck 还没启动，随取消被 skip；clean 置 queued 并在同一轮被派发。
	res := srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/cancel", "")
	if res.Code != http.StatusAccepted {
		t.Fatalf("取消应 202: %d %s", res.Code, res.Body.String())
	}
	if err := orch.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce(clean): %v", err)
	}
	clean := collectRun(t, st, taskID, domain.RoleClean)
	if clean.Status != string(domain.RunnerRunning) {
		t.Fatalf("clean 行 = %s，应为 running", clean.Status)
	}
	collectPushUntil(t, src, podLog, "line-while-cleaning")

	// clean 失败：采集仍以 clean finished 收尾并停止。
	if err := orch.JobFinished(ctx, collectOutcomeOf(clean.JobID, "failed", 1)); err != nil {
		t.Fatalf("clean JobFinished(failed): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !collectFileHas(podLog, "--- [collection stopped: clean finished at ") {
		time.Sleep(10 * time.Millisecond)
	}
	content := collectRead(t, podLog)
	if !strings.Contains(content, "--- [collection stopped: clean finished at ") {
		t.Fatalf("clean 失败后也应写入 clean finished 停止标记：\n%s", content)
	}
	if strings.Contains(content, "collection stopped: task finished") {
		t.Fatalf("停止原因不应退化为 task finished：\n%s", content)
	}
	if rr := collectRun(t, st, taskID, domain.RoleClean); rr.Status != string(domain.RunnerFailed) {
		t.Fatalf("clean 行 = %s，应为 failed", rr.Status)
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCanceled) {
		t.Fatalf("clean 失败后 Task = %s，仍应为 canceled（clean 失败不改终态）", tk.Status)
	}
	collectAssertFrozen(t, src, podLog)
}

// TestIT_CancelWhileCleanRunningWaitsForClean：clean 已经在跑时才取消（典型：deploy 失败后的
// 回收期间用户点了取消）。取消意图会给所有进行中的行打 cancel_requested，clean 也不例外；
// controller 不能据此删除 clean 的 Job——服务回收必须完成，Task 等 clean 结束再落 canceled，
// 采集也以 clean finished 收尾。
func TestIT_CancelWhileCleanRunningWaitsForClean(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	ctx := context.Background()

	exec := &cancelSpyExecutor{}
	orch, _ := newCollectScheduler(t, st, src, root, exec)
	taskID, podLog := startCollectedDeploy(t, srv, st, src, root, orch)
	deploy := collectRun(t, st, taskID, domain.RoleDeploy)

	// deploy 失败：clean finally 排程并派发，Task 在 clean 结束前保持非终态。
	if err := orch.JobFinished(ctx, collectOutcomeOf(deploy.JobID, "failed", 1)); err != nil {
		t.Fatalf("deploy JobFinished(failed): %v", err)
	}
	if err := orch.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce(clean): %v", err)
	}
	clean := collectRun(t, st, taskID, domain.RoleClean)
	if clean.Status != string(domain.RunnerRunning) {
		t.Fatalf("clean 行 = %s，应为 running", clean.Status)
	}
	collectPushUntil(t, src, podLog, "line-while-cleaning")

	// clean 运行中取消：意图落到包括 clean 在内的进行中行上。
	res := srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/cancel", "")
	if res.Code != http.StatusAccepted {
		t.Fatalf("取消应 202: %d %s", res.Code, res.Body.String())
	}
	clean = collectRun(t, st, taskID, domain.RoleClean)
	if clean.Status != string(domain.RunnerRunning) || !clean.CancelRequested {
		t.Fatalf("取消意图应给运行中的 clean 打标而不改状态：得到 %s / %v", clean.Status, clean.CancelRequested)
	}

	// controller 推进若干轮：clean 的 Job 不能被删，Task 也不能落终态。
	for i := 0; i < 3; i++ {
		if err := orch.AdvanceOnce(ctx); err != nil {
			t.Fatalf("AdvanceOnce #%d: %v", i+1, err)
		}
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCancelling) {
		t.Fatalf("clean 运行期间 Task = %s，应保持 cancelling 等 clean 结束", tk.Status)
	}
	if rr := collectRun(t, st, taskID, domain.RoleClean); rr.Status != string(domain.RunnerRunning) {
		t.Fatalf("clean 执行记录被改写成 %s，应为 running（取消不能停掉 clean）", rr.Status)
	}
	time.Sleep(200 * time.Millisecond) // 删 Job 是异步发起的：留出时间，确认确实没有针对 clean 的删除
	for _, name := range exec.cancelledJobs() {
		if name == clean.JobID {
			t.Fatalf("取消不应删除运行中的 clean Job（%s）：服务回收会半途而废", clean.JobID)
		}
	}
	collectPushUntil(t, src, podLog, "line-after-cancel-while-cleaning")

	// clean 完成：Task 才落 canceled，采集以 clean finished 收尾。
	if err := orch.JobFinished(ctx, collectOutcome(clean.JobID, 0)); err != nil {
		t.Fatalf("clean JobFinished: %v", err)
	}
	content := collectWaitStoppedMarker(t, podLog, "--- [collection stopped: clean finished at ")
	if !strings.Contains(content, "--- [collection stopped: clean finished at ") {
		t.Fatalf("clean 完成后应写入 clean finished 停止标记：\n%s", content)
	}
	if strings.Contains(content, "collection stopped: task canceled") {
		t.Fatalf("停止原因不应是 task canceled 兜底：\n%s", content)
	}
	if rr := collectRun(t, st, taskID, domain.RoleClean); rr.Status != string(domain.RunnerSucceeded) {
		t.Fatalf("clean 行 = %s，应为 succeeded", rr.Status)
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCanceled) {
		t.Fatalf("clean 完成后 Task = %s，应为 canceled", tk.Status)
	}
	collectAssertFrozen(t, src, podLog)
}

// TestIT_CancelSettleFallbackStopsLongClean：clean 迟迟不结束（例如 Genet 不可达、验证循环空转）时，
// 取消收口不能无限等——进入 cancelling 超过兜底窗口（02 R7，默认 2 分钟）就停掉 clean 并落 canceled。
// 窗口在用例里调短，不等真实的 2 分钟。
func TestIT_CancelSettleFallbackStopsLongClean(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	ctx := context.Background()

	const window = 500 * time.Millisecond
	exec := &cancelSpyExecutor{}
	orch, _ := newCollectScheduler(t, st, src, root, exec, func(c *orchestrator.Config) {
		c.CancelSettleTimeout = window
	})
	taskID, podLog := startCollectedDeploy(t, srv, st, src, root, orch)
	deploy := collectRun(t, st, taskID, domain.RoleDeploy)

	// deploy 失败 → clean 运行中；此时取消，clean 一直不结束。
	if err := orch.JobFinished(ctx, collectOutcomeOf(deploy.JobID, "failed", 1)); err != nil {
		t.Fatalf("deploy JobFinished(failed): %v", err)
	}
	if err := orch.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce(clean): %v", err)
	}
	clean := collectRun(t, st, taskID, domain.RoleClean)
	if clean.Status != string(domain.RunnerRunning) {
		t.Fatalf("clean 行 = %s，应为 running", clean.Status)
	}
	res := srv.do(t, http.MethodPost, "/api/v1/tasks/"+taskID+"/cancel", "")
	if res.Code != http.StatusAccepted {
		t.Fatalf("取消应 202: %d %s", res.Code, res.Body.String())
	}

	// 兜底窗口内：照常等 clean。
	if err := orch.AdvanceOnce(ctx); err != nil {
		t.Fatalf("AdvanceOnce(in window): %v", err)
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCancelling) {
		t.Fatalf("兜底窗口内 Task = %s，应保持 cancelling 等 clean", tk.Status)
	}

	// 超过窗口：不再等——clean 的 Job 被删除、执行记录落 canceled、Task 落 canceled、采集停止。
	time.Sleep(window + 150*time.Millisecond)
	if err := orch.AdvanceOnce(ctx); err != nil {
		t.Fatalf("AdvanceOnce(after window): %v", err)
	}
	if tk, _ := st.Tasks.Get(ctx, nil, taskID); tk.Status != string(domain.TaskCanceled) {
		t.Fatalf("超过兜底窗口后 Task = %s，应落 canceled", tk.Status)
	}
	if rr := collectRun(t, st, taskID, domain.RoleClean); rr.Status != string(domain.RunnerCanceled) {
		t.Fatalf("超过兜底窗口后 clean 行 = %s，应为 canceled", rr.Status)
	}
	if !exec.wasCancelled(clean.JobID) {
		t.Fatalf("兜底收口应删除仍在运行的 clean Job（%s）", clean.JobID)
	}
	content := collectWaitStoppedMarker(t, podLog, "--- [collection stopped: task canceled at ")
	if !strings.Contains(content, "collection stopped: task canceled") {
		t.Fatalf("兜底收口后应以 task canceled 停止采集：\n%s", content)
	}
}

// TestIT_DeployLogsEmptyReasonsAndContainers 覆盖 /deploy/logs 读取端的两处修复：
//   - 0 Pod 时 message 说清断在哪一环（没有 Pod 快照 / 有快照但采集器没写日志 / 采集器没匹配到 Pod）；
//   - 多容器 Pod 每个容器一条流：列得出也读得到，?container= 选流，未知容器 404。
func TestIT_DeployLogsEmptyReasonsAndContainers(t *testing.T) {
	srv, _, _, root := newCollectEnv(t)
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", collectManifest)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)
	deployDir := filepath.Join(root, taskID, filepath.FromSlash(artifactpath.RunnerDir("service-deploy")))
	logsDir := filepath.Join(deployDir, "logs")
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(deployDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o770); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	get := func(query string) map[string]any {
		t.Helper()
		res := srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/deploy/logs"+query, "")
		return requireStatus(t, res, http.StatusOK)
	}
	firstEntry := func(body map[string]any) map[string]any {
		t.Helper()
		entries, _ := body["entries"].([]any)
		if len(entries) != 1 {
			t.Fatalf("entries = %v，应恰好一条", body["entries"])
		}
		return entries[0].(map[string]any)
	}

	// 1) 连 deploy-state.json 都没有：排队中 / Pod 已回收。
	if msg, _ := get("")["message"].(string); msg != "当前没有 Deploy Pod（排队中或 Pod 已回收）" {
		t.Fatalf("无 Pod 快照时的 message = %q", msg)
	}

	// 2) runner 已记录 Pod，但采集器还没写出任何日志。
	//    （Pod 快照以编排层归档到 Task 根目录的副本为准——本用例不起编排层，直接落归档副本。）
	snapshot := `{"namespace":"` + collectNS + `","release_name":"arg-x","phase":"ready","pods":[{"name":"` + collectPodName + `"}]}`
	write("deploy-state.json", snapshot)
	if err := os.WriteFile(filepath.Join(root, taskID, "deploy-state.json"), []byte(snapshot), 0o644); err != nil {
		t.Fatal(err)
	}
	if msg, _ := get("")["message"].(string); !strings.Contains(msg, "部署已记录 1 个 Pod（"+collectPodName+"）") {
		t.Fatalf("有 Pod 快照但无日志时的 message = %q", msg)
	}
	// 快照里有的 Pod 即使还没有日志文件，带 ?pod= 请求也是 200 + "尚未落盘"（不是 404）；
	// 响应带日志目录引用，前端下载落盘日志不再自己拼路径。
	body := get("?pod=" + collectPodName)
	if msg, _ := body["message"].(string); !strings.Contains(msg, "日志文件尚未落盘") {
		t.Fatalf("Pod 尚无日志文件时带 ?pod= 应 200 并说明尚未落盘：%v", body)
	}
	if dir, _ := body["log_dir"].(string); dir != artifactpath.RunnerDir("service-deploy")+"/logs" {
		t.Fatalf("log_dir = %q，应为可读布局下 deploy runner 的日志目录", dir)
	}

	// 2b) 采集器已发现 Pod 但没有读取 Pod 日志的权限（现场：chart 的集群只读 Role 漏了 pods/log get）：
	//     响应带出 collector_error、容器拓扑（单容器 Pod 的日志流是默认容器 ""）与开流失败原文，
	//     message 说明是权限问题——而不是一律"采集器还没写出"。
	write("logs/pods.json", `{"namespace":"`+collectNS+`","access_error":"no permission to read pod logs in namespace `+collectNS+
		`","pods":[{"name":"`+collectPodName+`","ready":true,"containers":[{"name":"mock","log_error":"pods \"`+collectPodName+
		`\" is forbidden: cannot get resource \"pods/log\"","log_error_since":"2026-12-05T12:00:00Z"}]}]}`)
	body = get("?pod=" + collectPodName)
	if ce, _ := body["collector_error"].(string); !strings.Contains(ce, "no permission to read pod logs") {
		t.Fatalf("无权限时响应应带 collector_error：%v", body)
	}
	if msg, _ := body["message"].(string); !strings.Contains(msg, "没有读取 "+collectNS+" 命名空间 Pod 日志的权限") || !strings.Contains(msg, "日志文件尚未落盘") {
		t.Fatalf("无权限时的 message 应说明是权限问题：%q", msg)
	}
	snapPods, _ := body["pods"].([]any)
	if len(snapPods) != 1 {
		t.Fatalf("尚未落盘时也应给出采集器快照里的 Pod（供前端拼文件名）：%v", body["pods"])
	}
	snapContainers, _ := snapPods[0].(map[string]any)["containers"].([]any)
	if len(snapContainers) != 1 || snapContainers[0].(map[string]any)["name"] != "" || snapContainers[0].(map[string]any)["size_bytes"].(float64) != 0 {
		t.Fatalf("单容器 Pod 的容器流应是默认容器（size 0）：%v", snapPods[0])
	}
	if le, _ := snapContainers[0].(map[string]any)["log_error"].(string); !strings.Contains(le, `cannot get resource "pods/log"`) {
		t.Fatalf("容器的开流失败应原样带出：%v", snapContainers[0])
	}
	// 快照里没有的容器：404 container_not_found，可选项是快照给出的日志流（默认容器 ""）。
	cres := srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/deploy/logs?pod="+collectPodName+"&container=vllm", "")
	cbody := requireError(t, cres, http.StatusNotFound, domain.CodeNotFound)
	detail := detailOf(t, cbody)
	if reason, _ := detail["reason"].(string); reason != "container_not_found" {
		t.Fatalf("快照里没有的容器应 404 container_not_found：%s", cres.Body.String())
	}
	if avail, _ := detail["available_containers"].([]any); len(avail) != 1 || avail[0] != "" {
		t.Fatalf("available_containers 应为默认容器 [\"\"]：%v", detail["available_containers"])
	}
	if entries, _ := get("?pod=" + collectPodName + "&container=")["entries"].([]any); len(entries) != 0 {
		t.Fatalf("默认容器尚未落盘时 entries 应为空")
	}

	// 3) 采集器已启动（写了 pods.json）但没匹配到 Pod。
	write("logs/pods.json", `{"pods":[]}`)
	if msg, _ := get("")["message"].(string); !strings.Contains(msg, "采集器已启动但还没有匹配到服务 Pod") {
		t.Fatalf("采集器未匹配到 Pod 时的 message = %q", msg)
	}
	if err := os.Remove(filepath.Join(logsDir, "pods.json")); err != nil {
		t.Fatal(err)
	}

	// 4) 多容器：缺省读第一条流，?container= 选流，未知容器 404 并给出可选项。
	write("logs/"+collectPodName+".router.1.log", "router-old\n")
	write("logs/"+collectPodName+".router.log", "router-line\n")
	write("logs/"+collectPodName+".decode.log", "decode-line\n")
	body = get("")
	pods, _ := body["pods"].([]any)
	if len(pods) != 1 {
		t.Fatalf("pods = %v", body["pods"])
	}
	containers, _ := pods[0].(map[string]any)["containers"].([]any)
	if len(containers) != 2 {
		t.Fatalf("pods[].containers = %v，多容器 Pod 应列出两条流", pods[0])
	}
	if names := []string{containers[0].(map[string]any)["name"].(string), containers[1].(map[string]any)["name"].(string)}; names[0] != "decode" || names[1] != "router" {
		t.Fatalf("containers = %v", names)
	}
	// readAllLines 的既有语义：每个文件末尾换行保留一个空行，这里只比较去掉末尾换行的正文。
	textOf := func(entry map[string]any) string {
		return strings.TrimRight(entry["text"].(string), "\n")
	}
	if entry := firstEntry(body); entry["container"] != "decode" || textOf(entry) != "decode-line" {
		t.Fatalf("缺省应读第一条流 decode：%v", entry)
	}
	if entry := firstEntry(get("?container=router")); entry["container"] != "router" || textOf(entry) != "router-old\n\nrouter-line" {
		t.Fatalf("?container=router 应按时间正序拼接滚段与活动段：%v", entry)
	}
	res := srv.do(t, http.MethodGet, "/api/v1/tasks/"+taskID+"/deploy/logs?container=vllm", "")
	body = requireError(t, res, http.StatusNotFound, domain.CodeNotFound)
	if reason, _ := detailOf(t, body)["reason"].(string); reason != "container_not_found" {
		t.Fatalf("未知容器应 404 container_not_found：%s", res.Body.String())
	}

	// 5) 默认容器（<pod>.log）优先于具名容器。
	write("logs/"+collectPodName+".log", "main-line\n")
	if entry := firstEntry(get("")); entry["container"] != "" || textOf(entry) != "main-line" {
		t.Fatalf("缺省应优先读默认容器：%v", entry)
	}

	// 6) 文件存在但只有采集器标记行（采集窗口里没采到任何真实日志，如整段无权限）：
	//    正常读取路径也要给出真实原因的 message，不能让人对着一行停止标记猜。
	//    （快照恢复成 2b 的无权限状态——真实现场里它一直都在。）
	write("logs/pods.json", `{"namespace":"`+collectNS+`","access_error":"no permission to read pod logs","pods":[{"name":"`+collectPodName+`","ready":true,"containers":[{"name":"mock","log_error":"pods \"`+collectPodName+`\" is forbidden"}]}]}`)
	write("logs/"+collectPodName+".log", "--- [collection stopped: clean finished at 2026-12-05T13:05:04Z] ---\n")
	body = get("")
	if !strings.Contains(textOf(firstEntry(body)), "collection stopped") {
		t.Fatalf("标记行应原样返回：%v", firstEntry(body))
	}
	if msg, _ := body["message"].(string); !strings.Contains(msg, "只有采集标记") || !strings.Contains(msg, "没有读取 "+collectNS+" 命名空间 Pod 日志的权限") {
		t.Fatalf("只有标记行时 message 应给出真实原因（权限）：%q", msg)
	}
}
