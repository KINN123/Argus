package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/dbtest"
	"github.com/ucm-system/testplane/server/internal/domain"
)

// 本文件是 store 的 DB 集成测试（_it = integration test）。
// 需要 PostgreSQL：设置 AG_TEST_DATABASE_URL（如 postgres://u:p@localhost:5432/argus）。
// 未设置时整文件跳过——**不伪造通过**。

func newITStore(t *testing.T) *Store {
	t.Helper()
	dsn, err := dbtest.URL("store")
	if err != nil {
		t.Fatalf("dbtest.URL: %v", err)
	}
	if dsn == "" {
		t.Skip("AG_TEST_DATABASE_URL 未设置，跳过需要 Postgres 的集成测试")
	}
	if _, err := dbtest.ResetSchema(context.Background(), dsn); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	s, err := New(context.Background(), dsn, 4)
	if err != nil {
		t.Fatalf("New store: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func itTask(t *testing.T, now time.Time) (*Task, []*RunnerRun) {
	t.Helper()
	task := &Task{
		ID:          NewTaskID(now),
		Name:        "it-task",
		Manifest:    []byte(`{"task":{"name":"it-task","service":{"url":"http://10.0.0.10:8000/v1","model_name":"m"}}}`),
		Resolved:    []byte(`{"precheck":{"injected":true,"runner":"endpoint-probe","version":"1.0.0"},"runners":[{"seq":1,"name":"service-deploy","runner":"service-deploy","role":"deploy","injected":true},{"seq":2,"name":"precheck","runner":"endpoint-probe","role":"pre_check","injected":true},{"seq":3,"name":"acc","runner":"aisbench-acc","version":"1.0.0","role":"test"}],"schema_version":"2.0"}`),
		Env:         []byte(`{}`),
		SecretEnv:   []byte(`[]`),
		SubmittedBy: "it",
	}
	runners := []*RunnerRun{
		{Seq: 1, Name: "service-deploy", RunnerName: "service-deploy", RunnerVersion: "1.0.0",
			Role: domain.RoleDeploy, ImageRef: "img:1", Profile: "k8s-npu",
			InputRef: "attempts/1/input/1", OnFailure: domain.OnFailureAbortTask,
			TimeoutSeconds: 7200, EndpointExclusive: false},
		{Seq: 2, Name: "precheck", RunnerName: "endpoint-probe", RunnerVersion: "1.0.0",
			Role: domain.RolePreCheck, ImageRef: "img:1", Profile: "k8s-npu",
			InputRef: "attempts/1/input/2", OnFailure: domain.OnFailureAbortTask,
			TimeoutSeconds: 600, EndpointExclusive: true,
			EndpointKey: ptrStr("http://10.0.0.10:8000")},
		{Seq: 3, Name: "acc", RunnerName: "aisbench-acc", RunnerVersion: "1.0.0",
			Role: domain.RoleTest, ImageRef: "img:1", Profile: "k8s-npu",
			InputRef: "attempts/1/input/3", OnFailure: domain.OnFailureContinue,
			TimeoutSeconds: 14400, EndpointExclusive: true,
			EndpointKey: ptrStr("http://10.0.0.10:8000")},
		{Seq: 4, Name: "service-clean", RunnerName: "service-clean", RunnerVersion: "1.0.0",
			Role: domain.RoleClean, ImageRef: "img:1", Profile: "k8s-npu",
			InputRef: "attempts/1/input/4", OnFailure: domain.OnFailureAbortTask,
			TimeoutSeconds: 600, EndpointExclusive: false},
	}
	return task, runners
}

func (s *Store) mustTaskFin(t *testing.T, taskID string) domain.TaskStatus {
	t.Helper()
	tk, err := s.Tasks.Get(context.Background(), nil, taskID)
	if err != nil {
		t.Fatalf("Tasks.Get: %v", err)
	}
	return domain.TaskStatus(tk.Status)
}

func ptrStr(s string) *string                     { return &s }
func ptrInt(i int) *int                           { return &i }
func failurePtr(f domain.Failure) *domain.Failure { return &f }

func TestIT_SubmitPipelineFinish(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	now := time.Now()

	task, runners := itTask(t, now)
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}

	m := NewMachines(s, nil)
	// Task: submitted → queued → running；管道第一个 runner 入队。
	if _, err := m.Tasks.Enqueue(ctx, task.ID, "it"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := m.Tasks.BeginPipeline(ctx, task.ID, "it"); err != nil {
		t.Fatalf("BeginPipeline: %v", err)
	}
	if _, err := m.Runners.Queue(ctx, domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 1}); err != nil {
		t.Fatalf("Queue seq1: %v", err)
	}

	// Claim：端点租约（deploy runner 无 key，不建租约）。
	res, claimed, reason, err := s.ClaimForExecution(ctx, ClaimRequest{
		Key:         domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 1},
		GlobalLimit: 20,
	})
	if err != nil || !claimed || reason != "" {
		t.Fatalf("claim seq1: claimed=%v reason=%q err=%v", claimed, reason, err)
	}
	if res.JobName == "" {
		t.Fatal("JobName 不能为空")
	}

	// deploy runner 失败（DEPLOY_BLOCKED）→ on_failure=abort_task 传播到 clean 为止。
	fin, err := s.FinishRunnerRun(ctx, RunnerFinish{
		Key:       res.Key,
		Succeeded: false,
		Failure:   failurePtr(domain.NewFailure(domain.CodeDeployBlocked, "blocked", map[string]any{"reason": "blocked"})),
		Phase:     "failed",
		ExitCode:  ptrInt(1),
	})
	if err != nil {
		t.Fatalf("FinishRunnerRun: %v", err)
	}
	if !fin.AbortTriggered || len(fin.Skipped) != 2 {
		t.Fatalf("abort 传播: triggered=%v skipped=%v（应为 precheck+test，clean 除外）", fin.AbortTriggered, fin.Skipped)
	}
	// deploy 失败后 Task 不立即终态：clean（finally）仍 pending，需由编排层排程并执行。
	if fin.TaskTerminal {
		t.Fatalf("clean pending 时 Task 不应终态（finally 语义）")
	}
	k4 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 4}
	if _, err := m.Runners.Queue(ctx, k4); err != nil {
		t.Fatalf("Queue clean: %v", err)
	}
	if _, err := m.Runners.Prepare(ctx, k4, PrepareParams{}); err != nil {
		t.Fatalf("Prepare clean: %v", err)
	}
	if _, err := m.Runners.Start(ctx, k4); err != nil {
		t.Fatalf("Start clean: %v", err)
	}
	if _, err := s.FinishRunnerRun(ctx, RunnerFinish{Key: k4, Succeeded: true, ExitCode: ptrInt(0), Phase: "succeeded"}); err != nil {
		t.Fatalf("Finish clean: %v", err)
	}
	// clean 完成后 Task 落 service_unavailable（DEPLOY_BLOCKED，D-47）。
	if fin2 := s.mustTaskFin(t, task.ID); fin2 != domain.TaskServiceUnavailable {
		t.Fatalf("Task 终态 = %s（DEPLOY_BLOCKED → service_unavailable）", fin2)
	}

	// 库内断言：runner 状态 + attempt 聚合 + 事件数。
	runs, err := s.RunnerRuns.ListByAttempt(ctx, nil, task.ID, 1)
	if err != nil {
		t.Fatalf("ListByAttempt: %v", err)
	}
	if len(runs) != 4 {
		t.Fatalf("runs = %d", len(runs))
	}
	if runs[0].Status != string(domain.RunnerFailed) || runs[0].ErrorCode == nil || *runs[0].ErrorCode != domain.CodeDeployBlocked {
		t.Fatalf("deploy runner = %+v", runs[0])
	}
	if runs[1].Status != string(domain.RunnerSkipped) || runs[2].Status != string(domain.RunnerSkipped) {
		t.Fatalf("precheck/acc 应 SKIPPED（abort 传播）: %s / %s", runs[1].Status, runs[2].Status)
	}
	if runs[3].Status != string(domain.RunnerSucceeded) { // clean 已被本测试驱动到成功（finally 已执行）
		t.Fatalf("clean 应 succeeded（finally 已执行），得到 %s", runs[3].Status)
	}
	att, err := s.Attempts.Get(ctx, nil, task.ID, 1)
	if err != nil {
		t.Fatalf("Attempts.Get: %v", err)
	}
	if att.Status != string(domain.AttemptFailed) {
		t.Fatalf("attempt status = %s, want failed", att.Status)
	}
	tk, err := s.Tasks.Get(ctx, nil, task.ID)
	if err != nil {
		t.Fatalf("Tasks.Get: %v", err)
	}
	if tk.Status != string(domain.TaskServiceUnavailable) {
		t.Fatalf("task status = %s", tk.Status)
	}
}

