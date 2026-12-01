// diagnose.go 是阻塞诊断规则表（观测指南 §3.3）。
//
// 顺序短路，先到先得；证据全程累积。规则 2-5 是 Genet release 层（不依赖消息链），
// 6-14 按消息/等待原因分类（对每条信号先按表序定规则、再按链序取信号），
// 16 兜底 unclassified。规则 1（genet_disabled）与 15（pool_empty）是**池级**结论，
// 由 BuildBlocked 统一产出（"仅在无其它结论时"），不在单对象诊断里给。
//
// 红线 #9：kind 只是索引，reason/evidence 是运维唯一能拿去问 Genet 的东西——原文透传，
// 平台不翻译、不截断语义（hint 是给人看的中文解释，另列）。
package observe

import (
	"regexp"
	"strings"
	"time"
)

// signal 是一条待诊断的信号（原文 + 来源 + 时间）。
type signal struct {
	Source string
	At     *time.Time
	Text   string
}

// QueueFacts 是诊断要的队列事实（规则 12 的非消息判定用）。
type QueueFacts struct {
	Name    string
	Present bool
	State   string // "" = 未知
}

// SubjectKind 区分两类诊断对象。
type SubjectKind int

const (
	SubjectRelease SubjectKind = iota
	SubjectPodGroup
)

// DiagInput 是一次诊断的输入（全部是已合并好的事实）。
type DiagInput struct {
	Subject string
	Kind    SubjectKind

	// Genet release 层。
	ReleaseFound       bool   // release 是否存在（404 → false）
	ReleaseStatus      string // helm status 原文
	ReleaseDescription string
	HasEndpoint        bool
	EndpointStatus     string
	EndpointURL        string
	EndpointMessage    string
	// OpFailureMessage 是 release 404 时 operation-history 的失败原文（§2.10）。
	OpFailureMessage string

	// Pod 层：有关联 Pod 的调度状态（出队判定 = 任一 Pod 有 nodeName，§2.9）。
	UnscheduledPods []string // 未调度（无 nodeName）的 Pod 名
	PodSignals      []signal // 容器 waiting 原因/消息（source=pod）

	// 消息链（已按 §2.8 取值链排序：k8s_event → podgroup → genet_podgroup → …）。
	Signals []signal

	// 队列（规则 12-14）。
	Queue QueueFacts

	// 关联精确度（红线 #10）：release / podgroup / namespace_only / none。
	Attribution string
}

// matchedRule 是一条信号的规则命中结果。
type matchedRule struct {
	order    int // 表序（6..14），越小越优先
	layer    string
	kind     string
	hint     string
	captures []string
}

