// Package report 负责任务结果校验与 Task 报告生成（C-7）。
//
// 三条对外契约：
//   - ValidateRunnerOutput：runner 执行记录结束、落终态之前校验产物目录
//     （C-7.1 / D-74：三选一存在性 + result.json schema 2.0）；
//   - ParseExportsEnv：exports.env 词法解析（§5.12；失败供 orchestrator 判 EXPORT_INVALID）；
//   - WriteTaskReport：Task 终态后异步生成 report.json / report.md / metadata.json /
//     events.jsonl，并重建产物索引（C-7.2）。
//
// 报告一律取库中终态派生，不依赖"文件先于状态存在"；生成失败只重试并告警，
// 不回滚终态。
package report

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ucm-system/testplane/server/internal/deploystate"
	"github.com/ucm-system/testplane/server/internal/domain"
)

// 产物三选一的文件名（D-74）。 Runner 决定产出哪个；平台不强求 result.json。
var resultArtifactNames = []string{"result.json", "result.html", "result.csv"}

// Validator 校验一个 runner 执行记录的产物目录（C-7.1）。
type Validator struct {
	// MaxBytes 是 result.json 的技术上限（AG_RESULT_MAX_BYTES，默认 100 MiB），
	// 仅防 OOM，不是业务限制（K-10；html/csv 不受此限）。
	MaxBytes int64
}

// Validate 等价于"退出码按 0 处理 + test 角色"的校验（兼容旧入口名）。
func (v *Validator) Validate(ctx context.Context, taskID string, attemptNo, seq int, outputDir string) *domain.Failure {
	return v.ValidateRunnerOutput(ctx, domain.RunnerKey{TaskID: taskID, AttemptNo: attemptNo, Seq: seq},
		domain.RoleTest, outputDir, nil)
}

// ValidateRunnerOutput 是 C-7.1 / D-74 的两段式校验入口。
//
// 第①段（三选一存在性，RESULT_MISSING）：role ∈ test|pre_check 时，产物目录里
// result.json / result.html / result.csv **至少其一存在且非 0 字节**；全缺 = RESULT_MISSING
// （D-74 重定义；deploy/clean 角色无产物契约，直接通过第①段）。
//
// 第②段（result.json schema 2.0，RESULT_INVALID）：**仅当 result.json 已产出时**——
// JSON 非法 / 非 UTF-8 / 缺 task_id / attempt_no / runner_seq / runner{} / metrics /
// schema_version != "2.0" / 超技术上限 / metric 唯一性与 statistic 枚举违反 → RESULT_INVALID。
// result.html / result.csv 平台不解析内容，只进产物索引。
//
// 退出码一致性（§5.8）：exit 0 但 result.status=failed → RESULT_INVALID（detail 记两侧）；
// 非零退出时仍读 result.error.code 归类（附录 D 枚举优先，否则回退 RUNNER_NONZERO_EXIT）。
func (v *Validator) ValidateRunnerOutput(ctx context.Context, k domain.RunnerKey,
	role, outputDir string, exitCode *int32) *domain.Failure {

	// ---- 第①段：三选一存在性 ----
	var resultInfo os.FileInfo
	var resultExists bool
	if !isNotDir(outputDir) {
		info, err := os.Stat(filepath.Join(outputDir, "result.json"))
		if err == nil && !info.IsDir() && info.Size() > 0 { // 0 字节视为缺失（C-7.1 第 1 条）
			resultExists = true
			resultInfo = info
		}
	}
	switch role {
	case domain.RoleTest, domain.RolePreCheck:
		hasAny := resultExists
		if !hasAny {
			for _, name := range resultArtifactNames[1:] {
				if info, err := os.Stat(filepath.Join(outputDir, name)); err == nil && !info.IsDir() && info.Size() > 0 {
					hasAny = true
					break
				}
			}
		}
		if !hasAny {
			return &domain.Failure{
				Code:    domain.CodeResultMissing,
				Message: "退出码 0 但三选一产物全部缺失（result.json / result.html / result.csv，D-74）",
				Detail: map[string]any{
					"output_dir": outputDir, "task_id": k.TaskID,
					"attempt_no": k.AttemptNo, "seq": k.Seq,
				},
				Retryable: false,
			}
		}
	default:
		// deploy / clean：无产物契约（§5.3），只走 result.json 存在时的结构校验。
	}

	// ---- 第②段：result.json 存在时的 schema 2.0 校验 ----
	if !resultExists {
		// 只产出了 html/csv：平台不校验内容；非零退出走失败归类兜底。
		return v.classifyNonzero(k, exitCode, nil)
	}

	if v.MaxBytes > 0 && resultInfo.Size() > v.MaxBytes {
		return &domain.Failure{
			Code:    domain.CodeResultInvalid,
			Message: fmt.Sprintf("result.json 超过技术上限 %d 字节", v.MaxBytes),
			Detail: map[string]any{
				"too_large": true, "size_bytes": resultInfo.Size(), "max_bytes": v.MaxBytes,
				"task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
			},
			Retryable: false,
		}
	}

	data, err := os.ReadFile(filepath.Join(outputDir, "result.json"))
	if err != nil {
		return v.invalidFailure(k, "读取 result.json 失败: "+err.Error())
	}
	if !utf8.Valid(data) {
		return v.invalidFailure(k, "result.json 不是合法 UTF-8")
	}
	var res Result
	dec := json.NewDecoder(strings.NewReader(string(data)))
	if err := dec.Decode(&res); err != nil {
		return v.invalidFailure(k, "result.json 不是合法 JSON: "+err.Error())
	}

	issues := res.validateShape()
	if len(issues) > 0 {
		return v.invalidIssues(k, issues)
	}

	// 与执行记录的一致性（C-7.1 第 4 条）：task_id / attempt_no / runner_seq 与本次执行一致。
	if res.TaskID != k.TaskID || res.AttemptNo != k.AttemptNo || res.RunnerSeq != k.Seq {
		return v.invalidIssues(k, []string{fmt.Sprintf(
			"result 标识与执行记录不一致（result.task_id=%s attempt_no=%d runner_seq=%d，期望 %s/%d/%d）",
			res.TaskID, res.AttemptNo, res.RunnerSeq, k.TaskID, k.AttemptNo, k.Seq)})
	}

	// 退出码与 status 的一致性（§5.8）。
	if exitCode != nil && *exitCode == 0 && res.Status == ResultStatusFailed {
		return &domain.Failure{
			Code:    domain.CodeResultInvalid,
			Message: "退出码为 0 但 result.status=failed，契约不一致",
			Detail: map[string]any{
				"exit_code": 0, "result_status": res.Status,
				"task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
			},
			Retryable: false,
		}
	}

	return v.classifyNonzero(k, exitCode, &res)
}

