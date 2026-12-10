package api

// 失败码落库的端到端验收（issue #259 / #253）：真 PG + 真编排层 + stub 执行器，
// 断言执行器/runner/deploy-state 已经算对的码**真的落进 task_runners.error_code 与 error jsonb**，
// 并且 Task 终态按 §7.5 映射（DEPLOY_BLOCKED → service_unavailable，可重试）。
//
// 现有 collect IT 都没给编排层传 Validator，归类分支从未被 IT 覆盖；本文件补上。
// 没设 AG_TEST_DATABASE_URL 就 skip。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/artifactpath"
	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/orchestrator"
	"github.com/ucm-system/testplane/server/internal/ports"
	"github.com/ucm-system/testplane/server/internal/report"
	"github.com/ucm-system/testplane/server/internal/store"
)

// newFailureCodeScheduler 与 newCollectScheduler 同构，但**带 Validator**（归类分支的前提：
// s.validator != nil && StorageRoot != ""）。
func newFailureCodeScheduler(t *testing.T, st *store.Store, src *collectSource, root string) *orchestrator.Scheduler {
	t.Helper()
	orch, err := orchestrator.New(orchestrator.Options{
		Store: st, Machines: store.NewMachines(st, nil), Executor: stubExecutor{}, PodLogs: src,
		Validator: &report.Validator{MaxBytes: 1 << 20},
		Config: orchestrator.Config{
			Namespace: "argus", StorageRoot: root,
			DispatchInterval: time.Hour, WatchdogInterval: time.Hour, ReconcileInterval: time.Hour,
			GCInterval: time.Hour, DeploySampleInterval: time.Hour,
			MaxGlobalConcurrency: 500, // 共享测试库里的幽灵 running 行会占满默认预算
		},
		Logf: t.Logf,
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
	t.Cleanup(func() {
		once.Do(func() {
			cancel()
			<-done
		})
	})
	return orch
}

// startFailureCodeDeploy 提交部署模式 Task 并把 deploy 行派发到 running，返回 Task ID 与 deploy 行。
func startFailureCodeDeploy(t *testing.T, srv *Server, st *store.Store, orch *orchestrator.Scheduler) (string, store.RunnerRun) {
	t.Helper()
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", collectManifest)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)
	if err := orch.DispatchOnce(context.Background()); err != nil {
		t.Fatalf("DispatchOnce: %v", err)
	}
	deploy := collectRun(t, st, taskID, domain.RoleDeploy)
	if deploy.Status != string(domain.RunnerRunning) {
		t.Fatalf("deploy 行 = %s，应为 running", deploy.Status)
	}
	return taskID, deploy
}

// writeRunnerDeployState 把 deploy-state.json 写进该执行记录自己的产物目录（与编排层读取路径同一定义）。
func writeRunnerDeployState(t *testing.T, root string, rr store.RunnerRun, body string) {
	t.Helper()
	dir := filepath.Join(root, rr.TaskID,
		filepath.FromSlash(artifactpath.RunnerDir(artifactpath.NameForLayout(rr.AttemptNo, rr.InputRef, rr.Name))))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deploy-state.json"), []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
}

// runnerFailure 读落库的 error jsonb（runner 记录的可重试性以实例字段为准）。
func runnerFailure(t *testing.T, rr store.RunnerRun) domain.Failure {
	t.Helper()
	var f domain.Failure
	if len(rr.Error) == 0 {
		t.Fatalf("runner %s 没有落 error jsonb（error_code=%v）", rr.Name, rr.ErrorCode)
	}
	if err := json.Unmarshal(rr.Error, &f); err != nil {
		t.Fatalf("error jsonb 不是合法 Failure: %v（%s）", err, rr.Error)
	}
	return f
}

// finishCleanToTerminal 把 clean finally 跑完，让 Task 落终态（deploy 失败会排程 clean）。
func finishCleanToTerminal(t *testing.T, st *store.Store, orch *orchestrator.Scheduler, taskID string) string {
	t.Helper()
	ctx := context.Background()
	if err := orch.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce(clean): %v", err)
	}
	clean := collectRun(t, st, taskID, domain.RoleClean)
	if clean.Status != string(domain.RunnerRunning) {
		t.Fatalf("clean 行 = %s，应为 running", clean.Status)
	}
	if err := orch.JobFinished(ctx, collectOutcome(clean.JobID, 0)); err != nil {
		t.Fatalf("clean JobFinished: %v", err)
	}
	tk, err := st.Tasks.Get(ctx, nil, taskID)
	if err != nil {
		t.Fatalf("Tasks.Get: %v", err)
	}
	return tk.Status
}

// TestIT_FailureCodeDeployBlockedLands：deploy runner 自己写的 DEPLOY_BLOCKED 落库，
// 且 Task 终态映射成 service_unavailable（可重试）——#253 的验收在编排层端到端成立。
func TestIT_FailureCodeDeployBlockedLands(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	orch := newFailureCodeScheduler(t, st, src, root)
	taskID, deploy := startFailureCodeDeploy(t, srv, st, orch)

	writeRunnerDeployState(t, root, deploy, `{"release_name":"arg-x","namespace":"genet-infer",`+
		`"phase":"blocked","reason":"values 未声明 service.role",`+
		`"failure":{"code":"DEPLOY_BLOCKED","reason":"blocked",`+
		`"message":"stack values missing service.role (issue #244)"}}`)

	if err := orch.JobFinished(context.Background(), collectOutcomeOf(deploy.JobID, "failed", 1)); err != nil {
		t.Fatalf("deploy JobFinished(failed): %v", err)
	}
	rr := collectRun(t, st, taskID, domain.RoleDeploy)
	if rr.Status != string(domain.RunnerFailed) || rr.ErrorCode == nil || *rr.ErrorCode != domain.CodeDeployBlocked {
		t.Fatalf("deploy 行应落 DEPLOY_BLOCKED，得到 status=%s error_code=%v", rr.Status, rr.ErrorCode)
	}
	f := runnerFailure(t, rr)
	if !f.Retryable || f.Detail["reason"] != "blocked" {
		t.Fatalf("DEPLOY_BLOCKED 应可重试且 detail.reason=blocked，得到 %+v", f)
	}
	if status := finishCleanToTerminal(t, st, orch, taskID); status != string(domain.TaskServiceUnavailable) {
		t.Fatalf("Task 终态 = %s，应为 service_unavailable（DEPLOY_BLOCKED 可重试）", status)
	}
}

// TestIT_FailureCodePodAbnormalLands：Pod 异常终止（StartError + exit 128）必须落
// EXECUTOR_POD_ERROR（可重试），不能因为退出码非零落 RUNNER_NONZERO_EXIT——#259 的现场。
func TestIT_FailureCodePodAbnormalLands(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	orch := newFailureCodeScheduler(t, st, src, root)
	taskID, deploy := startFailureCodeDeploy(t, srv, st, orch)

	// 现场形态：容器从未启动，退出码 128，K8sReason=StartError（message 前缀已是 EXECUTOR_POD_ERROR）。
	exit := int32(128)
	out := ports.JobOutcome{
		Handle:    ports.JobHandle{Namespace: "argus", JobName: deploy.JobID},
		Phase:     "failed",
		ExitCode:  &exit,
		K8sReason: "StartError",
		Message: "EXECUTOR_POD_ERROR: failed to create containerd task: OCI runtime create failed: " +
			"runc create failed: unable to start container process: error during container init: " +
			"error setting cgroup config for procHooks process: unable to freeze: unknown",
	}
	if err := orch.JobFinished(context.Background(), out); err != nil {
		t.Fatalf("deploy JobFinished(pod abnormal): %v", err)
	}
	rr := collectRun(t, st, taskID, domain.RoleDeploy)
	if rr.ErrorCode == nil || *rr.ErrorCode != domain.CodeExecutorPodError {
		t.Fatalf("Pod 异常终止应落 EXECUTOR_POD_ERROR，得到 %v", rr.ErrorCode)
	}
	f := runnerFailure(t, rr)
	if !f.Retryable {
		t.Fatalf("EXECUTOR_POD_ERROR 应可重试（换节点/重调度），得到 %+v", f)
	}
	if f.Detail["k8s_reason"] != "StartError" || f.Detail["exit_code"] != float64(128) {
		t.Fatalf("detail 应保留 k8s_reason/exit_code，得到 %+v", f.Detail)
	}
	// 平台侧错误不改终态语义：Task 仍是 failed（DecideTaskOutcome 不按这个码改终态）。
	if status := finishCleanToTerminal(t, st, orch, taskID); status != string(domain.TaskFailed) {
		t.Fatalf("Task 终态 = %s，应为 failed", status)
	}
}

// TestIT_FailureCodeDeployWindowTimeoutLands：部署超窗（timeout 相位）按最近一份 deploy-state
// 快照归类 DEPLOY_BLOCKED(detail.reason=timeout) → Task service_unavailable，
// 而不是 RUNNER_TIMEOUT → platformTimeout → failed（execution.md §9.3「超窗」）。
func TestIT_FailureCodeDeployWindowTimeoutLands(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	orch := newFailureCodeScheduler(t, st, src, root)
	taskID, deploy := startFailureCodeDeploy(t, srv, st, orch)

	// runner 还在 deploying 就被平台终止（runner 自己不判超时）。
	writeRunnerDeployState(t, root, deploy, `{"release_name":"arg-x","namespace":"genet-infer",`+
		`"genet_status":"deployed","phase":"deploying","waited_seconds":259200,`+
		`"reason":"release deployed but callInfo.endpoint is still pending"}`)

	if err := orch.JobFinished(context.Background(), collectOutcomeOf(deploy.JobID, "timeout", 143)); err != nil {
		t.Fatalf("deploy JobFinished(timeout): %v", err)
	}
	rr := collectRun(t, st, taskID, domain.RoleDeploy)
	if rr.ErrorCode == nil || *rr.ErrorCode != domain.CodeDeployBlocked {
		t.Fatalf("部署超窗应落 DEPLOY_BLOCKED，得到 %v", rr.ErrorCode)
	}
	f := runnerFailure(t, rr)
	if !f.Retryable || f.Detail["reason"] != "timeout" || f.Detail["deploy_phase"] != "deploying" {
		t.Fatalf("应落 DEPLOY_BLOCKED(reason=timeout, deploy_phase=deploying)，得到 %+v", f)
	}
	if status := finishCleanToTerminal(t, st, orch, taskID); status != string(domain.TaskServiceUnavailable) {
		t.Fatalf("Task 终态 = %s，应为 service_unavailable（超窗可重试）", status)
	}
}

// TestIT_FailureCodeImagePullLands：执行器只把 IMAGE_PULL_FAILED 写进 message 前缀，
// 编排层必须还原成码（否则落 INTERNAL_ERROR，运营分不清是集群还是 runner）。
func TestIT_FailureCodeImagePullLands(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	orch := newFailureCodeScheduler(t, st, src, root)
	taskID, deploy := startFailureCodeDeploy(t, srv, st, orch)

	out := ports.JobOutcome{
		Handle: ports.JobHandle{Namespace: "argus", JobName: deploy.JobID},
		Phase:  "failed",
		Message: "IMAGE_PULL_FAILED: Back-off pulling image \"registry/argus/service-deploy:1.0.0\": " +
			"manifest unknown",
	}
	if err := orch.JobFinished(context.Background(), out); err != nil {
		t.Fatalf("deploy JobFinished(image pull): %v", err)
	}
	rr := collectRun(t, st, taskID, domain.RoleDeploy)
	if rr.ErrorCode == nil || *rr.ErrorCode != domain.CodeImagePullFailed {
		t.Fatalf("镜像拉取失败应落 IMAGE_PULL_FAILED，得到 %v", rr.ErrorCode)
	}
	if !runnerFailure(t, rr).Retryable {
		t.Fatal("IMAGE_PULL_FAILED 应可重试（附录 D）")
	}
}

// TestIT_RunnerSelfReportedCodeWithStringDetailLands 是 #295 的端到端验收：
// result.json 的 `error.detail` 按附录 A 写**字符串**时，runner 自报码与 retryable
// 必须落库；修前 json.Unmarshal 因 detail 类型不匹配整体失败，码被静默丢成
// RUNNER_NONZERO_EXIT（不可重试）。
func TestIT_RunnerSelfReportedCodeWithStringDetailLands(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	orch := newFailureCodeScheduler(t, st, src, root)

	const manifest = `{"task":{"name":"it-295","service":{"url":"http://10.0.0.10:8000/v1","model_name":"Qwen3-32B"},` +
		`"precheck":"off","runners":[{"name":"acc","runner":"aisbench-acc","version":"1.0.0",` +
		`"execution":{"profile":"k8s-npu"},"input":"{\"dataset\":\"/data/a\"}\n"}]}}`
	rec := srv.do(t, http.MethodPost, "/api/v1/tasks", manifest)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交应 202: %d %s", rec.Code, rec.Body.String())
	}
	taskID, _ := decodeBody(t, rec)["task"].(map[string]any)["id"].(string)
	if err := orch.DispatchOnce(context.Background()); err != nil {
		t.Fatalf("DispatchOnce: %v", err)
	}
	rr := collectRun(t, st, taskID, domain.RoleTest)
	if rr.Status != string(domain.RunnerRunning) {
		t.Fatalf("test 行 = %s，应为 running", rr.Status)
	}

	// 产物：status=failed + 自报 VALIDATION_ERROR + detail 是字符串（附录 A 的写法）。
	dir := filepath.Join(root, taskID,
		filepath.FromSlash(artifactpath.RunnerDir(artifactpath.NameForLayout(rr.AttemptNo, rr.InputRef, rr.Name))))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"schema_version":"2.0","task_id":%q,"attempt_no":%d,"runner_seq":%d,`+
		`"runner":{"name":"aisbench-acc","version":"1.0.0"},"status":"failed",`+
		`"started_at":"2026-12-10T00:00:00Z","finished_at":"2026-12-10T00:00:01Z","metrics":[],`+
		`"error":{"code":"VALIDATION_ERROR","message":"数据集配置目录里没有任何 *.py",`+
		`"detail":"请检查 datasets_dir","retryable":false}}`,
		taskID, rr.AttemptNo, rr.Seq)
	if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}

	two := int32(2)
	if err := orch.JobFinished(context.Background(), ports.JobOutcome{
		Handle:   ports.JobHandle{Namespace: "argus", JobName: rr.JobID},
		Phase:    "failed",
		ExitCode: &two,
		Message:  "RUNNER_NONZERO_EXIT: Error (exit code 2)",
	}); err != nil {
		t.Fatalf("JobFinished: %v", err)
	}

	got := collectRun(t, st, taskID, domain.RoleTest)
	if got.ErrorCode == nil || *got.ErrorCode != domain.CodeValidationError {
		t.Fatalf("应采纳自报 VALIDATION_ERROR，得到 %v（detail=%s）", got.ErrorCode, got.Error)
	}
	f := runnerFailure(t, got)
	if f.Retryable {
		t.Fatalf("VALIDATION_ERROR 应不可重试，得到 %+v", f)
	}
	if f.Detail["message"] != "请检查 datasets_dir" {
		t.Fatalf("字符串 detail 应归一成 detail.message，得到 %#v", f.Detail)
	}
}