func TestIT_ContinuePipelineAndRetry(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	now := time.Now()

	task, runners := itTask(t, now)
	// 改成无 deploy 的外接形态：deploy runner 也走 continue 会破坏 abort 语义，
	// 这里保持 abort_task 的 deploy，但让它成功，验证串行推进。
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	m := NewMachines(s, nil)
	_, _ = m.Tasks.Enqueue(ctx, task.ID, "it")
	if _, err := m.Tasks.BeginPipeline(ctx, task.ID, "it"); err != nil {
		t.Fatalf("BeginPipeline: %v", err)
	}

	k1 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 1}
	if _, err := m.Runners.Queue(ctx, k1); err != nil {
		t.Fatalf("Queue: %v", err)
	}
	if _, err := m.Runners.Prepare(ctx, k1, PrepareParams{}); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := m.Runners.Start(ctx, k1); err != nil {
		t.Fatalf("Start: %v", err)
	}
	fin, err := s.FinishRunnerRun(ctx, RunnerFinish{
		Key: k1, Succeeded: true, ExitCode: ptrInt(0), Phase: "succeeded",
		ExportsRef: "attempts/1/exports/1.exports.env",
	})
	if err != nil {
		t.Fatalf("FinishRunnerRun: %v", err)
	}
	if fin.NextQueued == nil || fin.NextQueued.Seq != 2 {
		t.Fatalf("串行推进应为 seq=2，得到 %+v", fin.NextQueued)
	}

	// 重试：Task 未终态时拒绝。
	if _, err := s.RetryTask(ctx, task.ID, "it", "operator", 3); err == nil {
		t.Fatal("非终态 Task 重试应被拒绝")
	}

	// 把剩余 runner 全部终结 → Task succeeded → 重试产生 attempt#2。
	for seq := 2; seq <= 4; seq++ {
		k := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: seq}
		if _, err := m.Runners.Queue(ctx, k); err != nil {
			t.Fatalf("Queue seq%d: %v", seq, err)
		}
		if _, err := m.Runners.Prepare(ctx, k, PrepareParams{}); err != nil {
			t.Fatalf("Prepare seq%d: %v", seq, err)
		}
		if _, err := m.Runners.Start(ctx, k); err != nil {
			t.Fatalf("Start seq%d: %v", seq, err)
		}
		if _, err := s.FinishRunnerRun(ctx, RunnerFinish{Key: k, Succeeded: true, ExitCode: ptrInt(0)}); err != nil {
			t.Fatalf("Finish seq%d: %v", seq, err)
		}
	}
	tk, err := s.Tasks.Get(ctx, nil, task.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if tk.Status != string(domain.TaskSucceeded) {
		t.Fatalf("task status = %s, want succeeded", tk.Status)
	}

	no, err := s.RetryTask(ctx, task.ID, "it", "operator", 3)
	if err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	if no != 2 {
		t.Fatalf("attempt_no = %d, want 2", no)
	}
	// 重试超限 → ATTEMPT_EXHAUSTED。
	if _, err := s.RetryTask(ctx, task.ID, "it", "operator", 1); err == nil ||
		!domain.KnownCode("ATTEMPT_EXHAUSTED") {
		t.Fatalf("attempt 上限应拒绝（err=%v）", err)
	} else {
		var fe *domain.FailureError
		if !asFailureError(err, &fe) || fe.Failure.Code != domain.CodeAttemptExhausted {
			t.Fatalf("err = %v, want ATTEMPT_EXHAUSTED", err)
		}
	}
	// 新 attempt 的执行记录：pending、fresh job_id。
	runs2, err := s.RunnerRuns.ListByAttempt(ctx, nil, task.ID, 2)
	if err != nil {
		t.Fatalf("ListByAttempt(2): %v", err)
	}
	if len(runs2) != 4 || runs2[0].Status != string(domain.RunnerPending) {
		t.Fatalf("attempt#2 runs = %+v", runs2)
	}
	if runs2[0].JobID == "" || runs2[0].JobID == JobName(k1) {
		t.Fatalf("fresh job_id 派生错误: %q", runs2[0].JobID)
	}
}