// diagnose 对单对象跑规则表，返回 nil 表示"没有阻塞证据"。
func diagnose(in DiagInput) *Blocked {
	// 组装信号全集：消息链在前，Pod waiting 在后（同一顺序短路框架下，
	// 规则序优先、链序决胜）。
	signals := make([]signal, 0, len(in.Signals)+len(in.PodSignals)+1)
	signals = append(signals, in.Signals...)
	signals = append(signals, in.PodSignals...)
	// 队列状态是事实信号（规则 12 的"Queue state != Open"判定）；放在最后，
	// 让真实消息优先作为 reason 原文。
	queueStateSig := queueStateSignal(in)
	if queueStateSig != nil {
		signals = append(signals, *queueStateSig)
	}

	waiting := len(in.UnscheduledPods) > 0 || in.Kind == SubjectPodGroup

	// ---- Genet release 层（规则 2-5，短路在前）----
	if b := diagnoseReleaseLayer(in); b != nil {
		b.Evidence = collectEvidence(in, signals, b)
		return b
	}

	// ---- 消息/状态规则（6-14）：按表序找第一个有信号命中的规则 ----
	var winner *matchedRule
	var winSig *signal
	for i := range signals {
		var m *matchedRule
		if signals[i].Source == EvGenetQueue {
			// 队列状态信号是事实（state != Open 才会进链），直接按规则 12 命中。
			m = &matchedRule{order: 12, layer: LayerVolcanoQueue, kind: KindQueueClosed}
		} else {
			m = classifySignal(signals[i], waiting, in.Queue)
		}
		if m == nil {
			continue
		}
		if winner == nil || m.order < winner.order {
			s := signals[i]
			winner, winSig = m, &s
		}
	}
	if winner != nil && winner.order >= 0 {
		b := &Blocked{
			Layer: winner.layer, Kind: winner.kind,
			Reason: winSig.Text, Source: winSig.Source,
			Since:       formatSince(winSig.At),
			Hint:        buildHint(winner),
			Evidence:    collectEvidence(in, signals, nil),
			Attribution: in.Attribution,
		}
		if winner.kind == KindQueueClosed && winSig.Source == EvGenetQueue {
			// 队列状态是事实不是消息：reason 写清原文事实。
			b.Reason = winSig.Text
		}
		return b
	}

	// ---- 规则 16：有异常但都不命中 → unclassified（原样保留 message）----
	if anomaly(in) {
		reason := primaryText(signals)
		if reason == "" && len(in.UnscheduledPods) > 0 {
			reason = "Pod " + in.UnscheduledPods[0] + " 未被调度且无调度反馈"
		}
		if reason != "" || in.Kind == SubjectRelease {
			return &Blocked{
				Layer: LayerUnknown, Kind: KindUnclassified,
				Reason:      reason,
				Source:      primarySource(signals),
				Since:       firstSince(signals),
				Evidence:    collectEvidence(in, signals, nil),
				Attribution: AttrNone, // §3.3 示例：unclassified → attribution=none
			}
		}
	}
	return nil
}

// anomaly 判断"有异常"：release 未被调度的 Pod / PG 卡在等待相位。
func anomaly(in DiagInput) bool {
	switch in.Kind {
	case SubjectRelease:
		return len(in.UnscheduledPods) > 0
	case SubjectPodGroup:
		return true // 调用方只在 PG 等待相位时进入诊断
	}
	return false
}

// diagnoseReleaseLayer 覆盖规则 2-5（release 事实判定，与消息链无关）。
func diagnoseReleaseLayer(in DiagInput) *Blocked {
	mk := func(layer, kind, reason, source string) *Blocked {
		return &Blocked{
			Layer: layer, Kind: kind, Reason: reason, Source: source,
			Attribution: AttrRelease,
		}
	}
	// 规则 2：release 不存在(404) 且 operation-history 有失败 message。
	if !in.ReleaseFound && in.OpFailureMessage != "" {
		b := mk(LayerGenetRelease, KindInstallFailed, in.OpFailureMessage, EvGenetOperationHistory)
		b.Hint = "Genet 后端异步安装失败（release 未创建），原因见操作历史（helm 原文）"
		return b
	}
	if !in.ReleaseFound {
		return nil // 404 且没有失败记录：对象真的不存在，交给 404 语义
	}
	// 规则 3：release 处于失败态。
	if isFailedReleaseStatus(in.ReleaseStatus) {
		reason := firstNonEmpty(in.ReleaseDescription, in.EndpointMessage,
			"release status="+in.ReleaseStatus)
		b := mk(LayerGenetRelease, KindReleaseFailed, reason, EvGenetRelease)
		b.Hint = "Helm release 处于失败状态（failed/superseded/uninstalling/uninstalled）"
		return b
	}
	// 规则 4：端点被阻塞。
	if in.HasEndpoint && in.EndpointStatus == "blocked" {
		b := mk(LayerGenetRelease, KindEndpointBlocked,
			firstNonEmpty(in.EndpointMessage, "endpoint status=blocked"), EvGenetRelease)
		b.Hint = "服务端点被阻塞（Genet callInfo.endpoint.status=blocked）"
		return b
	}
	// 规则 5：已部署但端点未就绪（仅当 Genet 确实给了 callInfo，避免瞎猜）。
	if in.HasEndpoint && in.ReleaseStatus == "deployed" &&
		(in.EndpointStatus != "ready" || in.EndpointURL == "") {
		reason := firstNonEmpty(in.EndpointMessage,
			"endpoint status="+orNone(in.EndpointStatus)+" url="+orNone(in.EndpointURL))
		b := mk(LayerGenetRelease, KindEndpointNotReady, reason, EvGenetRelease)
		b.Hint = "release 已部署但服务端点未就绪"
		return b
	}
	return nil
}

