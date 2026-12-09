package registry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ucm-system/testplane/server/internal/domain"
)

// validManifest 是一份最小可用的 runner.yaml（test 角色，附录 C v2 形态）。
const validManifest = `name: my-runner
version: 1.2.3
display_name: 我的测试
description: |
  用于测试。
role: test
on_failure: continue
entry: ["/runner/run.sh"]
input_format: jsonl
image: registry.example.com/argus/my-runner:1.2.3
resources:
  cpu: "1"
  memory: "256Mi"
  gpu: { resource: nvidia.com/gpu, count: 0 }
concurrency:
  endpoint_exclusive: false
mounts: []
exports: []
consumes: [AG_SERVED_URL, AG_SERVED_MODEL_NAME]
parameters:
  - name: dataset
    type: string
    required: true
    description: 数据集路径
env:
  API_KEY:
    required: false
    secret: true
    description: Bearer token
placeholder: |
  {"dataset":"/data/a"}
`

// writeRunnerDir 在临时目录里造一个合法的 Runner 目录（entry 文件 = run.sh）。
func writeRunnerDir(t *testing.T, root, dir, manifest string) string {
	t.Helper()
	sub := filepath.Join(root, dir)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, RunnerFileName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "run.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return sub
}

func TestParseAcceptsRealEndpointProbe(t *testing.T) {
	// 仓库里的全部真实 runner.yaml 都必须能通过 v2 注册校验。
	// 扫描目录是 runners/（v2 更名已落地；旧写法指向 testers/，一直因目录不存在而整体 skip）。
	entries, err := os.ReadDir(filepath.Join("..", "..", "..", "runners"))
	if err != nil {
		t.Skipf("runners dir not available: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "runners", e.Name(), "runner.yaml"))
		if err != nil {
			t.Skipf("%s: runner.yaml not available: %v", e.Name(), err)
		}
		// 内置 deploy/clean 角色只对内置名单放行（§5.1）；扫描器按目录名判定，这里照做。
		parse := Parse
		if BuiltinRunnerNames()[e.Name()] {
			parse = ParseBuiltin
		}
		if _, err := parse(raw); err != nil {
			t.Errorf("Parse(%s): %v", e.Name(), err)
		}
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "runners", "endpoint-probe", "runner.yaml"))
	if err != nil {
		t.Skipf("real runner.yaml not available: %v", err)
	}
	spec, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse(endpoint-probe): %v", err)
	}
	// 版本随 Runner 演进（当前 1.0.3）：这里只钉契约面，不钉具体版本号。
	if spec.Name != "endpoint-probe" {
		t.Errorf("spec = %s", spec.Key())
	}
	if spec.Role != domain.RolePreCheck || spec.OnFailure != domain.OnFailureAbortTask {
		t.Errorf("role/on_failure = %s/%s", spec.Role, spec.OnFailure)
	}
	if len(spec.Entry) != 1 || spec.Entry[0] != "/runner/run.sh" {
		t.Errorf("entry = %v（exec form 数组，D-66）", spec.Entry)
	}
	if spec.InputFormat != domain.InputFormatJSONL {
		t.Errorf("input_format = %s", spec.InputFormat)
	}
	if !spec.Concurrency.EndpointExclusive {
		t.Errorf("pre_check must be endpoint_exclusive")
	}
	if spec.Exports != nil {
		t.Errorf("pre_check exports 应为空: %v", spec.Exports)
	}
	foundConsumes := map[string]bool{}
	for _, k := range spec.Consumes {
		foundConsumes[k] = true
	}
	if !foundConsumes["AG_SERVED_URL"] || !foundConsumes["AG_SERVED_MODEL_NAME"] {
		t.Errorf("consumes = %v", spec.Consumes)
	}
	if len(spec.Env) != 1 || !spec.Env["ENDPOINT_API_KEY"].Secret {
		t.Errorf("env declarations = %+v", spec.Env)
	}
	if spec.Resources.CPU != "1" || spec.Resources.Memory != "256Mi" {
		t.Errorf("resources = %+v", spec.Resources)
	}
	if spec.Resources.GPU.Count != 0 {
		t.Errorf("gpu count = %d", spec.Resources.GPU.Count)
	}
	// parameters 是 jsonl 结构 schema（name/type/required，D-67）。
	var hasWait bool
	for _, p := range spec.Parameters {
		if p.Name == "wait_timeout_seconds" {
			hasWait = true
			if p.Type != "integer" || p.Required {
				t.Errorf("wait_timeout_seconds = %+v", p)
			}
		}
	}
	if !hasWait {
		t.Error("parameters 缺 wait_timeout_seconds")
	}
}

