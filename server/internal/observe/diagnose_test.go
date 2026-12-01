package observe

import (
	"strings"
	"testing"
	"time"
)

// §7.1 规则表用例（表驱动）。

func sig(text string) signal {
	return signal{Source: EvK8sEvent, Text: text}
}

// 消息 0/8 nodes are available: 8 Insufficient huawei.com/Ascend910.
// → layer=node_resource kind=insufficient_device，hint 含 "8 张" 与 "0/8"（§7.1 / §3.3 示例）。
func TestDiagnose_InsufficientDevice(t *testing.T) {
	at := time.Date(2026, 11, 30, 7, 12, 44, 0, time.UTC)
	b := diagnose(DiagInput{
		Subject: "qwen-pg", Kind: SubjectPodGroup,
		Signals: []signal{{Source: EvK8sEvent, At: &at,
			Text: "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910."}},
		Attribution: AttrPodgroup,
	})
	if b == nil {
		t.Fatal("应产生 blocked")
	}
	if b.Layer != LayerNodeResource || b.Kind != KindInsufficientDevice {
		t.Fatalf("layer/kind = %s/%s", b.Layer, b.Kind)
	}
	if b.Reason != "0/8 nodes are available: 8 Insufficient huawei.com/Ascend910." {
		t.Fatalf("reason 必须是原文: %q", b.Reason)
	}
	if b.Source != EvK8sEvent {
		t.Fatalf("source = %q", b.Source)
	}
	if b.Hint != "需要 8 张 Ascend910（0/8 节点可调度）" {
		t.Fatalf("hint = %q", b.Hint)
	}
	if b.Since == nil || *b.Since != "2026-11-30T07:12:44Z" {
		t.Fatalf("since = %v", b.Since)
	}
	if b.Attribution != AttrPodgroup {
		t.Fatalf("attribution = %q", b.Attribution)
	}
	if len(b.Evidence) != 1 || b.Evidence[0].Source != EvK8sEvent {
		t.Fatalf("evidence = %+v", b.Evidence)
	}
}

// 消息 Queue is not open → layer=volcano_queue kind=queue_closed（§7.1）。
func TestDiagnose_QueueClosedByMessage(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "pg", Kind: SubjectPodGroup,
		Signals: []signal{sig("pod q in queue genet-exclusive is not open")},
	})
	if b == nil || b.Layer != LayerVolcanoQueue || b.Kind != KindQueueClosed {
		t.Fatalf("blocked = %+v", b)
	}
}

// Queue state != Open（非消息判定）→ queue_closed（规则 12）。
func TestDiagnose_QueueClosedByState(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "pg", Kind: SubjectPodGroup,
		Queue: QueueFacts{Name: "genet-exclusive", Present: true, State: "Closed"},
	})
	if b == nil || b.Kind != KindQueueClosed || b.Source != EvGenetQueue {
		t.Fatalf("blocked = %+v", b)
	}
	if !strings.Contains(b.Reason, "state=Closed") {
		t.Fatalf("reason = %q", b.Reason)
	}
}

// Pod waiting.reason ImagePullBackOff → image_pull（规则 6）。
func TestDiagnose_ImagePull(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "rel", Kind: SubjectRelease,
		PodSignals: []signal{{Source: EvPod, Text: "ImagePullBackOff: back-off pulling image x"}},
	})
	if b == nil || b.Layer != LayerPod || b.Kind != KindImagePull {
		t.Fatalf("blocked = %+v", b)
	}
	// 消息路径：Failed to pull image。
	b = diagnose(DiagInput{Subject: "rel", Kind: SubjectRelease,
		Signals: []signal{sig(`Failed to pull image "reg/x:v1": not found`)}})
	if b == nil || b.Kind != KindImagePull {
		t.Fatalf("blocked = %+v", b)
	}
}

// CrashLoopBackOff → crash_loop（规则 8）；FailedMount → mount_failed（规则 7）。
func TestDiagnose_MountAndCrash(t *testing.T) {
	b := diagnose(DiagInput{Subject: "pg", Kind: SubjectPodGroup,
		PodSignals: []signal{{Source: EvPod, Text: "CrashLoopBackOff"}}})
	if b == nil || b.Kind != KindCrashLoop {
		t.Fatalf("blocked = %+v", b)
	}
	b = diagnose(DiagInput{Subject: "pg", Kind: SubjectPodGroup,
		Signals: []signal{sig("Unable to attach or mount volumes: FailedMount timeout")}})
	if b == nil || b.Kind != KindMountFailed {
		t.Fatalf("blocked = %+v", b)
	}
}

// Insufficient cpu / untolerated taint（规则 10/11）。
func TestDiagnose_CPUAndTaint(t *testing.T) {
	b := diagnose(DiagInput{Subject: "pg", Kind: SubjectPodGroup,
		Signals: []signal{sig("0/3 nodes are available: Insufficient cpu.")}})
	if b == nil || b.Kind != KindInsufficientCPUMem {
		t.Fatalf("blocked = %+v", b)
	}
	b = diagnose(DiagInput{Subject: "pg", Kind: SubjectPodGroup,
		Signals: []signal{sig("0/3 nodes are available: 3 node(s) had untolerated taint {node.kubernetes.io/not-ready: }")}})
	if b == nil || b.Kind != KindTaintOrAffinity {
		t.Fatalf("blocked = %+v", b)
	}
}

