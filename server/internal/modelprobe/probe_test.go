package modelprobe

// 探针 Job manifest 的单元测试（不需要真 K8s）。
//
// 关键不变量：
//   - **不带** `argus.io/managed` label —— GC 只把 managed 对象当 runner 孤儿回收
//     （gc.go 规则 2 会把"managed 且库里无执行记录"的 Job 删掉，探针绝不能被它误伤；
//     自清靠 ttlSecondsAfterFinished + 读完日志删 Job，终态遗留由 executor.CollectGarbage
//     按 `argus.io/component=model-probe` 兜底清扫）；
//   - 带 `argus.io/component=model-probe`（GC 兜底网的筛选标签，Pod 模板同样带）；
//   - 安全上下文 restricted（非 root、drop ALL、seccomp）；
//   - 同 (namespace, claim) 派生同名 Job（幂等），不同 key 不撞名。

import (
	"strings"
	"testing"
)

func TestJobManifestShape(t *testing.T) {
	p := New(nil, "", 0, nil)
	job := p.jobManifest("argus", "models-pvc")

	if job.Name != JobPrefix+"-"+jobSuffix("argus", "models-pvc") {
		t.Fatalf("job name = %s", job.Name)
	}
	if job.Namespace != "argus" {
		t.Fatalf("namespace = %s", job.Namespace)
	}
	if _, managed := job.Labels["argus.io/managed"]; managed {
		t.Fatal("探针 Job 不许带 argus.io/managed label（GC 会把它当孤儿删除）")
	}
	if job.Spec.TTLSecondsAfterFinished == nil || *job.Spec.TTLSecondsAfterFinished != ttlAfterFinishedSeconds {
		t.Fatal("必须带 ttlSecondsAfterFinished 自清")
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
		t.Fatal("backoffLimit 应为 0（失败快暴露）")
	}
	pod := job.Spec.Template.Spec
	if pod.AutomountServiceAccountToken != nil && *pod.AutomountServiceAccountToken {
		t.Fatal("探针不需要 ServiceAccount token")
	}
	if len(pod.Volumes) != 1 || pod.Volumes[0].PersistentVolumeClaim == nil ||
		pod.Volumes[0].PersistentVolumeClaim.ClaimName != "models-pvc" {
		t.Fatalf("应 RO 挂 models-pvc: %+v", pod.Volumes)
	}
	c := pod.Containers[0]
	if c.Image != DefaultImage {
		t.Fatalf("默认镜像应为内置 exist-deploy（D-81），实际 = %s", c.Image)
	}
	if len(c.Command) != 1 || c.Command[0] != "/runner/run.sh" {
		t.Fatalf("探针应走 exist-deploy 镜像的 --list-models 模式，command = %v", c.Command)
	}
	if strings.Join(c.Args, " ") != "--list-models "+probeMountPath {
		t.Fatalf("listing 命令应指向 %s: %v", probeMountPath, c.Args)
	}
	if c.SecurityContext == nil || c.SecurityContext.RunAsNonRoot == nil || !*c.SecurityContext.RunAsNonRoot {
		t.Fatal("探针必须非 root（restricted PSA）")
	}
}

func TestJobSuffix(t *testing.T) {
	a := jobSuffix("argus", "models-pvc")
	b := jobSuffix("argus", "models-pvc")
	if a != b {
		t.Fatalf("同 key 应同名: %s vs %s", a, b)
	}
	if a == jobSuffix("argus", "other-pvc") || a == jobSuffix("ns2", "models-pvc") {
		t.Fatal("不同 key 不应撞名")
	}
	if len(a) != 8 {
		t.Fatalf("后缀长度 = %d, want 8", len(a))
	}
}

func TestParseProbeOutput(t *testing.T) {
	// 首选：exist-deploy 的 AG_MODELS_JSON 单行（D-81）
	got, err := parseProbeOutput(strings.NewReader("noise line\nAG_MODELS_JSON:[\"b\",\"a\"]\n"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 2 || got[0] != "b" || got[1] != "a" {
		t.Fatalf("AG_MODELS_JSON 应优先且按原序: %v", got)
	}

	// 空数组（挂载存在但没有模型目录）→ 空切片而不是 nil
	got, err = parseProbeOutput(strings.NewReader("AG_MODELS_JSON:[]\n"))
	if err != nil {
		t.Fatalf("parse empty: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("空数组应返回非 nil 空切片: %#v", got)
	}

	// 兜底：自定义镜像（AG_MODEL_PROBE_IMAGE）逐行输出目录名
	got, err = parseProbeOutput(strings.NewReader("Qwen3-32B\nQwen3-0.6B\n\n"))
	if err != nil {
		t.Fatalf("parse legacy: %v", err)
	}
	if len(got) != 2 || got[0] != "Qwen3-32B" {
		t.Fatalf("逐行兜底 = %v", got)
	}

	// 标记行但不是合法 JSON → 明确报错（不要静默当成目录名）
	if _, err := parseProbeOutput(strings.NewReader("AG_MODELS_JSON:not-json\n")); err == nil {
		t.Fatal("非法 JSON 数组应报错")
	}
}