func TestParseRejectsBrokenManifests(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(string) string
		path   string
	}{
		{name: "pre_check without abort_task", mutate: func(m string) string {
			return strings.Replace(m, "role: test", "role: pre_check", 1)
		}, path: "on_failure"},
		{name: "empty entry", mutate: func(m string) string {
			return strings.Replace(m, `entry: ["/runner/run.sh"]`, "entry: []", 1)
		}, path: "entry"},
		{name: "scalar entry not exec form", mutate: func(m string) string {
			return strings.Replace(m, `entry: ["/runner/run.sh"]`, `entry: "/runner/run.sh"`, 1)
		}, path: "yaml"},
		{name: "bad version", mutate: func(m string) string {
			return strings.Replace(m, "version: 1.2.3", "version: v1", 1)
		}, path: "version"},
		{name: "missing image", mutate: func(m string) string {
			return strings.Replace(m, "image: registry.example.com/argus/my-runner:1.2.3", `image: ""`, 1)
		}, path: "image"},
		{name: "forbidden field timeout_seconds", mutate: func(m string) string {
			return m + "timeout_seconds: 600\n"
		}, path: "timeout_seconds"},
		{name: "forbidden field requires", mutate: func(m string) string {
			return m + "requires: url\n"
		}, path: "requires"},
		{name: "relative mount", mutate: func(m string) string {
			return strings.Replace(m, "mounts: []", "mounts:\n  - name: data\n    mount_path: data/dir\n", 1)
		}, path: "mounts[0].mount_path"},
		{name: "platform mount conflict", mutate: func(m string) string {
			return strings.Replace(m, "mounts: []", "mounts:\n  - name: out\n    path: /workspace/output\n", 1)
		}, path: "mounts[0].mount_path"},
		{name: "bad input_format", mutate: func(m string) string {
			return strings.Replace(m, "input_format: jsonl", "input_format: ini", 1)
		}, path: "input_format"},
		{name: "parameters with yaml format", mutate: func(m string) string {
			m = strings.Replace(m, "input_format: jsonl", "input_format: yaml", 1)
			return m
		}, path: "parameters"},
		{name: "bad param type", mutate: func(m string) string {
			return strings.Replace(m, "type: string", "type: float128", 1)
		}, path: "parameters[0].type"},
		{name: "duplicate export key", mutate: func(m string) string {
			return strings.Replace(m, "exports: []", "exports: [A, A]", 1)
		}, path: "exports"},
		{name: "role deploy rejected for users", mutate: func(m string) string {
			return strings.Replace(m, "role: test", "role: deploy", 1)
		}, path: "role"},
		{name: "unknown input_view", mutate: func(m string) string {
			m = strings.Replace(m, "input_format: jsonl", "input_format: yaml", 1)
			return m + "input_view: uc-stack-v9\n"
		}, path: "input_view"},
		{name: "input_view on jsonl", mutate: func(m string) string {
			return m + "input_view: uc-stack-v3\n"
		}, path: "input_view"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.mutate(validManifest)))
			if err == nil {
				t.Fatalf("期望被拒绝")
			}
			var ve *ValidationError
			if !errorAs(err, &ve) {
				t.Fatalf("err = %v, want ValidationError", err)
			}
			found := c.path == "yaml" // yaml 反序列化错误的 path 为空
			for _, fe := range ve.Errors {
				if strings.HasPrefix(fe.Path, c.path) {
					found = true
				}
			}
			if !found {
				t.Fatalf("字段路径 %q 未出现在错误里: %v", c.path, ve.Errors)
			}
		})
	}
}

