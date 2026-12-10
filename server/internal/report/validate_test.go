package report

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ucm-system/testplane/server/internal/domain"
)

func writeOut(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o640); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

const validResult2 = `{
  "schema_version": "2.0",
  "task_id": "t-20261110-0001",
  "attempt_no": 1,
  "runner_seq": 3,
  "runner": {"name": "aisbench-perf", "version": "1.0.0"},
  "status": "succeeded",
  "started_at": "2026-11-10T10:00:00+08:00",
  "finished_at": "2026-11-10T10:14:20+08:00",
  "metrics": [
    {"name": "ttft", "value": 125.6, "unit": "ms", "statistic": "mean",
     "labels": {"input_len": 1024}, "sample_size": 400}
  ]
}`

func key() domain.RunnerKey {
	return domain.RunnerKey{TaskID: "t-20261110-0001", AttemptNo: 1, Seq: 3}
}

// D-74 第①段：三选一存在性。
func TestValidate_MissingThreeChoice(t *testing.T) {
	v := &Validator{MaxBytes: 1 << 20}
	dir := filepath.Join(t.TempDir(), "nope")
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil {
		t.Fatal("目录不存在应返回失败")
	} else if f.Code != domain.CodeResultMissing {
		t.Fatalf("code = %s, 期望 RESULT_MISSING", f.Code)
	}

	// 三选一全缺（空目录）。
	dir = t.TempDir()
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultMissing {
		t.Fatalf("全缺应 RESULT_MISSING，得到 %+v", f)
	}

	// 0 字节 = 缺失。
	writeOut(t, dir, "result.json", "")
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultMissing {
		t.Fatalf("0 字节应 RESULT_MISSING，得到 %+v", f)
	}

	// 只有 result.html 也满足三选一（D-74：不强求 result.json）。
	writeOut(t, dir, "result.json", "")
	writeOut(t, dir, "result.html", "<html>ok</html>")
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f != nil {
		t.Fatalf("仅 html 应通过第①段（不校验内容），得到 %+v", f)
	}

	// deploy/clean 无产物契约。
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleDeploy, t.TempDir(), nil); f != nil {
		t.Fatalf("deploy 角色不应要求产物: %+v", f)
	}
}

// D-74 第②段：result.json 存在时的 schema 2.0 校验。
func TestValidate_InvalidResultJSON(t *testing.T) {
	v := &Validator{MaxBytes: 1 << 20}
	dir := t.TempDir()

	// JSON 非法。
	writeOut(t, dir, "result.json", "{broken")
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("非法 JSON 应 RESULT_INVALID，得到 %+v", f)
	}

	// schema_version 不是 2.0。
	writeOut(t, dir, "result.json", strings.Replace(validResult2, `"schema_version": "2.0"`, `"schema_version": "1.0"`, 1))
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("schema_version=1.0 应 RESULT_INVALID，得到 %+v", f)
	}

	// 缺 runner{}。
	writeOut(t, dir, "result.json", strings.Replace(validResult2, `"runner": {"name": "aisbench-perf", "version": "1.0.0"},`, "", 1))
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("缺 runner 应 RESULT_INVALID，得到 %+v", f)
	}

	// 缺 metrics。
	writeOut(t, dir, "result.json", strings.Replace(validResult2, `"metrics": [`, `"metrics_x": [`, 1))
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("缺 metrics 应 RESULT_INVALID，得到 %+v", f)
	}

	// 标识与执行记录不一致。
	writeOut(t, dir, "result.json", strings.Replace(validResult2, `"runner_seq": 3`, `"runner_seq": 4`, 1))
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("runner_seq 不一致应 RESULT_INVALID，得到 %+v", f)
	}

	// metric 唯一性：name+statistic+labels 重复。
	dup := `{
		"schema_version": "2.0", "task_id": "t-20261110-0001", "attempt_no": 1, "runner_seq": 3,
		"runner": {"name": "p", "version": "1"}, "status": "succeeded",
		"started_at": "2026-11-10T10:00:00Z", "finished_at": "2026-11-10T10:14:20Z",
		"metrics": [
			{"name": "ttft", "value": 1, "unit": "ms", "statistic": "mean", "labels": {"a": 1}},
			{"name": "ttft", "value": 2, "unit": "ms", "statistic": "mean", "labels": {"a": 1}}
		]
	}`
	writeOut(t, dir, "result.json", dup)
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, nil); f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("重复 metric 应 RESULT_INVALID，得到 %+v", f)
	}
}