// ClassifyRunnerFailure 是失败路径的轻量归类入口（#236）：
// result.json 存在且可解析、status=failed、标识与执行记录一致、error.code ∈ 附录 D
// 时，返回 runner 自报的 Failure（detail 合并 exit_code / 标识）；**其余一律返回
// nil**——包括文件缺失 / 超限 / 非法 JSON / 码不在枚举内。失败路径不做三选一
// 存在性与 schema 校验（那是 ValidateRunnerOutput 的事）：「跑挂了、压根没写产物」
// 的 RESULT_MISSING / RESULT_INVALID 语义与超时 / 容器错误的相位归因不能互相覆盖。
func (v *Validator) ClassifyRunnerFailure(ctx context.Context, k domain.RunnerKey,
	role, outputDir string, exitCode *int32) *domain.Failure {

	if exitCode == nil || *exitCode == 0 {
		return nil
	}
	// 按 role 分派产物契约（issue #253）：deploy/clean 的产物是 deploy-state.json
	//（execution §9.2，无 result.json 契约），失败归类读它；test/pre_check 走
	// result.json（#236 原路径）。
	switch role {
	case domain.RoleDeploy, domain.RoleClean:
		return v.classifyDeployStateFailure(k, outputDir, exitCode)
	}
	var size int64
	if !isNotDir(outputDir) {
		if info, err := os.Stat(filepath.Join(outputDir, "result.json")); err == nil && !info.IsDir() {
			size = info.Size()
		}
	}
	if size <= 0 { // 缺失或 0 字节：无可归类内容
		return nil
	}
	if v.MaxBytes > 0 && size > v.MaxBytes {
		return nil // 超限不读，交给成功路径的全量校验或相位归因
	}
	data, err := os.ReadFile(filepath.Join(outputDir, "result.json"))
	if err != nil || !utf8.Valid(data) {
		return nil
	}
	var res Result
	if err := json.Unmarshal(data, &res); err != nil {
		// 以前这里静默返回 nil，runner 自报码被丢后落 RUNNER_NONZERO_EXIT 且没有任何线索
		// （#295）。失败归类是"能归则归"的软路径，不因此判 RESULT_INVALID，但必须留痕。
		slog.Warn("report: result.json 解析失败，失败码将回退到执行器归因",
			"path", filepath.Join(outputDir, "result.json"), "err", err)
		return nil
	}
	// 标识不一致 = 残留产物，自报码不可信 → 回退相位归因。
	if res.TaskID != k.TaskID || res.AttemptNo != k.AttemptNo || res.RunnerSeq != k.Seq {
		return nil
	}
	// runner 自报 succeeded 却退出非零：契约矛盾，保守走相位归因（不采纳自报码）。
	if res.Status != ResultStatusFailed {
		return nil
	}
	if res.Error == nil || res.Error.Code == "" || !domain.KnownCode(res.Error.Code) {
		return nil
	}
	f := res.Error.toFailure()
	f.Detail = mergeDetail(f.Detail, map[string]any{
		"exit_code": *exitCode, "task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
	})
	return f
}