func TestParseBuiltinAllowsDeployRole(t *testing.T) {
	m := strings.Replace(validManifest, "role: test", "role: deploy", 1)
	m = strings.Replace(m, "on_failure: continue", "on_failure: abort_task", 1)
	m = strings.Replace(m, "name: my-runner", "name: service-deploy", 1)
	spec, err := ParseBuiltin([]byte(m))
	if err != nil {
		t.Fatalf("内置 deploy 应放行: %v", err)
	}
	if spec.Role != domain.RoleDeploy {
		t.Errorf("role = %s", spec.Role)
	}
	// 用户路径拒绝 deploy（ErrForbiddenRole 经 FieldError 呈现）。
	if _, err := Parse([]byte(m)); err == nil || !strings.Contains(err.Error(), "built-in only") {
		t.Fatalf("用户注册 deploy 应拒绝: %v", err)
	}
}

// D-79/D-80：exist-deploy 是「已有服务接入」的内置 deploy runner；mock-deploy 是它的预设条目。
func TestExistDeployAndMockPreset(t *testing.T) {
	root := filepath.Join("..", "..", "..", "runners")
	read := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join(root, name, "runner.yaml"))
		if err != nil {
			t.Skipf("%s/runner.yaml not available: %v", name, err)
		}
		return raw
	}

	exist, err := ParseBuiltin(read("exist-deploy"))
	if err != nil {
		t.Fatalf("ParseBuiltin(exist-deploy): %v", err)
	}
	if exist.Role != domain.RoleDeploy || exist.OnFailure != domain.OnFailureAbortTask {
		t.Errorf("exist-deploy role/on_failure = %s/%s，期望 deploy/abort_task", exist.Role, exist.OnFailure)
	}
	if exist.CleanRunner != "" {
		t.Errorf("exist-deploy 不创建集群对象，不得声明 clean_runner（D-79），实际 %q", exist.CleanRunner)
	}
	if exist.InputFormat != domain.InputFormatJSONL {
		t.Errorf("exist-deploy input_format = %s，期望 jsonl", exist.InputFormat)
	}
	want := []string{"AG_SERVED_URL", "AG_SERVED_MODEL_NAME", "AG_MODEL_PATH", "AG_DEPLOY_REF"}
	if strings.Join(exist.Exports, ",") != strings.Join(want, ",") {
		t.Errorf("exist-deploy exports = %v，期望四件套 %v", exist.Exports, want)
	}

	mock, err := ParseBuiltin(read("mock-deploy"))
	if err != nil {
		t.Fatalf("ParseBuiltin(mock-deploy): %v", err)
	}
	if mock.Role != domain.RoleDeploy || mock.CleanRunner != "" {
		t.Errorf("mock-deploy role/clean_runner = %s/%q，期望 deploy/空", mock.Role, mock.CleanRunner)
	}
	if mock.Image == exist.Image {
		t.Errorf("mock-deploy 应有独立镜像（1.2.5 起解除 D-80 同镜像约束，D-85），实际复用了 %s", mock.Image)
	}
	if !strings.HasPrefix(mock.Image, "ghcr.io/ucm-system/argus-runner-mock-deploy:") {
		t.Errorf("mock-deploy image = %s，期望独立 argus-runner-mock-deploy 镜像", mock.Image)
	}
	if _, ok := mock.Env["AG_ENDPOINT_URL"]; !ok {
		t.Error("mock-deploy 必须预填 AG_ENDPOINT_URL（选中零输入，D-80）")
	}
	if v, ok := mock.Env["AG_MODEL_PATH"]; !ok || v.Default != "/models/Qwen3-32B" {
		t.Errorf("mock-deploy 必须预填 AG_MODEL_PATH=/models/Qwen3-32B（下游 tokenizer runner 消费；缺了 aiperf 会去连 HuggingFace → TokenizerError），got %+v", v)
	}
}

