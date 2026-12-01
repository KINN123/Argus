// services.go 是服务与 PodGroup 视图的合并（观测指南 §3.3 / §4.2–4.5）。
//
// 关联规则（红线 #10：关联不精确要标注）：
//
//	release ↔ Pod：label(app.kubernetes.io/instance)==release 或 Pod 名以 release 开头；
//	release ↔ PodGroup：先按 namespace 收窄，再按名字前缀/包含匹配；
//	找不到且该 ns 只有一个 PG → attribution=namespace_only；否则 none。
package observe

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/ucm-system/testplane/server/internal/genet"
	"github.com/ucm-system/testplane/server/internal/k8s"
)

// ---- PodGroup 视图（§4.2）----------------------------------------------------

type PodGroupsResponse struct {
	GeneratedAt time.Time `json:"generated_at"`
	Sources     Sources   `json:"sources"`
	Queue       string    `json:"queue"`
	PoolType    string    `json:"pool_type"`
	Summary     PGSummary `json:"summary"`
	Items       []PGItem  `json:"items"`
}

type PGItem struct {
	Name        string          `json:"name"`
	Namespace   string          `json:"namespace"`
	Phase       string          `json:"phase"`
	Queue       string          `json:"queue"`
	Reason      string          `json:"reason"`
	Since       *string         `json:"since,omitempty"`
	Blocked     *Blocked        `json:"blocked,omitempty"`
	Conditions  []ConditionView `json:"conditions,omitempty"`
	GenetReason string          `json:"genet_reason"`
	InK8s       bool            `json:"in_k8s"`
	InGenet     bool            `json:"in_genet"`
	Attribution string          `json:"attribution"`
}

type ServicesResponse struct {
	GeneratedAt time.Time      `json:"generated_at"`
	Sources     Sources        `json:"sources"`
	Items       []ServiceItem  `json:"items"`
	Summary     ServiceSummary `json:"summary"`
}

type ServiceSummary struct {
	Total   int `json:"total"`
	Ready   int `json:"ready"`
	Blocked int `json:"blocked"`
	Unknown int `json:"unknown"`
}

type ServiceItem struct {
	Name        string       `json:"name"`
	Namespace   string       `json:"namespace"`
	Status      string       `json:"status"`
	Model       string       `json:"model"`
	Description string       `json:"description"`
	Endpoint    EndpointView `json:"endpoint"`
	Pods        []ServicePod `json:"pods"`
	Scheduled   bool         `json:"scheduled"`
	OwnedBy     string       `json:"owned_by"` // argus | external（反查不到就 external，§4.3）
	TaskID      string       `json:"task_id"`
	Blocked     *Blocked     `json:"blocked,omitempty"`
	Attribution string       `json:"attribution"`
}

type EndpointView struct {
	Status  string `json:"status"`
	URL     string `json:"url"`
	Message string `json:"message"`
}

type ServicePod struct {
	Name          string `json:"name"`
	Namespace     string `json:"namespace"`
	Node          string `json:"node"`
	Ready         bool   `json:"ready"`
	Phase         string `json:"phase"`
	Restarts      int    `json:"restarts"`
	WaitingReason string `json:"waiting_reason,omitempty"`
	Scheduled     bool   `json:"scheduled"`
}

// ServiceDetail = §4.3 单项 + raw / podgroups / events / failure_message（§4.4）。
type ServiceDetail struct {
	ServiceItem
	Raw            json.RawMessage `json:"raw,omitempty"`
	PodGroups      []PGItem        `json:"podgroups"`
	Events         []EventView     `json:"events"`
	FailureMessage string          `json:"failure_message,omitempty"`
}

type EventView struct {
	Namespace string  `json:"namespace"`
	Reason    string  `json:"reason"`
	Message   string  `json:"message"`
	Kind      string  `json:"kind"`
	Object    string  `json:"object"`
	Count     int     `json:"count"`
	LastTime  *string `json:"last_time,omitempty"`
}

type BlockedResponse struct {
	GeneratedAt time.Time     `json:"generated_at"`
	Sources     Sources       `json:"sources"`
	Items       []BlockedItem `json:"items"`
}

type BlockedItem struct {
	Layer     string  `json:"layer"`
	Kind      string  `json:"kind"`
	Subject   string  `json:"subject"`
	Namespace string  `json:"namespace"`
	TaskID    string  `json:"task_id"`
	Blocked   Blocked `json:"blocked"`
}