func TestValidate_ValidResultAndExitConsistency(t *testing.T) {
	v := &Validator{MaxBytes: 1 << 20}
	dir := t.TempDir()

	// 合法 result.json + exit 0 → 通过。
	writeOut(t, dir, "result.json", validResult2)
	zero := int32(0)
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, &zero); f != nil {
		t.Fatalf("合法结果应通过: %+v", f)
	}

	// exit 0 但 status=failed → RESULT_INVALID（契约不一致，§5.8）。
	writeOut(t, dir, "result.json", strings.Replace(validResult2, `"status": "succeeded"`, `"status": "failed"`, 1))
	if f := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, &zero); f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("exit0+failed 应 RESULT_INVALID，得到 %+v", f)
	}

	// 非零退出 + result.error.code 属附录 D → 用该码。
	writeOut(t, dir, "result.json", strings.Replace(validResult2,
		`"metrics": [`, `"error": {"code": "ENDPOINT_UNREACHABLE", "message": "refused", "retryable": true}, "metrics": [`, 1))
	one := int32(1)
	f := v.ValidateRunnerOutput(context.Background(), key(), domain.RolePreCheck, dir, &one)
	if f == nil || f.Code != domain.CodeEndpointUnreachable || !f.Retryable {
		t.Fatalf("非零退出应按 result.error.code 归类，得到 %+v", f)
	}

	// 非零退出、无 error.code → 回退 RUNNER_NONZERO_EXIT。
	writeOut(t, dir, "result.json", validResult2)
	f = v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, &one)
	if f == nil || f.Code != domain.CodeRunnerNonzeroExit {
		t.Fatalf("应回退 RUNNER_NONZERO_EXIT，得到 %+v", f)
	}

	// 超技术上限 → RESULT_INVALID（detail=too_large）。
	v2 := &Validator{MaxBytes: 4}
	f = v2.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, &zero)
	if f == nil || f.Code != domain.CodeResultInvalid {
		t.Fatalf("超限应 RESULT_INVALID，得到 %+v", f)
	}
}

// D-74 / §5.12：exports.env 词法解析。
func TestParseExportsEnv(t *testing.T) {
	kvs, err := ParseExportsEnv("# 注释\nAG_SERVED_URL=http://10.0.0.10:8000/v1\r\n\nAG_SERVED_MODEL_NAME=Qwen3-32B\nBAD KEY=x\n")
	if err == nil {
		t.Fatalf("非法 KEY 应整体拒绝，得到 %v", kvs)
	}

	kvs, err = ParseExportsEnv(
		"# 平台收割示例\n" +
			"AG_SERVED_URL=http://141.111.32.68:23345\n" +
			"AG_SERVED_MODEL_NAME=Qwen3-32B\n" +
			"AG_MODEL_PATH=/models/Qwen3-32B\n" +
			"AG_DEPLOY_REF=arg-3f9c1a2b7d40\n")
	if err != nil {
		t.Fatalf("ParseExportsEnv: %v", err)
	}
	m := KVMap(kvs)
	if m["AG_SERVED_URL"] != "http://141.111.32.68:23345" || len(m) != 4 {
		t.Fatalf("map = %v", m)
	}
	if len(KVKeys(kvs)) != 4 || KVKeys(kvs)[0] != "AG_SERVED_URL" {
		t.Fatalf("keys = %v（保序）", KVKeys(kvs))
	}
	if kvs[0].Line != 2 {
		t.Fatalf("line = %d, want 2（跳过注释行）", kvs[0].Line)
	}
}