// isFailedReleaseStatus 覆盖 §3.3 规则 3 的失败态集合。
func isFailedReleaseStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "superseded", "uninstalling", "uninstalled":
		return true
	}
	return false
}

// queueStateSignal 是规则 12 的非消息判定：Queue 存在且 state != Open。
func queueStateSignal(in DiagInput) *signal {
	if !in.Queue.Present || in.Queue.State == "" || strings.EqualFold(in.Queue.State, "Open") {
		return nil
	}
	if !waitingOnQueue(in) {
		return nil
	}
	name := firstNonEmpty(in.Queue.Name, "<unknown>")
	return &signal{
		Source: EvGenetQueue,
		Text:   "queue " + name + " state=" + in.Queue.State,
	}
}

// waitingOnQueue 判定该对象是否在等队列（等着的对象才谈得上"被队列卡住"）。
func waitingOnQueue(in DiagInput) bool {
	return in.Kind == SubjectPodGroup || len(in.UnscheduledPods) > 0
}

// ---- 规则 6-14 的消息分类（对单条信号跑一遍表序）------------------------------

var (
	reInsufficientDevice = regexp.MustCompile(`(?i)insufficient\s+([A-Za-z0-9_./-]*(?:gpu|npu|ascend)[A-Za-z0-9_./-]*)`)
	reNodesFraction      = regexp.MustCompile(`(?i)(\d+)\s*/\s*(\d+)\s+nodes?\b`)
	reInsufficientCount  = regexp.MustCompile(`(?i)(\d+)\s+insufficient\b`)
)