func TestParseAcceptsPathAndMountPathKeys(t *testing.T) {
	m := strings.Replace(validManifest, "mounts: []",
		"mounts:\n  - name: data\n    path: /data\n    read_only: true\n", 1)
	spec, err := Parse([]byte(m))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(spec.Mounts) != 1 || spec.Mounts[0].MountPath != "/data" {
		t.Fatalf("mounts = %+v", spec.Mounts)
	}
}

func TestScanRegistersAndIsIdempotent(t *testing.T) {
	root := t.TempDir()
	writeRunnerDir(t, root, "my-runner", validManifest)
	reg := New(NewMemoryStore(), Options{})
	diff, err := reg.Scan(context.Background(), root)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(diff.Added) != 1 {
		t.Fatalf("diff = %+v", diff)
	}
	diff2, err := reg.Scan(context.Background(), root)
	if err != nil {
		t.Fatalf("Scan#2: %v", err)
	}
	if len(diff2.Unchanged) != 1 || len(diff2.Added) != 0 {
		t.Fatalf("diff2 = %+v（应幂等）", diff2)
	}
	spec, err := reg.Resolve(context.Background(), "my-runner", "")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if spec.Key() != "my-runner@1.2.3" {
		t.Errorf("spec = %s", spec.Key())
	}
}

func TestScanRefusesSameVersionDifferentContent(t *testing.T) {
	root := t.TempDir()
	writeRunnerDir(t, root, "my-runner", validManifest)
	reg := New(NewMemoryStore(), Options{})
	if _, err := reg.Scan(context.Background(), root); err != nil {
		t.Fatalf("Scan#1: %v", err)
	}
	// 改内容不改版本 → 拒绝。
	writeRunnerDir(t, root, "my-runner", strings.Replace(validManifest, "cpu: \"1\"", "cpu: \"2\"", 1))
	_, err := reg.Scan(context.Background(), root)
	if err == nil || !errorIs(err, ErrVersionPinned) {
		t.Fatalf("err = %v, want ErrVersionPinned", err)
	}
}

func TestScanRejectsMissingEntryFile(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "my-runner")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, RunnerFileName), []byte(validManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := reg0().Scan(context.Background(), root)
	if err == nil || !errorIs(err, ErrInvalid) {
		t.Fatalf("entry 文件缺失应拒绝: %v", err)
	}
}

func TestScanRejectsDirectoryNameMismatch(t *testing.T) {
	root := t.TempDir()
	writeRunnerDir(t, root, "wrong-dir", validManifest)
	_, err := reg0().Scan(context.Background(), root)
	if err == nil || !errorIs(err, ErrInvalid) {
		t.Fatalf("目录名不一致应拒绝: %v", err)
	}
}

func TestScanMarksOrphanedInsteadOfDeleting(t *testing.T) {
	root := t.TempDir()
	writeRunnerDir(t, root, "my-runner", validManifest)
	store := NewMemoryStore()
	reg := New(store, Options{})
	if _, err := reg.Scan(context.Background(), root); err != nil {
		t.Fatalf("Scan#1: %v", err)
	}
	// 目录清空 → orphaned。
	if err := os.RemoveAll(filepath.Join(root, "my-runner")); err != nil {
		t.Fatal(err)
	}
	diff, err := reg.Scan(context.Background(), root)
	if err != nil {
		t.Fatalf("Scan#2: %v", err)
	}
	if len(diff.Removed) != 1 {
		t.Fatalf("diff = %+v", diff)
	}
	rec, err := store.GetRunner(context.Background(), "my-runner", "1.2.3")
	if err != nil || !rec.Orphaned {
		t.Fatalf("rec = %+v err=%v（orphaned 必须落库）", rec, err)
	}
}