// classifyDeployStateFailure 是 deploy/clean 失败路径的归类（issue #253）：读
// deploy-state.json（§9.2 唯一状态出口），复用 server 侧 deploystate 的归类
// （Parse + FailureFromState：五值 phase 枚举、字段校验、ErrorKind → 附录 D 码），
// 不在本文件重复实现一套口径。同样只做轻量归类：文件缺失 / 解析不过 / 快照未失败
// （queued|accepted|deploying|ready 且无 failure）→ nil，回退 outcome 相位归因。
// 文件落在该执行记录自己的产物目录里（dir 已按 task/attempt/seq 定界），无需
// 内容级标识校验。
func (v *Validator) classifyDeployStateFailure(k domain.RunnerKey,
	outputDir string, exitCode *int32) *domain.Failure {

	data, err := os.ReadFile(filepath.Join(outputDir, "deploy-state.json"))
	if err != nil {
		return nil
	}
	ds, perr := deploystate.Parse(data)
	if perr != nil {
		return nil // 坏文件不判失败（§9.5）：回退相位归因
	}
	f := deploystate.FailureFromState(ds)
	if f == nil {
		return nil
	}
	// #253 口径：runner 自报的码若是附录 D 已知码就**原样采纳**。FailureFromState 走
	// ErrorKind()，而它只认 DEPLOY_FAILED / DEPLOY_BLOCKED——CLEANUP_FAILED /
	// ENDPOINT_UNREACHABLE / PRECHECK_FAILED 这类已知码在 blocked 相位会被改写成
	// DEPLOY_BLOCKED，在 ready/deploying 相位直接返回 nil（丢成 RUNNER_NONZERO_EXIT）。
	if rf := ds.Failure; rf != nil && domain.KnownCode(rf.Code) {
		msg := rf.Message
		if msg == "" {
			msg = ds.Reason
		}
		if msg == "" {
			msg = "deploy failed: " + ds.Phase
		}
		reason := rf.Reason
		if reason == "" {
			reason = ds.ErrorKind()
		}
		f = &domain.Failure{
			Code:      rf.Code,
			Message:   msg,
			Detail:    map[string]any{"reason": reason, "deploy_phase": ds.Phase},
			Retryable: domain.Retryable(rf.Code),
		}
	}
	f.Detail = mergeDetail(f.Detail, map[string]any{
		"exit_code": *exitCode, "task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
	})
	return f
}

// classifyNonzero 非零退出的失败归类（C-7.1 第 6 条）：result.json 的 error.code 属
// 附录 D → 用该码 + 实例 retryable；否则回退 RUNNER_NONZERO_EXIT。
func (v *Validator) classifyNonzero(k domain.RunnerKey, exitCode *int32, res *Result) *domain.Failure {
	if exitCode == nil || *exitCode == 0 {
		return nil
	}
	if res != nil && res.Error != nil && res.Error.Code != "" && domain.KnownCode(res.Error.Code) {
		f := res.Error.toFailure()
		f.Detail = mergeDetail(f.Detail, map[string]any{
			"exit_code": *exitCode, "task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
		})
		return f
	}
	return &domain.Failure{
		Code:    domain.CodeRunnerNonzeroExit,
		Message: fmt.Sprintf("runner 以退出码 %d 结束", *exitCode),
		Detail: map[string]any{
			"exit_code": *exitCode, "task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
		},
		Retryable: false,
	}
}