func asFailureError(err error, target **domain.FailureError) bool {
	var fe *domain.FailureError
	if errors.As(err, &fe) {
		*target = fe
		return true
	}
	return false
}

// errorAs 是 errors.As 的包内别名（多个 IT 用例共用）。
func errorAs(err error, target any) bool { return errors.As(err, target) }

func TestIT_EndpointLeaseExclusive(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	now := time.Now()

	// 两个 Task 各带一个 endpoint_exclusive 的 runner，指向同一 endpoint_key。
	mk := func(idx int) (*Task, []*RunnerRun) {
		task, runners := itTask(t, now)
		task.ID = NewTaskID(now.Add(time.Duration(idx) * time.Second))
		for _, rr := range runners {
			rr.EndpointKey = ptrStr("http://10.0.0.10:8000")
			rr.EndpointExclusive = true
		}
		return task, runners
	}
	t1, r1 := mk(1)
	t2, r2 := mk(2)
	for _, p := range []SubmitParams{
		{Task: t1, Runners: r1, Actor: "it"},
		{Task: t2, Runners: r2, Actor: "it"},
	} {
		if _, _, err := s.SubmitTask(ctx, p); err != nil {
			t.Fatalf("SubmitTask: %v", err)
		}
	}
	m := NewMachines(s, nil)
	for _, id := range []string{t1.ID, t2.ID} {
		_, _ = m.Tasks.Enqueue(ctx, id, "it")
		if _, err := m.Tasks.BeginPipeline(ctx, id, "it"); err != nil {
			t.Fatalf("BeginPipeline %s: %v", id, err)
		}
	}
	k1 := domain.RunnerKey{TaskID: t1.ID, AttemptNo: 1, Seq: 1}
	k2 := domain.RunnerKey{TaskID: t2.ID, AttemptNo: 1, Seq: 1}
	for _, k := range []domain.RunnerKey{k1, k2} {
		if _, err := m.Runners.Queue(ctx, k); err != nil {
			t.Fatalf("Queue %s: %v", k.ID(), err)
		}
	}
	_, c1, _, err := s.ClaimForExecution(ctx, ClaimRequest{
		Key: k1, EndpointKey: "http://10.0.0.10:8000", Exclusive: true, GlobalLimit: 20})
	if err != nil || !c1 {
		t.Fatalf("claim1: claimed=%v err=%v", c1, err)
	}
	// 独占期间第二个 Task 的独占 runner 抢不到。
	_, c2, reason, err := s.ClaimForExecution(ctx, ClaimRequest{
		Key: k2, EndpointKey: "http://10.0.0.10:8000", Exclusive: true, GlobalLimit: 20})
	if err != nil {
		t.Fatalf("claim2: %v", err)
	}
	if c2 || reason != domain.WaitSlotWaiting {
		t.Fatalf("claim2 应被端点互斥拒绝：claimed=%v reason=%q", c2, reason)
	}
	// 释放后可再抢。
	if err := s.Leases.Delete(ctx, nil, k1); err != nil {
		t.Fatalf("lease delete: %v", err)
	}
	_, c2, _, err = s.ClaimForExecution(ctx, ClaimRequest{
		Key: k2, EndpointKey: "http://10.0.0.10:8000", Exclusive: true, GlobalLimit: 20})
	if err != nil || !c2 {
		t.Fatalf("claim2 after release: claimed=%v err=%v", c2, err)
	}
}