// classifySignal 按规则表顺序（6→14）对一条信号分类；waiting 表示对象在等调度。
func classifySignal(s signal, waiting bool, queue QueueFacts) *matchedRule {
	text := s.Text
	lower := strings.ToLower(text)

	// 规则 6：image_pull（waiting.reason 或消息）。
	if containsAny(lower, "imagepullbackoff", "errimagepull", "invalidimagename", "failed to pull image") {
		return &matchedRule{order: 6, layer: LayerPod, kind: KindImagePull}
	}
	// 规则 7：mount_failed。
	if containsAny(lower, "failedmount", "failedattachvolume", "failedcreatepodsandbox") {
		return &matchedRule{order: 7, layer: LayerPod, kind: KindMountFailed}
	}
	// 规则 8：crash_loop。
	if strings.Contains(lower, "crashloopbackoff") {
		return &matchedRule{order: 8, layer: LayerPod, kind: KindCrashLoop}
	}
	// 规则 9：insufficient_device（正则捕获设备键）。
	if m := reInsufficientDevice.FindStringSubmatch(text); m != nil {
		key := strings.TrimRight(m[1], ".") // 句尾标点不属于资源名
		mr := &matchedRule{order: 9, layer: LayerNodeResource, kind: KindInsufficientDevice, captures: []string{key}}
		if f := reNodesFraction.FindStringSubmatch(text); f != nil {
			mr.captures = append(mr.captures, f[1], f[2])
		}
		if n := reInsufficientCount.FindStringSubmatch(text); n != nil {
			mr.captures = append(mr.captures, n[1])
		}
		return mr
	}
	// 规则 10：insufficient_cpu_mem。
	if containsAny(lower, "insufficient cpu", "insufficient memory") {
		return &matchedRule{order: 10, layer: LayerNodeResource, kind: KindInsufficientCPUMem}
	}
	// 规则 11：taint_or_affinity。
	if containsAny(lower, "untolerated taint", "node affinity", "didn't match", "didn‘t match", "were unschedulable") {
		return &matchedRule{order: 11, layer: LayerNodeResource, kind: KindTaintOrAffinity}
	}
	// 规则 12-14：队列层。
	if containsAny(lower, "is not open") {
		return &matchedRule{order: 12, layer: LayerVolcanoQueue, kind: KindQueueClosed}
	}
	if containsAny(lower, "exceed", "overused") || strings.Contains(lower, "capability") {
		return &matchedRule{order: 13, layer: LayerVolcanoQueue, kind: KindQueueCapabilityExceeded}
	}
	if strings.Contains(lower, "queue") && strings.Contains(lower, "not found") {
		return &matchedRule{order: 14, layer: LayerVolcanoQueue, kind: KindQueueNotFound}
	}
	_ = waiting
	_ = queue
	return nil
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// buildHint 生成给人看的中文提示（§3.3 示例：insufficient_device 的 hint 形如
// "需要 8 张 Ascend910（0/8 节点可调度）"）。
func buildHint(m *matchedRule) string {
	switch m.kind {
	case KindInsufficientDevice:
		key := ""
		if len(m.captures) > 0 {
			key = m.captures[0]
		}
		short := key
		if i := strings.LastIndex(key, "/"); i >= 0 {
			short = key[i+1:]
		}
		need := ""
		// captures: [key, have?, total?, need?]（有则追加）
		var have, total string
		if len(m.captures) >= 3 {
			have, total = m.captures[1], m.captures[2]
		}
		if len(m.captures) >= 4 {
			need = m.captures[3]
		}
		var sb strings.Builder
		if need != "" {
			sb.WriteString("需要 " + need + " 张 " + short)
		} else {
			sb.WriteString("缺少加速卡 " + short)
		}
		if have != "" && total != "" {
			sb.WriteString("（" + have + "/" + total + " 节点可调度）")
		}
		return sb.String()
	case KindInsufficientCPUMem:
		return "节点 CPU/内存不足"
	case KindTaintOrAffinity:
		return "节点污点/亲和性不满足"
	case KindQueueClosed:
		return "队列未开放（state != Open），无法出队"
	case KindQueueCapabilityExceeded:
		return "超过队列配额（capability/超用）"
	case KindQueueNotFound:
		return "队列不存在，检查 Volcano 队列名"
	case KindImagePull:
		return "镜像拉取失败，检查镜像名/仓库凭据"
	case KindMountFailed:
		return "卷挂载失败，检查 PVC/挂载配置"
	case KindCrashLoop:
		return "容器反复崩溃（CrashLoopBackOff）"
	case KindVolcanoDisabled:
		return "平台未启用 Volcano 队列调度"
	case KindPoolEmpty:
		return "池内无可用节点（K8s 池节点为 0）"
	case KindInstallFailed:
		return "Genet 后端异步安装失败（release 未创建）"
	case KindReleaseFailed:
		return "Helm release 处于失败状态"
	case KindEndpointBlocked:
		return "服务端点被阻塞"
	case KindEndpointNotReady:
		return "release 已部署但端点未就绪"
	default:
		return "未归类，按 reason 原文排查"
	}
}

// collectEvidence 把全部信号按链序累积为证据（cap 8；规则命中时主信号已作为 reason）。
func collectEvidence(in DiagInput, signals []signal, hit *Blocked) []Evidence {
	out := make([]Evidence, 0, len(signals))
	for i := range signals {
		if len(out) >= 8 {
			break
		}
		out = append(out, Evidence{
			Source: signals[i].Source,
			At:     formatSince(signals[i].At),
			Text:   signals[i].Text,
		})
	}
	if len(out) == 0 && hit != nil {
		out = append(out, Evidence{Source: hit.Source, Text: hit.Reason})
	}
	return out
}

func primaryText(signals []signal) string {
	for i := range signals {
		if strings.TrimSpace(signals[i].Text) != "" {
			return signals[i].Text
		}
	}
	return ""
}

func primarySource(signals []signal) string {
	for i := range signals {
		if strings.TrimSpace(signals[i].Text) != "" {
			return signals[i].Source
		}
	}
	return ""
}

func firstSince(signals []signal) *string {
	for i := range signals {
		if s := formatSince(signals[i].At); s != nil {
			return s
		}
	}
	return nil
}

func formatSince(t *time.Time) *string {
	if t == nil || t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "<empty>"
	}
	return s
}

// 份额/工具：诊断测试与实现共用的小函数。
func timePtr(t time.Time) *time.Time { return &t }