// ---- PodGroup 视图构建 --------------------------------------------------------

// BuildPodGroups 双源并集：同一 (namespace,name) 合并，保留两边标记（§4.2）。
// Genet 只有摘要（可能没有 name/namespace）：没有 name 的条目只进 summary 计数。
func BuildPodGroups(g genet.Snapshot, ks k8s.ObserveSnapshot, now time.Time) PodGroupsResponse {
	resp := PodGroupsResponse{GeneratedAt: now.UTC(), Items: []PGItem{}}
	resp.Sources = Sources{Genet: genetSourceOf(g), K8s: k8sSourceOf(ks)}

	poolQueue := poolQueueName(g)
	resp.Queue = poolQueue
	if g.Queue != nil {
		resp.PoolType = firstNonEmpty(g.Queue.PoolType, queuePoolType(g.Queue.Queue))
	}

	// K8s 侧：必须按池队列过滤（红线 #6）。池队列未知（Genet 不可用）时不给
	// K8s 条目——集群其它业务的 PG 会把"池负载"顶上去，宁缺毋滥。
	byKey := map[string]*PGItem{}
	order := []string{}
	if poolQueue != "" {
		for i := range ks.PodGroups {
			pg := ks.PodGroups[i]
			if pg.Queue == "" || pg.Queue != poolQueue {
				continue
			}
			item := &PGItem{
				Name:        pg.Name,
				Namespace:   pg.Namespace,
				Phase:       pg.Phase,
				Queue:       pg.Queue,
				Reason:      pg.Reason(),
				Since:       formatSince(ptrTime(pg.Since())),
				Conditions:  conditionViews(pg.Conditions),
				InK8s:       true,
				Attribution: AttrPodgroup,
			}
			key := pg.Namespace + "/" + pg.Name
			byKey[key] = item
			order = append(order, key)
		}
	}

	// Genet 侧合并：有 name 的并集，无 name 的只计数。
	genetCounted := false
	for i := range g.PodGroups {
		gpg := &g.PodGroups[i]
		genetCounted = true
		if gpg.Name == "" {
			continue // 摘要缺 name：无法建立身份，只进 summary（可能漏采，§1.3）
		}
		key := gpg.Namespace + "/" + gpg.Name
		item, ok := byKey[key]
		if !ok && gpg.Namespace == "" {
			// Genet 没给 namespace：按 name 在 K8s 条目里找同名。
			for k, it := range byKey {
				if it.Name == gpg.Name {
					item, ok = it, true
					key = k
					break
				}
			}
		}
		if ok {
			item.InGenet = true
			item.GenetReason = gpg.Reason()
			if item.Namespace == "" && gpg.Namespace != "" {
				item.Namespace = gpg.Namespace
			}
			if item.Phase == "" {
				item.Phase = gpg.Phase
			}
		} else {
			item = &PGItem{
				Name:        gpg.Name,
				Namespace:   gpg.Namespace,
				Phase:       gpg.Phase,
				Queue:       poolQueue,
				GenetReason: gpg.Reason(),
				InGenet:     true,
				Attribution: AttrNone,
			}
			byKey[key] = item
			order = append(order, key)
		}
	}

	// summary：Genet 可用 → Genet 口径（池范围）；不可用 → K8s（池队列过滤后）；
	// 都没有 → -1（未知 ≠ 0）。
	switch {
	case g.Genet.Available && genetCounted:
		resp.Summary = genetPGSummary(g.PodGroups)
	case poolQueue != "":
		for _, key := range order {
			resp.Summary.countPhase(byKey[key].Phase)
		}
	default:
		resp.Summary = PGSummary{Running: -1, Inqueue: -1, Pending: -1, Unknown: -1}
	}

	// 逐条：reason 取值链（§2.8）+ 诊断。
	queueFacts := queueFactsOf(g)
	for _, key := range order {
		item := byKey[key]
		signals := pgSignals(item.Name, ks, g)
		diag := diagnose(DiagInput{
			Subject: item.Name, Kind: SubjectPodGroup,
			Signals:     signals,
			Queue:       queueFacts,
			Attribution: item.Attribution,
		})
		if item.Phase == "" || isWaitingPhase(item.Phase) {
			// 只有等待相位才谈"阻塞"；Running/Succeeded 不进 blocked。
			item.Blocked = diag
		}
		if item.Reason == "" {
			item.Reason = primaryText(signals)
		}
		resp.Items = append(resp.Items, *item)
	}

	sort.SliceStable(resp.Items, func(i, j int) bool {
		if resp.Items[i].Namespace != resp.Items[j].Namespace {
			return resp.Items[i].Namespace < resp.Items[j].Namespace
		}
		return resp.Items[i].Name < resp.Items[j].Name
	})
	return resp
}