func TestParseExportsEnv_Rejects(t *testing.T) {
	cases := map[string]string{
		"无等号":       "JUST_A_KEY\n",
		"重复 key":    "A=1\nA=2\n",
		"值含换行":      "A=1\n2\n",
		"KEY 数字开头":  "1BAD=x\n",
		"KEY 含非法字符": "A-B=x\n",
		"空 KEY":     "=value\n",
		"值含 NUL":    "A=x\x00y\n",
	}
	for name, raw := range cases {
		if _, err := ParseExportsEnv(raw); err == nil {
			t.Errorf("%s 应被拒绝（EXPORT_INVALID）", name)
		}
	}
}

func TestParseExportsEnv_EmptyAndComments(t *testing.T) {
	for _, raw := range []string{"", "\n", "# only\n\n# another\n"} {
		kvs, err := ParseExportsEnv(raw)
		if err != nil || len(kvs) != 0 {
			t.Errorf("raw=%q → %v, %v", raw, kvs, err)
		}
	}
}

// ClassifyRunnerFailure（#236）：失败路径只认「存在、status=failed、标识一致、
// error.code ∈ 附录 D」的自报码；其余一律 nil（回退 outcome 相位归因）。
func TestClassifyRunnerFailure(t *testing.T) {
	v := &Validator{MaxBytes: 1 << 20}
	dir := t.TempDir()
	one := int32(1)

	failedWithCode := func() string {
		return strings.Replace(strings.Replace(validResult2, `"status": "succeeded"`, `"status": "failed"`, 1),
			`"metrics": [`, `"error": {"code": "VALIDATION_ERROR", "message": "第 1 行：repeat_rate 超出 [0%,100%]", "retryable": false}, "metrics": [`, 1)
	}

	// 自报附录 D 码 → 采纳（retryable 用 runner 实例值）。
	writeOut(t, dir, "result.json", failedWithCode())
	f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, &one)
	if f == nil || f.Code != domain.CodeValidationError || f.Retryable {
		t.Fatalf("应采纳自报 VALIDATION_ERROR，得到 %+v", f)
	}
	// runner 自己 error.detail 里的 exit_code（JSON → float64）被平台的 int32 值覆盖。
	if ec, ok := f.Detail["exit_code"].(int32); !ok || ec != 1 {
		t.Fatalf("detail 应合并 exit_code（int32 覆盖 JSON float64），得到 %#v", f.Detail["exit_code"])
	}

	// result.json 缺失 → nil（不产生 RESULT_MISSING，相位归因保持）。
	if err := os.Remove(filepath.Join(dir, "result.json")); err != nil {
		t.Fatal(err)
	}
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, &one); f != nil {
		t.Fatalf("缺失 result.json 应返回 nil，得到 %+v", f)
	}

	// 码不在附录 D（如中文 note）→ nil。
	writeOut(t, dir, "result.json", strings.Replace(failedWithCode(),
		`"code": "VALIDATION_ERROR"`, `"code": "未执行任何压测"`, 1))
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, &one); f != nil {
		t.Fatalf("非枚举码应返回 nil，得到 %+v", f)
	}

	// 标识不一致（残留产物）→ nil。
	writeOut(t, dir, "result.json", failedWithCode())
	writeOut(t, dir, "result.json", strings.Replace(failedWithCode(), `"runner_seq": 3`, `"runner_seq": 9`, 1))
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, &one); f != nil {
		t.Fatalf("标识不一致应返回 nil，得到 %+v", f)
	}

	// 自报 succeeded 但退出非零（契约矛盾）→ nil，保守回退。
	writeOut(t, dir, "result.json", validResult2)
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, &one); f != nil {
		t.Fatalf("status=succeeded 应返回 nil，得到 %+v", f)
	}

	// exit 0 / 无退出码 → nil。
	writeOut(t, dir, "result.json", failedWithCode())
	zero := int32(0)
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, &zero); f != nil {
		t.Fatalf("exit 0 应返回 nil，得到 %+v", f)
	}
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, nil); f != nil {
		t.Fatalf("无退出码应返回 nil，得到 %+v", f)
	}
}