func TestIT_RunnerRegistryUpsert(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	reg := NewRunnerRegistry(s)
	n := &Runner{
		Name: "aisbench-acc", Version: "1.0.0", DisplayName: "acc", Description: "d",
		Role: domain.RoleTest, OnFailure: domain.OnFailureContinue,
		Entry: []byte(`["/runner/run.sh"]`), InputFormat: domain.InputFormatJSONL,
		Image: "img:1", SourceFile: "x", ContentSHA: "sha-1", RegisteredBy: "it",
	}
	created, err := reg.UpsertRunner(ctx, n)
	if err != nil || !created {
		t.Fatalf("upsert1: created=%v err=%v", created, err)
	}
	created, err = reg.UpsertRunner(ctx, n)
	if err != nil || created {
		t.Fatalf("upsert2（幂等）: created=%v err=%v", created, err)
	}
	n2 := *n
	n2.ContentSHA = "sha-2"
	if _, err := reg.UpsertRunner(ctx, &n2); err == nil {
		t.Fatal("同版本不同内容应被拒绝（RUNNER_VERSION_PINNED）")
	} else {
		var fe *domain.FailureError
		if errorAs(err, &fe) && fe.Failure.Code != domain.CodeRunnerVersionPinned {
			t.Fatalf("err = %v, want RUNNER_VERSION_PINNED", err)
		}
	}
	if err := reg.MarkRunnerOrphaned(ctx, n.Name, n.Version); err != nil {
		t.Fatalf("MarkRunnerOrphaned: %v", err)
	}
	got, err := reg.GetRunner(ctx, n.Name, n.Version)
	if err != nil || !got.Orphaned {
		t.Fatalf("orphaned = %+v err=%v", got, err)
	}
}

func TestIT_SeedAndProfiles(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	if err := s.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	ok, err := s.Profiles.Exists(ctx, nil, "k8s-npu")
	if err != nil || !ok {
		t.Fatalf("profile exists = %v err=%v", ok, err)
	}
}