func TestResolveLatestUsesVersionOrder(t *testing.T) {
	reg := New(NewMemoryStore(), Options{})
	if _, err := reg.RegisterForTest([]byte(validManifest)); err != nil {
		t.Fatalf("register 1.2.3: %v", err)
	}
	v2 := strings.Replace(validManifest, "version: 1.2.3", "version: 1.10.0", 1)
	if _, err := reg.RegisterForTest([]byte(v2)); err != nil {
		t.Fatalf("register 1.10.0: %v", err)
	}
	spec, err := reg.Resolve(context.Background(), "my-runner", "")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if spec.Version != "1.10.0" {
		t.Fatalf("latest = %s, want 1.10.0（VersionLess 排序，含两位小版本）", spec.Version)
	}
	list, err := reg.List(context.Background(), "", true)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %v err=%v", list, err)
	}
	// 版本降序：1.10.0 在 1.2.3 前。
	if !versionLess(list[1].Version, list[0].Version) {
		t.Fatalf("排序错误: %v", list)
	}
}

func TestListFiltersByRole(t *testing.T) {
	reg := New(nil, Options{})
	if _, err := reg.RegisterForTest([]byte(validManifest)); err != nil {
		t.Fatalf("RegisterForTest: %v", err)
	}
	pre := strings.Replace(validManifest, "role: test", "role: pre_check", 1)
	pre = strings.Replace(pre, "on_failure: continue", "on_failure: abort_task", 1)
	pre = strings.Replace(pre, "name: my-runner", "name: probe-runner", 1)
	if _, err := reg.RegisterForTest([]byte(pre)); err != nil {
		t.Fatalf("RegisterForTest(pre): %v", err)
	}
	list, err := reg.List(context.Background(), domain.RolePreCheck, false)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v err=%v", list, err)
	}
	if list[0].Role != domain.RolePreCheck {
		t.Errorf("role = %s", list[0].Role)
	}
}

func TestOnFailureMerge(t *testing.T) {
	if err := ValidateOnFailureMerge(domain.OnFailureAbortTask, domain.OnFailureContinue); err == nil {
		t.Fatal("弱化 abort_task 应拒绝（§7.3）")
	}
	for _, ok := range []struct{ r, m string }{
		{domain.OnFailureAbortTask, domain.OnFailureAbortTask},
		{domain.OnFailureContinue, domain.OnFailureContinue},
		{domain.OnFailureContinue, domain.OnFailureAbortTask},
		{domain.OnFailureContinue, ""},
	} {
		if err := ValidateOnFailureMerge(ok.r, ok.m); err != nil {
			t.Errorf("merge(%s,%s) = %v", ok.r, ok.m, err)
		}
	}
}