func (s *PGSummary) countPhase(phase string) {
	switch phase {
	case "Running":
		s.Running++
	case "Inqueue":
		s.Inqueue++
	case "Pending":
		s.Pending++
	default:
		s.Unknown++
	}
}

func genetPGSummary(groups []genet.PodGroupSummary) PGSummary {
	var s PGSummary
	for i := range groups {
		s.countPhase(groups[i].Phase)
	}
	return s
}

func isWaitingPhase(phase string) bool {
	switch phase {
	case "Inqueue", "Pending", "Unknown", "":
		return true
	}
	return false
}

// pgSignals 是一条 PG 的消息链（§2.8）：PG 事件 → K8s PG condition → Genet PG condition。
func pgSignals(name string, ks k8s.ObserveSnapshot, g genet.Snapshot) []signal {
	var out []signal
	// PodGroup 事件（kind=PodGroup，object=PG 名）。
	for i := range ks.Events {
		ev := ks.Events[i]
		if ev.Kind == "PodGroup" && ev.Object == name {
			out = append(out, signal{Source: EvK8sEvent, At: ptrTime(ev.LastTime), Text: ev.Message})
		}
	}
	for i := range ks.PodGroups {
		if ks.PodGroups[i].Name == name && ks.PodGroups[i].Reason() != "" {
			out = append(out, signal{Source: EvPodgroup, At: ptrTime(ks.PodGroups[i].Since()),
				Text: ks.PodGroups[i].Reason()})
		}
	}
	for i := range g.PodGroups {
		if g.PodGroups[i].Name == name && g.PodGroups[i].Reason() != "" {
			out = append(out, signal{Source: EvGenetPodgroup, At: nil, Text: g.PodGroups[i].Reason()})
		}
	}
	return out
}

// ---- 服务视图构建 --------------------------------------------------------------

// BuildServices 从 Genet 服务清单出发，K8s 补 Pod 细节与事件。
func BuildServices(g genet.Snapshot, ks k8s.ObserveSnapshot,
	taskByRelease func(ctx context.Context, release string) (string, bool), now time.Time) ServicesResponse {
	resp := ServicesResponse{GeneratedAt: now.UTC(), Items: []ServiceItem{}}
	resp.Sources = Sources{Genet: genetSourceOf(g), K8s: k8sSourceOf(ks)}
	queueFacts := queueFactsOf(g)

	for i := range g.Releases {
		rel := &g.Releases[i]
		item := buildServiceItem(rel, ks, g, queueFacts)
		if taskByRelease != nil {
			if taskID, ok := taskByRelease(context.Background(), rel.Name); ok {
				item.OwnedBy = "argus"
				item.TaskID = taskID
			} else {
				item.OwnedBy = "external"
			}
		} else {
			item.OwnedBy = "external"
		}
		resp.Items = append(resp.Items, item)
	}

	if !g.Genet.Available {
		// Genet 不可用：items 为空，但 summary 必须是"未知"而不是 0
		//（红线 #1：降级不得被渲染成"当前无服务"；前端按 sources 区分三种空语义）。
		resp.Summary = ServiceSummary{Total: -1, Ready: -1, Blocked: -1, Unknown: -1}
		return resp
	}
	for i := range resp.Items {
		switch {
		case resp.Items[i].Status == "deployed":
			resp.Summary.Ready++
		case resp.Items[i].Status == "" || strings.EqualFold(resp.Items[i].Status, "unknown"):
			resp.Summary.Unknown++
		}
		if resp.Items[i].Blocked != nil {
			resp.Summary.Blocked++
		}
	}
	resp.Summary.Total = len(resp.Items)
	return resp
}