func TestIT_DeployStateArchive(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	now := time.Now()
	task, runners := itTask(t, now)
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	waited := int64(42)
	pods := int64(1)
	if err := s.RecordDeployState(ctx, task.ID, 1, "attempts/1/deploy-state.json", domain.DeployDoc{
		Runner: "genet-deploy", Version: "1.0.0", ReleaseName: "arg-abc", Phase: "deploying",
		WaitedSeconds: &waited, PodCount: &pods,
		Queue: &domain.DeployQueue{Phase: "Inqueue", Pending: 3, Inqueue: 2, Running: 12},
	}); err != nil {
		t.Fatalf("RecordDeployState: %v", err)
	}
	tk, err := s.Tasks.Get(ctx, nil, task.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if tk.Deploy == nil || !containsStr(string(tk.Deploy), `"position": null`) {
		t.Fatalf("deploy 合并缺 position:null（D-46）: %s", tk.Deploy)
	}
	att, err := s.Attempts.Get(ctx, nil, task.ID, 1)
	if err != nil {
		t.Fatalf("attempt: %v", err)
	}
	if att.DeployStateRef == nil || *att.DeployStateRef != "attempts/1/deploy-state.json" {
		t.Fatalf("deploy_state_ref = %+v", att.DeployStateRef)
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestIT_SkipRunner_Manual 覆盖 D-84 手动跳过的四条路径：
//  1. 跳过 running 的 pre_check（abort_task 角色）→ 不触发 abort 传播，下一条照常放行，Task 最终 succeeded；
//  2. 幂等：再跳一次 → Applied=false，状态不变；
//  3. role=clean 不可跳 → ErrCleanNotSkippable；
//  4. WasActive 标记：running 时为 true（调用方要删 Job），pending 时为 false。
func TestIT_SkipRunner_Manual(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	now := time.Now()

	task, runners := itTask(t, now)
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	m := NewMachines(s, nil)
	if _, err := m.Tasks.Enqueue(ctx, task.ID, "it"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := m.Tasks.BeginPipeline(ctx, task.ID, "it"); err != nil {
		t.Fatalf("BeginPipeline: %v", err)
	}
	k1 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 1}
	if _, err := m.Runners.Queue(ctx, k1); err != nil {
		t.Fatalf("Queue seq1: %v", err)
	}
	// deploy(seq1) 成功 → 放行 precheck(seq2)
	if _, err := m.Runners.Prepare(ctx, k1, PrepareParams{}); err != nil {
		t.Fatalf("Prepare seq1: %v", err)
	}
	if _, err := m.Runners.Start(ctx, k1); err != nil {
		t.Fatalf("Start seq1: %v", err)
	}
	if _, err := s.FinishRunnerRun(ctx, RunnerFinish{
		Key: k1, Succeeded: true, ExitCode: ptrInt(0), Phase: "succeeded",
		ExportsRef: "attempts/1/exports/1.exports.env", FinishedAt: now,
	}); err != nil {
		t.Fatalf("finish seq1: %v", err)
	}
	rr2, err := s.RunnerRuns.Get(ctx, nil, domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 2})
	if err != nil {
		t.Fatalf("get seq2: %v", err)
	}
	if rr2.Status != string(domain.RunnerQueued) {
		t.Fatalf("seq2 应已 queued，得到 %s", rr2.Status)
	}

	// precheck(seq2) 进 running
	k2 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 2}
	if _, err := m.Runners.Prepare(ctx, k2, PrepareParams{}); err != nil {
		t.Fatalf("Prepare seq2: %v", err)
	}
	if _, err := m.Runners.Start(ctx, k2); err != nil {
		t.Fatalf("Start seq2: %v", err)
	}

	// 1. 跳过 running 的 pre_check（on_failure=abort_task）——不得触发 abort 传播
	res, err := s.SkipRunnerRun(ctx, k2, "operator-a")
	if err != nil {
		t.Fatalf("SkipRunnerRun seq2: %v", err)
	}
	if !res.Applied || !res.WasActive {
		t.Fatalf("应 Applied 且 WasActive（running 要删 Job）: %+v", res)
	}
	if res.NextQueued == nil || res.NextQueued.Seq != 3 {
		t.Fatalf("应放行 seq3（不触发 abort）: %+v", res.NextQueued)
	}
	rr2, _ = s.RunnerRuns.Get(ctx, nil, k2)
	if rr2.Status != string(domain.RunnerSkipped) || rr2.StatusReason == nil || *rr2.StatusReason != domain.SkipManual {
		t.Fatalf("seq2 应 skipped(manual_skip): status=%s reason=%v", rr2.Status, rr2.StatusReason)
	}
	if rr2.ErrorCode != nil && *rr2.ErrorCode != "" {
		t.Fatalf("手动跳过不进 error（用户裁决不是失败）: error_code=%v", *rr2.ErrorCode)
	}
	rr3, _ := s.RunnerRuns.Get(ctx, nil, domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 3})
	if rr3.Status != string(domain.RunnerQueued) {
		t.Fatalf("seq3 应已 queued: %s", rr3.Status)
	}

	// 2. 幂等：再跳一次
	res2, err := s.SkipRunnerRun(ctx, k2, "operator-a")
	if err != nil {
		t.Fatalf("重复 skip: %v", err)
	}
	if res2.Applied {
		t.Fatal("重复 skip 不应再落库（幂等）")
	}

	// 3. role=clean 不可跳
	k4 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 4}
	if _, err := s.SkipRunnerRun(ctx, k4, "operator-a"); !errors.Is(err, ErrCleanNotSkippable) {
		t.Fatalf("clean 应不可跳: %v", err)
	}

	// 4. pending 时跳过 WasActive=false：跳过 seq3（此时 queued）
	res3, err := s.SkipRunnerRun(ctx, domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 3}, "operator-a")
	if err != nil {
		t.Fatalf("skip seq3: %v", err)
	}
	if res3.WasActive {
		t.Fatal("queued 时跳过 WasActive 应为 false（没有 Job 要删）")
	}

	// 管道只剩 clean(seq4)：放行 → 成功 → Task 落终态
	if res3.NextQueued == nil || res3.NextQueued.Seq != 4 {
		t.Fatalf("应放行 clean: %+v", res3.NextQueued)
	}
	k4c := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 4}
	if _, err := m.Runners.Prepare(ctx, k4c, PrepareParams{}); err != nil {
		t.Fatalf("Prepare clean: %v", err)
	}
	if _, err := m.Runners.Start(ctx, k4c); err != nil {
		t.Fatalf("Start clean: %v", err)
	}
	fin, err := s.FinishRunnerRun(ctx, RunnerFinish{Key: k4c, Succeeded: true, ExitCode: ptrInt(0)})
	if err != nil {
		t.Fatalf("finish clean: %v", err)
	}
	if !fin.TaskTerminal {
		t.Fatal("clean 完成后 Task 应落终态")
	}
	// seq1 succeeded 是唯一 executed 的非 clean runner，全 succeeded → Task succeeded（skipped 不计入）
	if got := s.mustTaskFin(t, task.ID); got != domain.TaskSucceeded {
		t.Fatalf("Task 终态 = %s, want succeeded（skipped 不影响成败）", got)
	}
	// 审计事件里有 runner.skip
	evs, err := s.Events.ListByTask(ctx, nil, task.ID, 0, 200)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	var skipEvents int
	for _, e := range evs {
		if e.Actor != nil && *e.Actor == "operator-a" {
			skipEvents++
		}
	}
	if skipEvents < 2 {
		t.Fatalf("应有 ≥2 条 operator-a 的 skip 事件，得到 %d", skipEvents)
	}
}