func TestEndpointKeyNormalization(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"http://10.0.0.10:8000/v1", "http://10.0.0.10:8000"},
		{"http://EXAMPLE.com", "http://example.com:80"},
	}
	for _, c := range cases {
		if got := EndpointKey(c.raw); got != c.want {
			t.Errorf("EndpointKey(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestValidateInput(t *testing.T) {
	spec := domain.RunnerSpec{
		InputFormat: domain.InputFormatJSONL,
		Parameters: []domain.Param{
			{Name: "dataset", Type: "string", Required: true},
			{Name: "input", Type: "integer"},
		},
	}
	if issues := ValidateInput(spec, "{\"dataset\":\"/a\",\"input\":512}\n"); len(issues) != 0 {
		t.Fatalf("合法输入应通过: %v", issues)
	}
	issues := ValidateInput(spec, "{broken\n")
	if len(issues) == 0 || issues[0].Line != 1 {
		t.Fatalf("issues = %v, want line=1", issues)
	}
	yamlSpec := domain.RunnerSpec{InputFormat: domain.InputFormatYAML}
	if issues := ValidateInput(yamlSpec, "a: 1\n"); len(issues) != 0 {
		t.Fatalf("yaml 输入应只做语法校验: %v", issues)
	}
}

// ---- 小工具 ---------------------------------------------------------------

func reg0() *Registry { return New(NewMemoryStore(), Options{}) }

func errorIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func errorAs(err error, target any) bool { return errors.As(err, target) }

// D-81：parameters[].enum_source 只允许 model_catalog（UI 下拉数据源提示）。
func TestParamEnumSourceValidation(t *testing.T) {
	ok := strings.Replace(validManifest, "    required: true\n    description: 数据集路径",
		"    required: true\n    enum_source: model_catalog\n    description: 数据集路径", 1)
	spec, err := Parse([]byte(ok))
	if err != nil {
		t.Fatalf("enum_source=model_catalog 应通过: %v", err)
	}
	if spec.Parameters[0].EnumSource != domain.EnumSourceModelCatalog {
		t.Fatalf("EnumSource = %q", spec.Parameters[0].EnumSource)
	}

	bad := strings.Replace(ok, "enum_source: model_catalog", "enum_source: something_else", 1)
	if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "enum_source") {
		t.Fatalf("未知 enum_source 应拒绝: %v", err)
	}
}

// D-90：input_view 只允许白名单取值，且只对 yaml 输入有意义。
func TestInputViewValidation(t *testing.T) {
	yamlManifest := strings.Replace(validManifest, "input_format: jsonl", "input_format: yaml", 1)
	// yaml 输入必须把 parameters 清空（既有规则），这里只关心 input_view。
	yamlManifest = strings.Replace(yamlManifest, "parameters:\n  - name: dataset\n    type: string\n    required: true\n    description: 数据集路径\n",
		"parameters: []\n", 1)

	ok := yamlManifest + "input_view: uc-stack-v3\n"
	spec, err := Parse([]byte(ok))
	if err != nil {
		t.Fatalf("input_view=uc-stack-v3 应通过: %v", err)
	}
	if spec.InputView != domain.InputViewUCStackV3 {
		t.Fatalf("InputView = %q", spec.InputView)
	}

	bad := yamlManifest + "input_view: something_else\n"
	if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "input_view") {
		t.Fatalf("未知 input_view 应拒绝: %v", err)
	}

	// 缺省 = 不挂载结构化视图。
	spec, err = Parse([]byte(yamlManifest))
	if err != nil {
		t.Fatalf("缺省 input_view 应通过: %v", err)
	}
	if spec.InputView != "" {
		t.Fatalf("缺省 InputView 应为空, got %q", spec.InputView)
	}

	// jsonl 输入声明 input_view 无意义（结构化视图按 YAML 文档编辑），直接拒绝。
	onJSONL := validManifest + "input_view: uc-stack-v3\n"
	if _, err := Parse([]byte(onJSONL)); err == nil || !strings.Contains(err.Error(), "input_view") {
		t.Fatalf("jsonl 上的 input_view 应拒绝: %v", err)
	}
}

// TestRepoRunnersDirLoads 用**仓库里真实的** runners/ 目录跑一次与 argusd 启动完全相同的
// 注册表扫描（K-3：任何一条不合法 → 拒绝启动）。
//
// 为什么需要它：#131 把 mock-deploy 收敛为 exist-deploy 的预设时删了目录里的 run.sh，
// 单测全绿、CI 全绿，但 main 上的服务镜像**起不来**——注册表校验「entry 文件必须存在于
// Runner 目录」拦住了（content_sha 要覆盖 entry 文件，这是"跑的到底是哪个版本"的来源）。
// 之前没有任何测试对真实目录跑过 Load，这类"目录级"回归只能在部署时才暴露。
func TestRepoRunnersDirLoads(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "runners"))
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Skipf("仓库 runners/ 目录不可达（%s）：%v", dir, err)
	}
	reg := New(nil, Options{})
	diff, err := reg.Load(context.Background(), dir)
	if err != nil {
		t.Fatalf("仓库 runners/ 目录必须能通过注册表扫描（argusd 启动即拒）：%v", err)
	}
	// 内置 runner 一个都不能少：deploy/clean/pre_check 是平台管道的骨架（Added 的 key 是 name@version）
	for _, name := range []string{BuiltinDeployName, BuiltinExistDeployName, BuiltinMockDeployName, BuiltinCleanName, BuiltinPreCheckName} {
		found := false
		for _, k := range diff.Added {
			if strings.HasPrefix(k, name+"@") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("内置 runner %q 不在扫描结果里（Added=%v）", name, diff.Added)
		}
	}
	t.Logf("runners/ 扫描通过：%d 个 Runner（%v）", len(diff.Added), diff.Added)
}

