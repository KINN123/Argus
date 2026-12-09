package api

// deploy-state 归档投影的端到端验收：真 PG + 真编排层。
// 归档副本（文件）无条件落盘；DB 摘要（tasks.deploy）走 deploystate.Parse + Project，
// 保证 failure 带 detail.reason 与附录 D 的 retryable（此前直接 json.Unmarshal 成
// DeployDoc：reason 被丢掉、retryable 恒 false）。没设 AG_TEST_DATABASE_URL 就 skip。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// taskDeployDoc 读 tasks.deploy 列（jsonb）并解析成 domain.DeployDoc。
func taskDeployDoc(t *testing.T, st *store.Store, taskID string) (domain.DeployDoc, string) {
	t.Helper()
	tk, err := st.Tasks.Get(context.Background(), nil, taskID)
	if err != nil {
		t.Fatalf("Tasks.Get: %v", err)
	}
	var doc domain.DeployDoc
	if len(tk.Deploy) > 0 {
		if err := json.Unmarshal(tk.Deploy, &doc); err != nil {
			t.Fatalf("tasks.deploy 不是合法 DeployDoc: %v（%s）", err, tk.Deploy)
		}
	}
	return doc, string(tk.Deploy)
}

// TestIT_DeployStateArchiveProjection：deploy 失败快照归档后，tasks.deploy 的 failure
// 必须带 detail.reason 与附录 D 的 retryable，定位键随快照刷新。
func TestIT_DeployStateArchiveProjection(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	orch := newFailureCodeScheduler(t, st, src, root)
	taskID, deploy := startFailureCodeDeploy(t, srv, st, orch)

	writeRunnerDeployState(t, root, deploy, `{"release_name":"arg-x","namespace":"genet-infer",`+
		`"genet_status":"failed","phase":"blocked","reason":"release failed: install chart timeout",`+
		`"waited_seconds":9000,"label_selector":"helm-release-name=arg-x",`+
		`"pods":[{"name":"arg-x-engine-0","role":"engine","node":"npu-7","restarts":0,"ready":false}],`+
		`"failure":{"code":"DEPLOY_BLOCKED","reason":"blocked",`+
		`"message":"release failed: install chart timeout"}}`)

	// deploy 终态触发最后一份归档（postFinish）。
	if err := orch.JobFinished(context.Background(), collectOutcomeOf(deploy.JobID, "failed", 1)); err != nil {
		t.Fatalf("deploy JobFinished(failed): %v", err)
	}

	doc, raw := taskDeployDoc(t, st, taskID)
	if doc.Failure == nil {
		t.Fatalf("tasks.deploy 应带 failure，得到 %s", raw)
	}
	if doc.Failure.Code != domain.CodeDeployBlocked || !doc.Failure.Retryable {
		t.Fatalf("failure 应为 DEPLOY_BLOCKED 且可重试（附录 D），得到 %+v", doc.Failure)
	}
	if doc.Failure.Detail["reason"] != "blocked" || doc.Failure.Detail["deploy_phase"] != "blocked" {
		t.Fatalf("failure.detail 应带 reason/deploy_phase（此前 reason 被丢掉），得到 %+v", doc.Failure.Detail)
	}
	if doc.Failure.Message != "release failed: install chart timeout" {
		t.Fatalf("failure.message 应保留 runner 原文，得到 %q", doc.Failure.Message)
	}
	// 定位键随快照刷新（release_name 逐 attempt 派生 D-44；namespace 提交时平台未知）。
	if doc.ReleaseName != "arg-x" || doc.Namespace != "genet-infer" {
		t.Fatalf("定位键应随快照刷新：release_name=%q namespace=%q", doc.ReleaseName, doc.Namespace)
	}
	if doc.PodCount == nil || *doc.PodCount != 1 {
		t.Fatalf("pod_count 应来自快照 pods[]，得到 %v", doc.PodCount)
	}
	// 归档副本（/deploy 的 pods[] 数据源）必须落盘。
	archived := filepath.Join(root, taskID, "deploy-state.json")
	if _, err := os.Stat(archived); err != nil {
		t.Fatalf("归档副本应存在: %v", err)
	}
}

// TestIT_DeployStateArchiveKeepsCopyWhenParseRejects：结构校验不过的快照（phase 不在
// 五值枚举内）**不判 runner 失败**，归档副本仍要落盘（/deploy 的 pods[] 与 /deploy/logs
// 的证据都读它，§9.5「坏文件不判失败」）；DB 摘要走**宽松解析**——只合并合法标量，
// 不写枚举外的 phase、也不产出 failure（失败归类只走严格口径）。
//
// 为什么不能"坏快照就整轮不合并"：runner 每轮都重写同一形状，下轮重读也未必能好
// （一个带点/连字符的 exports key 就能让整场部署后续快照全部被拒），那会把 tasks.deploy 的
// phase/pod_count 与 deploy.state_changed 永久冻在上一个有效快照。
func TestIT_DeployStateArchiveKeepsCopyWhenParseRejects(t *testing.T) {
	srv, st, src, root := newCollectEnv(t)
	orch := newFailureCodeScheduler(t, st, src, root)
	taskID, deploy := startFailureCodeDeploy(t, srv, st, orch)

	// phase=running 不在五值枚举内 → deploystate.Parse 拒绝（runner 契约外的写法）。
	bad := `{"release_name":"arg-x","namespace":"genet-infer","phase":"running",` +
		`"pods":[{"name":"arg-x-engine-0","ready":false}]}`
	writeRunnerDeployState(t, root, deploy, bad)

	if err := orch.JobFinished(context.Background(), collectOutcomeOf(deploy.JobID, "failed", 1)); err != nil {
		t.Fatalf("deploy JobFinished(failed): %v", err)
	}

	// 归档副本仍落盘（内容原样）。
	archived := filepath.Join(root, taskID, "deploy-state.json")
	got, err := os.ReadFile(archived)
	if err != nil {
		t.Fatalf("坏快照的归档副本也应落盘: %v", err)
	}
	if string(got) != bad {
		t.Fatalf("归档副本应原样保留快照，得到 %s", got)
	}
	// 枚举外的 phase 不能写进 tasks.deploy……
	doc, raw := taskDeployDoc(t, st, taskID)
	if strings.Contains(raw, `"phase":"running"`) || doc.Phase == "running" {
		t.Fatalf("解析不过的快照不应把非法 phase 写进 tasks.deploy：%s", raw)
	}
	// ……但合法标量要照常前进（否则 DB 会永久冻在上一个有效快照）。
	// 断言解析后的字段而不是原始字符串：存储层序列化带空格（`"pod_count": 1`）。
	if doc.PodCount == nil || *doc.PodCount != 1 {
		t.Fatalf("坏快照的合法摘要（pod_count=1）应走宽松解析合并进 tasks.deploy：%s", raw)
	}
}