// candidateSeqs 取该 Task 当前命中的调度候选 seq（Candidates 已按 seq 升序）。
func candidateSeqs(t *testing.T, s *Store, taskID string) []int {
	t.Helper()
	cands, err := s.RunnerRuns.Candidates(context.Background(), nil, 50)
	if err != nil {
		t.Fatalf("Candidates: %v", err)
	}
	out := []int{}
	for _, c := range cands {
		if c.TaskID == taskID {
			out = append(out, c.Seq)
		}
	}
	return out
}

// forceRunnerStatus 直接改写执行记录状态（只用于构造状态机到不了的脏数据，验证查询的防御口径）。
func forceRunnerStatus(t *testing.T, s *Store, k domain.RunnerKey, status string) {
	t.Helper()
	if _, err := s.db(nil).Exec(context.Background(),
		`UPDATE task_runners SET status = $4 WHERE task_id = $1 AND attempt_no = $2 AND seq = $3`,
		k.TaskID, k.AttemptNo, k.Seq, status); err != nil {
		t.Fatalf("force runner %s status=%s: %v", k.ID(), status, err)
	}
}

// TestIT_CandidatesDuringCancel 覆盖调度候选在取消路径上的 Task 状态口径（C-4.2 / C-6.1）。
//
// 取消先落 tasks.status='cancelling'，settleCancel 再把 clean 置 queued 交给调度器；
// 候选查询若只认 running，这条 clean 永远不会被派发，Task 卡死在 cancelling。
func TestIT_CandidatesDuringCancel(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	task, runners := itTask(t, time.Now())
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	m := NewMachines(s, nil)
	if _, err := m.Tasks.Enqueue(ctx, task.ID, "it"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := m.Tasks.BeginPipeline(ctx, task.ID, "it"); err != nil {
		t.Fatalf("BeginPipeline: %v", err)
	}
	k1 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 1}
	if _, err := m.Runners.Queue(ctx, k1); err != nil {
		t.Fatalf("Queue seq1: %v", err)
	}

	// 1. running：照常命中（防回归）。
	if got := candidateSeqs(t, s, task.ID); len(got) != 1 || got[0] != 1 {
		t.Fatalf("running 下候选 = %v，want [1]", got)
	}

	// 2. 取消：未开始的 runner 被 skip（传播到 clean 为止），clean 保持 pending。
	if _, err := s.CancelTask(ctx, task.ID, "it"); err != nil {
		t.Fatalf("CancelTask: %v", err)
	}
	if st := s.mustTaskFin(t, task.ID); st != domain.TaskCancelling {
		t.Fatalf("取消后 Task = %s，want cancelling", st)
	}
	k2 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 2}
	k4 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 4}
	rr4, err := s.RunnerRuns.Get(ctx, nil, k4)
	if err != nil {
		t.Fatalf("get clean: %v", err)
	}
	if rr4.Status != string(domain.RunnerPending) {
		t.Fatalf("取消后 clean = %s，应保持 pending（finally 不被 skip）", rr4.Status)
	}
	// settleCancel 的动作：clean pending → queued，之后只能靠调度循环派发。
	if _, err := m.Runners.Queue(ctx, k4); err != nil {
		t.Fatalf("Queue clean: %v", err)
	}
	if got := candidateSeqs(t, s, task.ID); len(got) != 1 || got[0] != 4 {
		t.Fatalf("cancelling 下 queued 的 clean 必须是候选，得到 %v", got)
	}

	// 3. cancelling 下即便出现 queued 的非 clean 行（状态机到不了的脏数据）也不派发：
	//    用户已取消的负载不能被重新拉起。
	forceRunnerStatus(t, s, k2, string(domain.RunnerQueued))
	for _, seq := range candidateSeqs(t, s, task.ID) {
		if seq != 4 {
			t.Fatalf("cancelling 下派发了非 clean 的 runner seq=%d", seq)
		}
	}
	forceRunnerStatus(t, s, k2, string(domain.RunnerSkipped))

	// 4. clean 跑完 → Task 落 canceled（终态推进由编排层 postFinish 落，这里同样驱动）。
	if _, err := m.Runners.Prepare(ctx, k4, PrepareParams{}); err != nil {
		t.Fatalf("Prepare clean: %v", err)
	}
	if _, err := m.Runners.Start(ctx, k4); err != nil {
		t.Fatalf("Start clean: %v", err)
	}
	fin, err := s.FinishRunnerRun(ctx, RunnerFinish{Key: k4, Succeeded: true, ExitCode: ptrInt(0)})
	if err != nil {
		t.Fatalf("Finish clean: %v", err)
	}
	if !fin.TaskTerminal || fin.TaskStatus != domain.TaskCancelling {
		t.Fatalf("clean 完成后应交给编排层落终态：terminal=%v status=%s", fin.TaskTerminal, fin.TaskStatus)
	}
	if _, err := m.Tasks.Canceled(ctx, task.ID, "it"); err != nil {
		t.Fatalf("Canceled: %v", err)
	}
	if st := s.mustTaskFin(t, task.ID); st != domain.TaskCanceled {
		t.Fatalf("clean 完成后 Task = %s，want canceled", st)
	}

	// 5. 终态 Task 下的 clean 重放行（ReplayClean 追加的 service-clean-replay）不由 Candidates 命中。
	k5 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 5}
	replay := &RunnerRun{TaskID: task.ID, AttemptNo: 1, Seq: 5, Name: "service-clean-replay",
		RunnerName: "service-clean", RunnerVersion: "1.0.0", Role: domain.RoleClean,
		ImageRef: "img:1", Profile: "k8s-npu", InputRef: "attempts/1/input/4",
		OnFailure: domain.OnFailureAbortTask, TimeoutSeconds: 600,
		Status: string(domain.RunnerQueued), JobID: JobName(k5)}
	if err := s.RunnerRuns.Insert(ctx, nil, replay); err != nil {
		t.Fatalf("insert replay: %v", err)
	}
	if got := candidateSeqs(t, s, task.ID); len(got) != 0 {
		t.Fatalf("终态 Task 的重放行不应被 Candidates 命中，得到 %v", got)
	}
}