// ValidateResult 是设计文档点名的函数入口（C-7.1：report.ValidateResult）。
func ValidateResult(ctx context.Context, k domain.RunnerKey, role, outputDir string,
	maxBytes int64, exitCode *int32) *domain.Failure {
	v := &Validator{MaxBytes: maxBytes}
	return v.ValidateRunnerOutput(ctx, k, role, outputDir, exitCode)
}

func (v *Validator) invalidFailure(k domain.RunnerKey, msg string) *domain.Failure {
	return &domain.Failure{
		Code:    domain.CodeResultInvalid,
		Message: msg,
		Detail: map[string]any{
			"task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
		},
		Retryable: false,
	}
}

func (v *Validator) invalidIssues(k domain.RunnerKey, issues []string) *domain.Failure {
	items := make([]any, 0, len(issues))
	for _, is := range issues {
		items = append(items, is)
	}
	return &domain.Failure{
		Code:    domain.CodeResultInvalid,
		Message: "result.json 不符合附录 A（schema 2.0）",
		Detail: map[string]any{
			"issues": items, "task_id": k.TaskID, "attempt_no": k.AttemptNo, "seq": k.Seq,
		},
		Retryable: false,
	}
}

func isNotDir(dir string) bool {
	st, err := os.Stat(dir)
	return err != nil || !st.IsDir()
}

// ---- result.json 的形状（附录 A schema 2.0）--------------------------------

// Result 是 result.json 的解析结果。未知字段忽略（前向兼容，K-10）。
type Result struct {
	SchemaVersion string           `json:"schema_version"`
	TaskID        string           `json:"task_id"`
	AttemptNo     int              `json:"attempt_no"`
	RunnerSeq     int              `json:"runner_seq"`
	Runner        RunnerRef        `json:"runner"`
	Status        string           `json:"status"`
	StartedAt     string           `json:"started_at"`
	FinishedAt    string           `json:"finished_at"`
	DurationMS    *int64           `json:"duration_ms,omitempty"`
	Workload      map[string]any   `json:"workload,omitempty"`
	Metrics       []Metric         `json:"metrics"`
	Error         *resultWireError `json:"error"`
	Artifacts     []ArtifactRef    `json:"artifacts,omitempty"`
	Notes         string           `json:"notes,omitempty"`
	Metadata      map[string]any   `json:"metadata,omitempty"`
}

// resultWireError 是 result.json 里 error 对象的**线上形态**（附录 A schema 2.0）。
//
// 不能直接复用 domain.Failure：附录 A 把 `error.detail` 定义为**自由字符串**
// （runner 侧一律写 `"detail": ""`），而 domain.Failure.Detail 是 map[string]any；
// 直接按 domain.Failure 解析会得到
//
//	json: cannot unmarshal string into Go struct field Failure.error.detail of type map[string]interface {}
//
// 整个 unmarshal 失败 → 自报码被丢弃 → 落 RUNNER_NONZERO_EXIT（#295）。
// 这里把 detail 保留成原始 JSON，归类时再规范化成 map（字符串 → {"message": s}）。
type resultWireError struct {
	Code      string          `json:"code"`
	Message   string          `json:"message"`
	Detail    json.RawMessage `json:"detail,omitempty"`
	Retryable bool            `json:"retryable"`
}

// toFailure 把 wire error 转成平台内部 Failure（detail 归一成对象）。
func (e *resultWireError) toFailure() *domain.Failure {
	if e == nil {
		return nil
	}
	return &domain.Failure{
		Code:      e.Code,
		Message:   e.Message,
		Detail:    decodeResultDetail(e.Detail),
		Retryable: e.Retryable,
	}
}

// decodeResultDetail 把附录 A 的 detail（自由字符串；历史也有对象）归一成平台
// Failure.detail 的对象形态：
//   - 字符串非空 → {"message": <s>}
//   - 对象       → 原样
//   - ""/null/缺失 → {}
//   - 其它（数字/数组）→ {"value": <v>}，不丢信息
func decodeResultDetail(raw json.RawMessage) map[string]any {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		// 父 JSON 已经解析通过，这里理论上是不可达的；保留原文便于排查。
		return map[string]any{"raw": string(raw)}
	}
	switch d := v.(type) {
	case nil:
		return map[string]any{}
	case map[string]any:
		return d
	case string:
		if d == "" {
			return map[string]any{}
		}
		return map[string]any{"message": d}
	default:
		return map[string]any{"value": d}
	}
}