// issue #253：deploy/clean 的失败归类读 deploy-state.json（产物契约 §9.2），
// 不再只认 result.json。DEPLOY_BLOCKED 携 retryable=true（outcome.go 据此映射
// service_unavailable，可重试）。
func TestClassifyRunnerFailureDeployState(t *testing.T) {
	v := &Validator{MaxBytes: 1 << 20}
	dir := t.TempDir()
	two := int32(2)

	deployState := func(code string) string {
		return `{"release_name":"arg-x","namespace":"argus","genet_status":"deployed",` +
			`"phase":"blocked","reason":"values 未声明 service.role",` +
			`"failure":{"code":"` + code + `","reason":"invalid_values",` +
			`"message":"stack values missing service.role (issue #244)"}}`
	}

	// DEPLOY_FAILED → 采纳，retryable=false。
	writeOut(t, dir, "deploy-state.json", deployState("DEPLOY_FAILED"))
	f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleDeploy, dir, &two)
	if f == nil || f.Code != domain.CodeDeployFailed || f.Retryable {
		t.Fatalf("DEPLOY_FAILED 应被采纳（retryable=false），得到 %+v", f)
	}
	if f.Detail["exit_code"] != int32(2) || f.Detail["deploy_phase"] != "blocked" {
		t.Fatalf("detail 应合并 exit_code/deploy_phase，得到 %+v", f.Detail)
	}

	// DEPLOY_BLOCKED → 采纳，retryable=true（outcome 映射 service_unavailable 可重试）。
	writeOut(t, dir, "deploy-state.json", deployState("DEPLOY_BLOCKED"))
	f = v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleDeploy, dir, &two)
	if f == nil || f.Code != domain.CodeDeployBlocked || !f.Retryable {
		t.Fatalf("DEPLOY_BLOCKED 应被采纳（retryable=true），得到 %+v", f)
	}
	// detail.reason 用 deploystate 的归类 token（附录 D / D-47 的 detail.reason 口径）。
	if f.Detail["reason"] != "invalid_values" {
		t.Fatalf("detail.reason 应保留 runner 写的 reason，得到 %+v", f.Detail)
	}

	// 附录 D 里的**其它已知码**（如 CLEANUP_FAILED）原样采纳：不能因为 ErrorKind 只认
	// DEPLOY_FAILED / DEPLOY_BLOCKED 就在 blocked 相位被改写成 DEPLOY_BLOCKED，
	// 或在 ready/deploying 相位被丢成 nil → RUNNER_NONZERO_EXIT（审查指出）。
	writeOut(t, dir, "deploy-state.json", deployState("CLEANUP_FAILED"))
	f = v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleClean, dir, &two)
	if f == nil || f.Code != domain.CodeCleanupFailed {
		t.Fatalf("CLEANUP_FAILED 应原样采纳（不被改写成 DEPLOY_BLOCKED），得到 %+v", f)
	}
	if f.Detail["reason"] != "invalid_values" {
		t.Fatalf("detail.reason 应保留 runner 写的 reason，得到 %+v", f.Detail)
	}

	// 文件缺失 → nil（回退 outcome 相位归因，如 Pod 错误/超窗）。
	if err := os.Remove(filepath.Join(dir, "deploy-state.json")); err != nil {
		t.Fatal(err)
	}
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleDeploy, dir, &two); f != nil {
		t.Fatalf("deploy-state.json 缺失应返回 nil，得到 %+v", f)
	}

	// 坏 JSON → nil。
	writeOut(t, dir, "deploy-state.json", "{broken")
	if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleDeploy, dir, &two); f != nil {
		t.Fatalf("坏 JSON 应返回 nil，得到 %+v", f)
	}

	// 未知 code + phase=blocked → 归 DEPLOY_BLOCKED（口径与 deploystate.ErrorKind 一致：
	// 未知 code 按 reason 兜底、再退 blocked；phase=blocked 本身就是"受理但未就绪"）。
	writeOut(t, dir, "deploy-state.json",
		`{"phase":"blocked","failure":{"code":"MY_OWN_CODE","reason":"x"}}`)
	f = v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleDeploy, dir, &two)
	if f == nil || f.Code != domain.CodeDeployBlocked || !f.Retryable {
		t.Fatalf("未知 code + blocked 应归 DEPLOY_BLOCKED（可重试），得到 %+v", f)
	}

	// phase=blocked 但 runner 没来得及写 failure（崩溃前只改了 phase）→ 仍归 DEPLOY_BLOCKED。
	writeOut(t, dir, "deploy-state.json", `{"phase":"blocked","reason":"release failed"}`)
	f = v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleDeploy, dir, &two)
	if f == nil || f.Code != domain.CodeDeployBlocked || !f.Retryable {
		t.Fatalf("phase=blocked 无 failure 应归 DEPLOY_BLOCKED（可重试），得到 %+v", f)
	}

	// 快照未失败（queued / accepted / deploying / ready 残留）→ nil，回退相位归因。
	for _, phase := range []string{"queued", "accepted", "deploying", "ready"} {
		writeOut(t, dir, "deploy-state.json", `{"phase":"`+phase+`"}`)
		if f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleDeploy, dir, &two); f != nil {
			t.Fatalf("phase=%s 未失败应返回 nil，得到 %+v", phase, f)
		}
	}
}