// TestIT_CancelPendingRuns 覆盖"待停"清单的口径（C-6.1 第 2 步）：取消接口只落意图，
// 编排层靠这份清单去删 Job——漏了它，取消后的 Job 会一直跑到自己结束；清单里若混进 clean，
// 服务回收又会被取消半途打断。
func TestIT_CancelPendingRuns(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	task, runners := itTask(t, time.Now())
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	m := NewMachines(s, nil)
	if _, err := m.Tasks.Enqueue(ctx, task.ID, "it"); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := m.Tasks.BeginPipeline(ctx, task.ID, "it"); err != nil {
		t.Fatalf("BeginPipeline: %v", err)
	}
	// deploy(seq1) 跑到 running。
	k1 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 1}
	for _, step := range []struct {
		name string
		do   func() error
	}{
		{"Queue", func() error { _, err := m.Runners.Queue(ctx, k1); return err }},
		{"Prepare", func() error { _, err := m.Runners.Prepare(ctx, k1, PrepareParams{}); return err }},
		{"Start", func() error { _, err := m.Runners.Start(ctx, k1); return err }},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s seq1: %v", step.name, err)
		}
	}

	// Task 还在 running：没有"已请求取消"的 runner。
	if got, err := s.RunnerRuns.CancelPendingRuns(ctx, nil, 50); err != nil || len(got) != 0 {
		t.Fatalf("running 下不应有已请求取消的 runner：got=%v err=%v", got, err)
	}

	// 取消只落意图（与 POST /tasks/{id}/cancel 同一条路径）：deploy 仍在 running，带 cancel_requested。
	if _, err := s.CancelTask(ctx, task.ID, "it"); err != nil {
		t.Fatalf("CancelTask: %v", err)
	}
	got, err := s.RunnerRuns.CancelPendingRuns(ctx, nil, 50)
	if err != nil || len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("取消后应列出仍在 running 的 deploy：got=%v err=%v", got, err)
	}
	if !got[0].CancelRequested || got[0].Status != string(domain.RunnerRunning) {
		t.Fatalf("列出的执行记录应为 running + cancel_requested：%+v", got[0])
	}

	// 编排层执行后（Job 已删、执行记录落 canceled）就不再列出。
	if _, err := m.Runners.Cancel(ctx, k1, "system:orchestrator"); err != nil {
		t.Fatalf("cancel deploy row: %v", err)
	}
	if got, err := s.RunnerRuns.CancelPendingRuns(ctx, nil, 50); err != nil || len(got) != 0 {
		t.Fatalf("执行完取消后不应再列出：got=%v err=%v", got, err)
	}

	// 不依赖 cancel_requested：取消与派发并发时，刚启动的行可能没赶上打标，照样要停。
	k2 := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 2}
	forceRunnerStatus(t, s, k2, string(domain.RunnerRunning))
	if _, err := s.db(nil).Exec(ctx, `UPDATE task_runners SET cancel_requested = false
		WHERE task_id = $1 AND attempt_no = $2 AND seq = $3`, k2.TaskID, k2.AttemptNo, k2.Seq); err != nil {
		t.Fatalf("clear precheck cancel_requested: %v", err)
	}
	got, err = s.RunnerRuns.CancelPendingRuns(ctx, nil, 50)
	if err != nil || len(got) != 1 || got[0].Seq != 2 {
		t.Fatalf("未打标的进行中非 clean 行也应被列出：got=%v err=%v", got, err)
	}
	// 同一 attempt 同时只允许一个活动行（task_runners_active_uq）：先把它退回 skipped。
	forceRunnerStatus(t, s, k2, string(domain.RunnerSkipped))

	// clean 例外：取消时已在运行的 clean 同样会被打上 cancel_requested（effectMarkCancelRequested
	// 不分角色），但它负责回收服务，绝不能进入"待停"清单。
	kClean := domain.RunnerKey{TaskID: task.ID, AttemptNo: 1, Seq: 4}
	forceRunnerStatus(t, s, kClean, string(domain.RunnerRunning))
	if _, err := s.db(nil).Exec(ctx, `UPDATE task_runners SET cancel_requested = true
		WHERE task_id = $1 AND attempt_no = $2 AND seq = $3`, kClean.TaskID, kClean.AttemptNo, kClean.Seq); err != nil {
		t.Fatalf("mark clean cancel_requested: %v", err)
	}
	if got, err := s.RunnerRuns.CancelPendingRuns(ctx, nil, 50); err != nil || len(got) != 0 {
		t.Fatalf("运行中的 clean 不应被列为待停：got=%v err=%v", got, err)
	}
}