// buildServiceItem 合并一个 release 的 Genet 概要 + K8s Pod/PG/Event。
func buildServiceItem(rel *genet.Release, ks k8s.ObserveSnapshot, g genet.Snapshot, queue QueueFacts) ServiceItem {
	item := ServiceItem{
		Name:        rel.Name,
		Namespace:   rel.Namespace,
		Status:      rel.Status,
		Description: rel.Description,
		Model:       firstNonEmpty(rel.CallInfo.Model, rel.Model),
		Endpoint: EndpointView{
			Status: rel.CallInfo.Endpoint.Status, URL: rel.CallInfo.Endpoint.URL,
			Message: rel.CallInfo.Endpoint.Message,
		},
		Pods: []ServicePod{},
	}

	// K8s Pod 关联：label instance == release，或 Pod 名以 release 开头（同 ns）。
	podByName := map[string]*k8s.PodInfo{}
	releasePods := map[string]*k8s.PodInfo{}
	for i := range ks.Pods {
		p := &ks.Pods[i]
		podByName[p.Namespace+"/"+p.Name] = p
		if rel.Namespace != "" && p.Namespace != rel.Namespace {
			continue
		}
		if p.Release == rel.Name || strings.HasPrefix(p.Name, rel.Name) {
			releasePods[p.Namespace+"/"+p.Name] = p
		}
	}
	if item.Namespace == "" {
		for _, p := range releasePods {
			item.Namespace = p.Namespace
			break
		}
	}

	// Pod 合并：Genet 视角打底，K8s 命中的补细节（phase/waiting/node）。
	for _, gp := range rel.Pods {
		sp := ServicePod{
			Name: gp.Name, Namespace: firstNonEmpty(gp.Namespace, item.Namespace),
			Node: gp.NodeName, Ready: gp.Ready, Phase: gp.Phase,
			Restarts: int(gp.TotalRestarts()), WaitingReason: gp.WaitingReason,
			Scheduled: gp.NodeName != "",
		}
		if kp, ok := podByName[sp.Namespace+"/"+sp.Name]; ok {
			fillFromK8sPod(&sp, kp)
		}
		item.Pods = append(item.Pods, sp)
		if sp.Scheduled {
			item.Scheduled = true
		}
	}
	// K8s 独有的 Pod（Genet 清单漏采时）也补进来。
	for key, kp := range releasePods {
		dup := false
		for _, sp := range item.Pods {
			if sp.Namespace+"/"+sp.Name == key {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		sp := ServicePod{Name: kp.Name, Namespace: kp.Namespace}
		fillFromK8sPod(&sp, kp)
		item.Pods = append(item.Pods, sp)
		if sp.Scheduled {
			item.Scheduled = true
		}
	}

	// PodGroup 关联 + 事件 + 诊断。
	pgs, attribution := associateReleasePGs(rel.Name, item.Namespace, ks, g)
	item.Attribution = attribution
	podNames := make([]string, 0, len(item.Pods))
	for _, sp := range item.Pods {
		podNames = append(podNames, sp.Name)
	}
	pgNames := make([]string, 0, len(pgs))
	for _, pg := range pgs {
		pgNames = append(pgNames, pg.Name)
	}
	signals := releaseSignals(podNames, pgNames, ks, g, releasePods)
	unscheduled := unscheduledPodNames(item.Pods)
	diag := diagnose(DiagInput{
		Subject:            rel.Name,
		Kind:               SubjectRelease,
		ReleaseFound:       true,
		ReleaseStatus:      rel.Status,
		ReleaseDescription: rel.Description,
		HasEndpoint:        rel.CallInfo.Endpoint.Status != "" || rel.CallInfo.Endpoint.URL != "" || rel.CallInfo.Endpoint.Message != "",
		EndpointStatus:     rel.CallInfo.Endpoint.Status,
		EndpointURL:        rel.CallInfo.Endpoint.URL,
		EndpointMessage:    rel.CallInfo.Endpoint.Message,
		PodSignals:         podWaitingSignals(releasePods),
		UnscheduledPods:    unscheduled,
		Signals:            signals,
		Queue:              queue,
		Attribution:        attribution,
	})
	item.Blocked = diag
	return item
}

func fillFromK8sPod(sp *ServicePod, kp *k8s.PodInfo) {
	sp.Namespace = kp.Namespace
	if sp.Node == "" {
		sp.Node = kp.NodeName
	}
	sp.Scheduled = sp.Node != "" || kp.NodeName != ""
	sp.Phase = kp.Phase
	sp.Restarts = int(kp.Restarts)
	sp.WaitingReason = kp.WaitingReason
	if kp.Phase != "" {
		sp.Ready = kp.Phase == "Running"
	}
}

func unscheduledPodNames(pods []ServicePod) []string {
	var out []string
	for _, p := range pods {
		if !p.Scheduled {
			out = append(out, p.Name)
		}
	}
	return out
}

func podWaitingSignals(pods map[string]*k8s.PodInfo) []signal {
	var out []signal
	for _, p := range pods {
		if p.WaitingReason == "" {
			continue
		}
		text := p.WaitingReason
		if p.WaitingMessage != "" {
			text += ": " + p.WaitingMessage
		}
		out = append(out, signal{Source: EvPod, Text: text})
	}
	return out
}

// releaseSignals 组装 release 的消息链（§2.8：FailedScheduling 优先，其余按时间倒序，
// 然后 K8s PG → Genet PG）。
func releaseSignals(podNames, pgNames []string, ks k8s.ObserveSnapshot, g genet.Snapshot,
	releasePods map[string]*k8s.PodInfo) []signal {
	var sched, others []signal
	podSet := map[string]bool{}
	for _, n := range podNames {
		podSet[n] = true
	}
	pgSet := map[string]bool{}
	for _, n := range pgNames {
		pgSet[n] = true
	}
	for i := range ks.Events {
		ev := ks.Events[i]
		hit := (ev.Kind == "Pod" && podSet[ev.Object]) || (ev.Kind == "PodGroup" && pgSet[ev.Object])
		if !hit {
			continue
		}
		s := signal{Source: EvK8sEvent, At: ptrTime(ev.LastTime), Text: ev.Message}
		if ev.Reason == "FailedScheduling" {
			sched = append(sched, s)
		} else {
			others = append(others, s)
		}
	}
	sort.SliceStable(others, func(i, j int) bool {
		return others[i].At != nil && (others[j].At == nil || others[i].At.After(*others[j].At))
	})
	out := append(sched, others...)
	out = append(out, podWaitingSignals(releasePods)...)
	for i := range ks.PodGroups {
		if pgSet[ks.PodGroups[i].Name] && ks.PodGroups[i].Reason() != "" {
			out = append(out, signal{Source: EvPodgroup, At: ptrTime(ks.PodGroups[i].Since()),
				Text: ks.PodGroups[i].Reason()})
		}
	}
	for i := range g.PodGroups {
		if pgSet[g.PodGroups[i].Name] && g.PodGroups[i].Reason() != "" {
			out = append(out, signal{Source: EvGenetPodgroup, Text: g.PodGroups[i].Reason()})
		}
	}
	return out
}

// associateReleasePGs 按 §3.3 关联规则找 release 的 PodGroup。
func associateReleasePGs(releaseName, ns string, ks k8s.ObserveSnapshot, g genet.Snapshot) ([]k8s.PodGroupInfo, string) {
	var matched []k8s.PodGroupInfo
	// namespace 收窄 → 名字前缀/包含匹配。
	nsPGs := make([]k8s.PodGroupInfo, 0, 8)
	for i := range ks.PodGroups {
		pg := ks.PodGroups[i]
		if ns != "" && pg.Namespace != ns {
			continue
		}
		nsPGs = append(nsPGs, pg)
		if pg.Name == releaseName || strings.HasPrefix(pg.Name, releaseName) || strings.Contains(pg.Name, releaseName) {
			matched = append(matched, pg)
		}
	}
	if len(matched) == 0 && len(nsPGs) == 1 {
		// 该 ns 只有一个 PG：如实标注 namespace_only（红线 #10）。
		return []k8s.PodGroupInfo{nsPGs[0]}, AttrNamespaceOnly
	}
	if len(matched) > 0 {
		return matched, AttrPodgroup
	}
	// Genet 侧摘要兜底：有 name 且按名字匹配得上也算关联到（attribution 仍 podgroup，
	// 因为匹配键就是 release 名本身）。只是名字匹配不上的 genet PG 不冒充关联。
	for i := range g.PodGroups {
		gn := g.PodGroups[i].Name
		if gn != "" && (strings.HasPrefix(gn, releaseName) || strings.Contains(gn, releaseName)) {
			return matched, AttrPodgroup
		}
	}
	return matched, AttrNone
}

// ---- 服务详情（§4.4）----------------------------------------------------------

// buildServiceDetail 用直连 Genet 的 release 详情组装（不走 20s 快照）。
func (c *Composer) buildServiceDetail(ctx context.Context, g genet.Snapshot, ks k8s.ObserveSnapshot,
	name string) (ServiceDetail, error) {
	var rel *genet.Release
	failureMessage := ""
	notFound := false

	if c.direct != nil {
		r, err := c.direct.Release(ctx, name)
		switch {
		case err == nil:
			rel = r
		case isGenetNotFound(err):
			notFound = true
			if msg, ferr := c.direct.FailedOperationMessage(ctx, name); ferr == nil && msg != "" {
				failureMessage = msg
			}
		default:
			// Genet 暂时不可达：退回快照缓存（红线 #1：拿不到就 404，不造数）。
			rel = releaseFromSnapshot(g, name)
		}
	} else {
		rel = releaseFromSnapshot(g, name)
	}

	if rel == nil {
		if notFound && failureMessage != "" {
			// 规则 2：release 不存在但操作历史有失败原文——这是可诊断的"安装失败"。
			queue := queueFactsOf(g)
			b := diagnose(DiagInput{
				Subject: name, Kind: SubjectRelease,
				ReleaseFound: false, OpFailureMessage: failureMessage,
				Queue: queue, Attribution: AttrRelease,
			})
			return ServiceDetail{
				ServiceItem: ServiceItem{
					Name: name, Status: "", OwnedBy: "external", Attribution: AttrRelease,
					Blocked: b,
				},
				PodGroups: []PGItem{}, Events: []EventView{},
				FailureMessage: failureMessage,
			}, nil
		}
		return ServiceDetail{}, ErrNotFound
	}

	base := buildServiceItem(rel, ks, g, queueFactsOf(g))
	if c.opt.TaskByRelease != nil {
		if taskID, ok := c.opt.TaskByRelease(ctx, rel.Name); ok {
			base.OwnedBy = "argus"
			base.TaskID = taskID
		} else {
			base.OwnedBy = "external"
		}
	} else {
		base.OwnedBy = "external"
	}

	pgs, _ := associateReleasePGs(rel.Name, base.Namespace, ks, g)
	pgItems := make([]PGItem, 0, len(pgs))
	for _, pg := range pgs {
		pgItems = append(pgItems, PGItem{
			Name: pg.Name, Namespace: pg.Namespace, Phase: pg.Phase, Queue: pg.Queue,
			Reason:      pg.Reason(),
			Since:       formatSince(ptrTime(pg.Since())),
			Conditions:  conditionViews(pg.Conditions),
			InK8s:       true,
			Attribution: AttrPodgroup,
		})
	}
	podNames := make([]string, 0, len(base.Pods))
	for _, sp := range base.Pods {
		podNames = append(podNames, sp.Name)
	}
	events := eventsForPods(podNames, ks)

	detail := ServiceDetail{
		ServiceItem:    base,
		Raw:            rel.Raw,
		PodGroups:      pgItems,
		Events:         events,
		FailureMessage: failureMessage,
	}
	return detail, nil
}

func releaseFromSnapshot(g genet.Snapshot, name string) *genet.Release {
	for i := range g.Releases {
		if g.Releases[i].Name == name {
			r := g.Releases[i]
			return &r
		}
	}
	return nil
}

func isGenetNotFound(err error) bool { return errors.Is(err, genet.ErrNotFound) }

// eventsForPods 抽 Pod 事件为 EventView（§4.4 events[]）。
func eventsForPods(podNames []string, ks k8s.ObserveSnapshot) []EventView {
	set := map[string]bool{}
	for _, n := range podNames {
		set[n] = true
	}
	out := []EventView{}
	for i := range ks.Events {
		ev := ks.Events[i]
		if ev.Kind == "Pod" && set[ev.Object] {
			out = append(out, EventView{
				Namespace: ev.Namespace, Reason: ev.Reason, Message: ev.Message,
				Kind: ev.Kind, Object: ev.Object, Count: int(ev.Count),
				LastTime: formatSince(ptrTime(ev.LastTime)),
			})
		}
	}
	return out
}

// ---- 阻塞面板（§4.5）----------------------------------------------------------

// BuildBlocked 汇集服务 / PodGroup 的阻塞结论 + 池级结论（规则 1/15，仅在无
// 其它结论时给），按 layer 排序（§4.5 顺序），limit 非法忽略（用默认 50）。
func BuildBlocked(g genet.Snapshot, ks k8s.ObserveSnapshot,
	taskByRelease func(ctx context.Context, release string) (string, bool),
	limit int, now time.Time) BlockedResponse {
	resp := BlockedResponse{GeneratedAt: now.UTC(), Items: []BlockedItem{}}
	resp.Sources = Sources{Genet: genetSourceOf(g), K8s: k8sSourceOf(ks)}
	if limit <= 0 {
		limit = 50
	}

	svcs := BuildServices(g, ks, taskByRelease, now)
	pgs := BuildPodGroups(g, ks, now)

	for i := range svcs.Items {
		s := &svcs.Items[i]
		if s.Blocked == nil {
			continue
		}
		resp.Items = append(resp.Items, BlockedItem{
			Layer: s.Blocked.Layer, Kind: s.Blocked.Kind,
			Subject: s.Name, Namespace: s.Namespace, TaskID: s.TaskID,
			Blocked: *s.Blocked,
		})
	}
	for i := range pgs.Items {
		p := &pgs.Items[i]
		if p.Blocked == nil {
			continue
		}
		resp.Items = append(resp.Items, BlockedItem{
			Layer: p.Blocked.Layer, Kind: p.Blocked.Kind,
			Subject: p.Name, Namespace: p.Namespace,
			Blocked: *p.Blocked,
		})
	}

	// 池级结论（规则 1 genet_disabled / 规则 15 pool_empty）：仅在无其它结论时给，
	// 两者都适用时按表序 genet_disabled 胜出。
	if len(resp.Items) == 0 {
		if g.Genet.Available && g.Queue != nil && g.Queue.Enabled != nil && !*g.Queue.Enabled {
			resp.Items = append(resp.Items, BlockedItem{
				Layer: LayerGenetDisabled, Kind: KindVolcanoDisabled,
				Blocked: Blocked{
					Layer: LayerGenetDisabled, Kind: KindVolcanoDisabled,
					Reason: "queue.enabled=false", Source: EvGenetQueue,
					Hint:        "平台未启用 Volcano 队列调度（提示级）",
					Evidence:    []Evidence{{Source: EvGenetQueue, Text: "queue.enabled=false"}},
					Attribution: AttrNone,
				},
			})
		} else if ks.Available && len(ks.Nodes) == 0 {
			reason := "K8s 池节点数为 0（selector=" + ks.Selector + "，空 = 自动识别未找到带加速卡的节点）"
			resp.Items = append(resp.Items, BlockedItem{
				Layer: LayerGenetPool, Kind: KindPoolEmpty,
				Blocked: Blocked{
					Layer: LayerGenetPool, Kind: KindPoolEmpty,
					Reason: reason, Source: EvPodgroup,
					Hint:        "池内无可用节点（K8s 池节点为 0）",
					Evidence:    []Evidence{{Source: EvPodgroup, Text: reason}},
					Attribution: AttrNone,
				},
			})
		}
	}

	sort.SliceStable(resp.Items, func(i, j int) bool {
		return blockedLayerRank(resp.Items[i].Layer) < blockedLayerRank(resp.Items[j].Layer)
	})
	if len(resp.Items) > limit {
		resp.Items = resp.Items[:limit]
	}
	return resp
}

// ---- 小工具 -------------------------------------------------------------------

func queueFactsOf(g genet.Snapshot) QueueFacts {
	q := QueueFacts{}
	if g.Queue == nil {
		return q
	}
	q.Name = firstNonEmpty(g.Queue.QueueName, queueName(g.Queue.Queue))
	q.Present = g.Queue.Queue != nil
	if g.Queue.Queue != nil {
		q.State = g.Queue.Queue.State
	}
	return q
}

func queueName(q *genet.Queue) string {
	if q == nil {
		return ""
	}
	return q.Name
}

func queuePoolType(q *genet.Queue) string {
	if q == nil {
		return ""
	}
	return q.PoolType
}

func conditionViews(conds []k8s.ConditionInfo) []ConditionView {
	if len(conds) == 0 {
		return nil
	}
	out := make([]ConditionView, 0, len(conds))
	for i := range conds {
		out = append(out, ConditionView{
			Type: conds[i].Type, Status: conds[i].Status,
			Reason: conds[i].Reason, Message: conds[i].Message,
			LastTransitionTime: formatSince(conds[i].LastTransitionTime),
		})
	}
	return out
}

func ptrTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