// 队列配额超限（规则 13）与队列不存在（规则 14）。
func TestDiagnose_QueueCapabilityAndNotFound(t *testing.T) {
	b := diagnose(DiagInput{Subject: "pg", Kind: SubjectPodGroup,
		Signals: []signal{sig("pod resources exceed queue capability")}})
	if b == nil || b.Kind != KindQueueCapabilityExceeded {
		t.Fatalf("blocked = %+v", b)
	}
	b = diagnose(DiagInput{Subject: "pg", Kind: SubjectPodGroup,
		Signals: []signal{sig("queue test-queue not found")}})
	if b == nil || b.Kind != KindQueueNotFound {
		t.Fatalf("blocked = %+v", b)
	}
}

// 规则 2：release 404 + operation-history 有 message → install_failed。
func TestDiagnose_InstallFailed(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "rel", Kind: SubjectRelease,
		ReleaseFound:     false,
		OpFailureMessage: "Error: failed to render chart: no such file",
	})
	if b == nil || b.Layer != LayerGenetRelease || b.Kind != KindInstallFailed {
		t.Fatalf("blocked = %+v", b)
	}
	if b.Reason != "Error: failed to render chart: no such file" || b.Source != EvGenetOperationHistory {
		t.Fatalf("reason/source = %q/%q", b.Reason, b.Source)
	}
	if b.Attribution != AttrRelease {
		t.Fatal("attribution 应为 release")
	}
}

// 规则 3：release failed → 理由取 description → endpoint.message → helm 原文。
func TestDiagnose_ReleaseFailed(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "failed",
		ReleaseDescription: "Upgrade \"rel\" failed: timeout",
		HasEndpoint:        true, EndpointStatus: "blocked", EndpointMessage: "waiting for gpu",
	})
	if b == nil || b.Kind != KindReleaseFailed {
		t.Fatalf("blocked = %+v", b)
	}
	if b.Reason != "Upgrade \"rel\" failed: timeout" {
		t.Fatalf("reason 应优先 description: %q", b.Reason)
	}

	// description 为空 → endpoint.message。
	b = diagnose(DiagInput{Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "superseded",
		HasEndpoint: true, EndpointStatus: "ready", EndpointURL: "http://x", EndpointMessage: "emm"})
	if b == nil || b.Reason != "emm" {
		t.Fatalf("reason = %q", b.Reason)
	}

	// 全空 → helm 原文（status）。
	b = diagnose(DiagInput{Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "uninstalled"})
	if b == nil || !strings.Contains(b.Reason, "uninstalled") {
		t.Fatalf("reason = %q", b.Reason)
	}
}

// 规则 4/5：endpoint blocked / deployed 但未就绪。
func TestDiagnose_EndpointRules(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "deployed",
		HasEndpoint: true, EndpointStatus: "blocked", EndpointMessage: "waiting for gpu",
	})
	if b == nil || b.Kind != KindEndpointBlocked || b.Reason != "waiting for gpu" {
		t.Fatalf("blocked = %+v", b)
	}

	b = diagnose(DiagInput{
		Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "deployed",
		HasEndpoint: true, EndpointStatus: "pending", EndpointURL: "",
	})
	if b == nil || b.Kind != KindEndpointNotReady {
		t.Fatalf("blocked = %+v", b)
	}

	// deployed + ready + url → 不阻塞。
	b = diagnose(DiagInput{
		Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "deployed",
		HasEndpoint: true, EndpointStatus: "ready", EndpointURL: "http://x",
	})
	if b != nil {
		t.Fatalf("健康 release 不应有 blocked: %+v", b)
	}

	// 没有 callInfo（HasEndpoint=false）时不猜 endpoint_not_ready。
	b = diagnose(DiagInput{Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "deployed"})
	if b != nil {
		t.Fatalf("无 callInfo 不该判 endpoint_not_ready: %+v", b)
	}
}

// 规则 16：有异常但都不命中 → unclassified，attribution=none（§3.3 示例）。
func TestDiagnose_Unclassified(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "pg", Kind: SubjectPodGroup,
		Signals: []signal{sig("Gated by gang")},
	})
	if b == nil || b.Layer != LayerUnknown || b.Kind != KindUnclassified {
		t.Fatalf("blocked = %+v", b)
	}
	if b.Reason != "Gated by gang" {
		t.Fatalf("reason 必须原样保留: %q", b.Reason)
	}
	if b.Attribution != AttrNone {
		t.Fatalf("attribution = %q，期望 none", b.Attribution)
	}

	// PG 等待但无任何信号 → 不产生 blocked（等待 ≠ 阻塞）。
	if b := diagnose(DiagInput{Subject: "pg", Kind: SubjectPodGroup}); b != nil {
		t.Fatalf("无信号的等待 PG 不该 blocked: %+v", b)
	}
}

// Pod 全部已调度、无消息 → 不阻塞（§2.9 出队判定）。
func TestDiagnose_ScheduledReleaseClean(t *testing.T) {
	b := diagnose(DiagInput{
		Subject: "rel", Kind: SubjectRelease,
		ReleaseFound: true, ReleaseStatus: "deployed",
	})
	if b != nil {
		t.Fatalf("健康 release 不该 blocked: %+v", b)
	}
}