// TestIT_TaskStatusSince：取消收口的兜底窗口（02 R7）以"任务进入 cancelling"的状态事件为起点——
// 取消之前没有这条记录，取消之后的时间落在取消操作前后之间。
func TestIT_TaskStatusSince(t *testing.T) {
	s := newITStore(t)
	ctx := context.Background()
	task, runners := itTask(t, time.Now())
	if _, _, err := s.SubmitTask(ctx, SubmitParams{Task: task, Runners: runners, Actor: "it"}); err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	if since, ok, err := s.TaskStatusSince(ctx, nil, task.ID, string(domain.TaskCancelling)); err != nil || ok {
		t.Fatalf("取消前不应有进入 cancelling 的事件：since=%v ok=%v err=%v", since, ok, err)
	}

	before := time.Now()
	if _, err := s.CancelTask(ctx, task.ID, "it"); err != nil {
		t.Fatalf("CancelTask: %v", err)
	}
	since, ok, err := s.TaskStatusSince(ctx, nil, task.ID, string(domain.TaskCancelling))
	if err != nil || !ok {
		t.Fatalf("取消后应能取到进入 cancelling 的时间：ok=%v err=%v", ok, err)
	}
	if since.Before(before.Add(-time.Second)) || since.After(time.Now().Add(time.Second)) {
		t.Fatalf("进入 cancelling 的时间 %v 应在取消操作前后之间（%v 起）", since, before)
	}
}