// TestParseResourcesShm：resources.shm 原样进 spec（quantity 合法性在渲染期校验，
// 与 cpu/memory 同策略；附录 C shm 键）。
func TestParseResourcesShm(t *testing.T) {
	raw := "name: shm-runner\n" +
		"version: 1.0.0\n" +
		"role: test\n" +
		"on_failure: continue\n" +
		"entry: [\"/runner/run.sh\"]\n" +
		"input_format: jsonl\n" +
		"image: registry.example/runner:1.0.0\n" +
		"resources:\n" +
		"  cpu: \"1\"\n" +
		"  memory: 1Gi\n" +
		"  shm: 8Gi\n"
	spec, err := parseWithBuiltin([]byte(raw), true)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if spec.Resources.Shm != "8Gi" {
		t.Fatalf("resources.shm = %q, want 8Gi", spec.Resources.Shm)
	}
}

// ---- 部署侧镜像改写（内网仓库）：只改引用，不进 ContentSHA（K-3 口径不变）--------------------

// 内网部署典型形态：ghcr 拉不动，镜像由 harbor 代理；个别 runner 还要换内部构建的版本。
// 改写必须只影响"这次部署用哪个镜像"——同 name+version 的内容指纹保持一致，
// 否则内网 fork runner.yaml / 升 version 的维护成本会落回使用方。
func TestScanRewritesImageByDeploymentPolicy(t *testing.T) {
	root := t.TempDir()
	writeRunnerDir(t, root, "my-runner", validManifest)
	writeRunnerDir(t, root, "special", strings.Replace(strings.Replace(validManifest, "my-runner:1.2.3", "special-runner:2.0.0", 1), "name: my-runner", "name: special", 1))

	reg := New(NewMemoryStore(), Options{
		ImagePrefixMap: map[string]string{
			"registry.example.com/argus/": "harbor.local/mirrors/argus/", // 整批换仓库
			"registry.example.com/":       "harbor.local/mirrors/",       // 更短的兜底前缀
		},
		ImageOverrides: map[string]string{
			"special": "registry.local/argus/argus-runner-special:2.0.0-hotfix", // 按 runner 名整体指定
		},
	})
	if _, err := reg.Scan(context.Background(), root); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	spec, err := reg.Resolve(context.Background(), "my-runner", "")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if spec.Image != "harbor.local/mirrors/argus/my-runner:1.2.3" {
		t.Errorf("前缀改写 = %q，期望最长前缀命中", spec.Image)
	}
	special, err := reg.Resolve(context.Background(), "special", "")
	if err != nil {
		t.Fatalf("Resolve(special): %v", err)
	}
	if special.Image != "registry.local/argus/argus-runner-special:2.0.0-hotfix" {
		t.Errorf("按名覆盖 = %q", special.Image)
	}

	// 同版本同内容在**无改写**的部署里仍是同一指纹：改写不进 ContentSHA，
	// 两个部署对同一 runner 版本的钉死判定一致。
	plain := New(NewMemoryStore(), Options{})
	if _, err := plain.Scan(context.Background(), root); err != nil {
		t.Fatalf("plain Scan: %v", err)
	}
	got, _ := reg.store.GetRunner(context.Background(), "my-runner", "1.2.3")
	want, _ := plain.store.GetRunner(context.Background(), "my-runner", "1.2.3")
	if got.ContentSHA != want.ContentSHA {
		t.Errorf("镜像改写不得改变 ContentSHA：%s != %s", got.ContentSHA, want.ContentSHA)
	}
	if got.Spec.Image == want.Spec.Image {
		t.Errorf("库里的镜像应保留部署侧改写结果，两边却相同：%s", got.Spec.Image)
	}
}