// RunnerRef 是 result.json 里的 Runner 自述。
type RunnerRef struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	ImageRef string `json:"image_ref,omitempty"`
}

// Metric 是 metrics[] 的一项。
type Metric struct {
	Name       string         `json:"name"`
	Value      *float64       `json:"value"`
	Unit       string         `json:"unit"`
	Statistic  string         `json:"statistic"`
	LabelMap   map[string]any `json:"labels,omitempty"`
	SampleSize *int64         `json:"sample_size,omitempty"`
}

// ArtifactRef 是 artifacts[] 的一项。
type ArtifactRef struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

// 结果状态（Runner 视角）。
const (
	ResultStatusSucceeded = "succeeded"
	ResultStatusFailed    = "failed"
)

// SchemaVersion2 是 result.json 的当前 schema 版本（附录 A 2.0）。
const SchemaVersion2 = "2.0"

// validStatistics 是 metrics[].statistic 的枚举（附录 A，9 值）。
var validStatistics = map[string]bool{
	"mean": true, "p50": true, "p90": true, "p95": true, "p99": true,
	"min": true, "max": true, "sum": true, "count": true,
}

// validateShape 校验必填字段与唯一性，返回字段级 issue 列表（C-7.1 第 3/5 条）。
func (r *Result) validateShape() []string {
	var issues []string
	add := func(format string, args ...any) { issues = append(issues, fmt.Sprintf(format, args...)) }

	if r.SchemaVersion != SchemaVersion2 {
		add("schema_version 必须是 %q，得到 %q", SchemaVersion2, r.SchemaVersion)
	}
	if r.TaskID == "" {
		add("缺少 task_id")
	}
	if r.AttemptNo < 1 {
		add("缺少 attempt_no（独立运行时填 1，§5.10）")
	}
	if r.RunnerSeq < 1 {
		add("缺少 runner_seq（独立运行时填 1，§5.10）")
	}
	if r.Runner.Name == "" {
		add("缺少 runner.name")
	}
	if r.Runner.Version == "" {
		add("缺少 runner.version")
	}
	switch r.Status {
	case ResultStatusSucceeded, ResultStatusFailed:
	default:
		add("status 只能是 succeeded|failed，得到 %q", r.Status)
	}
	if r.StartedAt == "" {
		add("缺少 started_at")
	}
	if r.FinishedAt == "" {
		add("缺少 finished_at")
	}
	if r.Metrics == nil {
		add("缺少 metrics（允许空数组，但不能缺字段）")
	}
	if r.Status == ResultStatusFailed && r.Error == nil {
		add("status=failed 时 error 必填（软要求用于失败归类，D-74）")
	}

	type seenKey struct{ name, statistic, labels string }
	seen := map[seenKey]bool{}
	for i, m := range r.Metrics {
		if m.Name == "" {
			add("metrics[%d].name 必填", i)
		} else if strings.Contains(m.Name, " ") || m.Name != strings.ToLower(m.Name) && hasUpper(m.Name) {
			// §5.9：name 用 snake_case（软校验：仅提示大写）。
			add("metrics[%d].name=%q 建议 snake_case（§5.9）", i, m.Name)
		}
		if !validStatistics[m.Statistic] {
			add("metrics[%d].statistic=%q 不在枚举内", i, m.Statistic)
		}
		labels := labelsKey(m.LabelMap)
		k := seenKey{name: m.Name, statistic: m.Statistic, labels: labels}
		if seen[k] {
			add("metrics[%d] 与前面重复（name+statistic+labels 必须唯一）", i)
		}
		seen[k] = true
	}
	return issues
}

func hasUpper(s string) bool {
	for _, r := range s {
		if r >= 'A' && r <= 'Z' {
			return true
		}
	}
	return false
}

// labelsKey 把 labels 规范化成稳定字符串（map 顺序无关）。
func labelsKey(labels map[string]any) string {
	if len(labels) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(k)
		b.WriteString("=")
		v, _ := json.Marshal(labels[k])
		b.Write(v)
	}
	b.WriteString("}")
	return b.String()
}

func mergeDetail(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