// TestClassifyRunnerFailureDetailForms 覆盖 #295：附录 A 的 error.detail 是**自由字符串**
// （runner 侧一律写 ""），历史产物也有对象；两种形态都必须能采纳 runner 自报码与 retryable。
// 修前字符串 detail 会让 json.Unmarshal 整体失败，自报码被静默丢弃。
func TestClassifyRunnerFailureDetailForms(t *testing.T) {
	v := &Validator{MaxBytes: 1 << 20}
	dir := t.TempDir()
	two := int32(2)

	body := func(detail string) string {
		return `{
  "schema_version": "2.0", "task_id": "t-20261110-0001", "attempt_no": 1, "runner_seq": 3,
  "runner": {"name": "aisbench-acc", "version": "1.6.1"}, "status": "failed",
  "started_at": "2026-11-10T10:00:00Z", "finished_at": "2026-11-10T10:00:05Z",
  "metrics": [],
  "error": {"code": "ENDPOINT_UNREACHABLE", "message": "connect refused", "detail": ` + detail + `, "retryable": true}
}`
	}

	cases := []struct {
		name    string
		detail  string
		wantMsg string
	}{
		{"string detail", `"第 1 行：repeat_rate 超出 [0%,100%]"`, "第 1 行：repeat_rate 超出 [0%,100%]"},
		{"empty string detail", `""`, ""},
		{"null detail", `null`, ""},
		{"object detail", `{"field":"datasets_dir"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeOut(t, dir, "result.json", body(tc.detail))
			f := v.ClassifyRunnerFailure(context.Background(), key(), domain.RoleTest, dir, &two)
			if f == nil || f.Code != domain.CodeEndpointUnreachable || !f.Retryable {
				t.Fatalf("应采纳自报 ENDPOINT_UNREACHABLE(retryable=true)，得到 %+v", f)
			}
			if tc.wantMsg != "" && f.Detail["message"] != tc.wantMsg {
				t.Fatalf("字符串 detail 应归一成 detail.message=%q，得到 %#v", tc.wantMsg, f.Detail)
			}
			if tc.name == "object detail" && f.Detail["field"] != "datasets_dir" {
				t.Fatalf("对象 detail 应原样保留，得到 %#v", f.Detail)
			}
			if f.Detail["exit_code"] != int32(2) {
				t.Fatalf("detail 应合并 exit_code（int32），得到 %#v", f.Detail["exit_code"])
			}

			// 成功路径的 ValidateRunnerOutput 也要能解析同一份产物（#295 的最后一段）。
			if vf := v.ValidateRunnerOutput(context.Background(), key(), domain.RoleTest, dir, &two); vf == nil || vf.Code != domain.CodeEndpointUnreachable {
				t.Fatalf("ValidateRunnerOutput 也应采纳自报码，得到 %+v", vf)
			}
		})
	}
}
