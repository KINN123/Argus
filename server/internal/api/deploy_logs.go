package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

// Deploy Pod 日志（07 §5.1 / §8.6 / D-59）：日志在 deploy runner 的产物目录
// runners/<deploy_runner>/logs/<pod>.log（按 Pod 一份、持续追加；旧 attempt 的 Task 仍是
// attempts/<n>/runners/<deploy_seq>/logs/），本端点是它的读取口。分页规则（openapi getTaskDeployLogs）：
//
//   - 排队期没有 Pod → 200 + pods:[] + entries:[] + message（不是 404）；message 说明是哪一种空
//     （服务还没产出 Pod / 已产出但采集器没跟上 / Pod 已回收）；外接模式（无部署）同理；
//   - ?pod= 缺省时按 Pod 数量决定：0 Pod → 200+message；1 Pod → 直读该 Pod；
//     ≥2 Pod → 409 CONFLICT detail.reason=pod_ambiguous + available_pods[]（不默默取第一个）；
//   - 给了 pod 但不在当前列表 → 404 NOT_FOUND detail.reason=pod_not_found；
//   - 多容器 Pod 每个容器一条日志流（<pod>.<container>.log），?container= 选流；缺省取第一条
//     （默认容器 <pod>.log 优先，其余按容器名排序）。给了 container 但该 Pod 没有这条流 →
//     404 NOT_FOUND detail.reason=container_not_found + available_containers[]；
//   - offset 是所选 (Pod, container) 全文窗口的行偏移；limit 默认 200、上限 2000；
//     tail_lines 只取末尾 N 行（tail 不可续页），与 offset 同时给出 → 400。
func (s *Server) handleTaskDeployLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	taskID, ok := safePathComponent(chi.URLParam(r, "task_id"))
	if !ok {
		fail(w, r, http.StatusBadRequest, domain.CodeValidationError, "非法 task id", nil, false)
		return
	}
	task, err := s.st.Tasks.Get(ctx, nil, taskID)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	attemptNo, err := strconv.Atoi(r.URL.Query().Get("attempt"))
	if err != nil || attemptNo < 1 {
		attemptNo = task.CurrentAttempt
		if attemptNo < 1 {
			attemptNo = 1
		}
	}

	// 定位 service-deploy 执行记录（该 attempt 内 role=deploy 的那一行）。
	runs, err := s.st.RunnerRuns.ListByAttempt(ctx, nil, taskID, attemptNo)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	var deployRow *store.RunnerRun
	for i := range runs {
		if runs[i].Role == domain.RoleDeploy {
			deployRow = &runs[i]
			break
		}
	}
	// 外接模式（无部署）：200 + 空列表 + message（不是 404，openapi 明确）。
	if deployRow == nil {
		writeJSON(w, http.StatusOK, deployLogsEmpty(taskID, attemptNo, "",
			"该 Task 是外接模式（无部署），没有 Deploy Pod 日志"))
		return
	}

	logsDir := filepath.Join(s.runnerDirForRun(deployRow), "logs")
	logDir := s.runnerDirRef(deployRow) + "/logs"
	snap := readDeployPodsSnapshot(logsDir)
	pods := listDeployPodsWith(logsDir, snap)

	q := r.URL.Query()
	offset, err := strconv.Atoi(q.Get("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}
	limit := atoiDefault(q.Get("limit"), 200)
	if limit <= 0 {
		limit = 200
	}
	if limit > 2000 {
		limit = 2000
	}
	tailLines := atoiDefault(q.Get("tail_lines"), 0)
	if tailLines < 0 {
		tailLines = 0
	}
	if tailLines > 5000 {
		tailLines = 5000
	}
	if tailLines > 0 && q.Get("offset") != "" {
		fail(w, r, http.StatusBadRequest, domain.CodeValidationError,
			"offset 与 tail_lines 不可同时给出（两个窗口的行号基准不同）", nil, false)
		return
	}

	podParam := q.Get("pod")
	if podParam != "" && !podInList(pods, podParam) {
		// 日志目录里还没有这个 Pod：它可能已经出现在 runner 写的 Pod 快照里（/deploy 据此渲染页签），
		// 只是采集器还没写出日志——放行，下面按"尚未落盘"说明，而不是报"Pod 不存在"。
		if !podInList(s.expectedDeployPods(ctx, taskID, attemptNo), podParam) {
			fail(w, r, http.StatusNotFound, domain.CodeNotFound,
				"指定的 Pod 不在该部署的 Pod 列表里", map[string]any{
					"reason": "pod_not_found", "pod": podParam, "available_pods": pods,
				}, false)
			return
		}
	}
	if podParam == "" && len(pods) >= 2 {
		// ≥2 Pod 且未指定 pod：端点不会替你挑一个（openapi 409 语义）。
		fail(w, r, http.StatusConflict, domain.CodeConflict,
			"该部署有多个 Pod，请用 ?pod= 指定要读哪个",
			map[string]any{"reason": "pod_ambiguous", "available_pods": pods}, false)
		return
	}
	if podParam == "" && len(pods) == 1 {
		podParam = pods[0]
	}
	if podParam == "" {
		// 0 Pod：说明是哪一种"没有日志"，运维不必再猜断在哪一环。
		writeJSON(w, http.StatusOK, s.deployLogsWithoutEntries(taskID, attemptNo, logDir, logsDir, nil, snap,
			s.deployLogsEmptyMessage(ctx, taskID, attemptNo, logsDir, snap)))
		return
	}

	containerParam := strings.TrimSpace(q.Get("container"))
	stream := pickDeployLogStream(logsDir, podParam, containerParam)
	if stream == nil {
		// 该 Pod 还没有任何日志流：已知流以落盘文件为准，否则以采集器快照里的容器清单为准。
		known := deployContainerNames(logsDir, podParam)
		if len(known) == 0 {
			known = snap.containerNames(podParam)
		}
		if containerParam != "" && len(known) > 0 && !podInList(known, containerParam) {
			fail(w, r, http.StatusNotFound, domain.CodeNotFound,
				"Pod "+podParam+" 没有这个容器的日志流", map[string]any{
					"reason": "container_not_found", "pod": podParam,
					"container":            containerParam,
					"available_containers": known,
				}, false)
			return
		}
		// 日志文件还没落盘：原因以采集器快照为准（没有权限 / 开流失败 / 采集已结束），不再一律
		// 归为"还没写出"。响应带上采集器已发现的容器拓扑，前端据此拼文件名、给容器页签。
		writeJSON(w, http.StatusOK, s.deployLogsWithoutEntries(taskID, attemptNo, logDir, logsDir, pods, snap,
			s.deployNotCollectedMessage(podParam, "Pod "+podParam+" 的日志文件尚未落盘", snap, domain.TaskStatus(task.Status).IsTerminal())))
		return
	}
	files := stream.files

	var lines []string
	if tailLines > 0 {
		lines = tailLinesOf(files, tailLines)
	} else {
		lines = linesFromOffset(files, offset, limit)
	}
	truncated := false
	next := 0
	if tailLines == 0 {
		total := countLines(files)
		next = offset + len(lines)
		truncated = next < total
		if !truncated {
			next = 0
		}
	}
	window := "full"
	if tailLines > 0 {
		window = "tail"
	}

	out := map[string]any{
		"task_id":     taskID,
		"attempt_no":  attemptNo,
		"pods":        deployLogPods(pods, logsDir),
		"entries":     []map[string]any{{"pod": podParam, "container": stream.container, "offset": offset, "line_count": len(lines), "text": strings.Join(lines, "\n")}},
		"gaps":        []any{},
		"window":      window,
		"truncated":   truncated,
		"next_offset": next,
		"log_dir":     logDir,
	}
	// 命名空间级的采集错误（权限等）对所有 Pod 生效：别的容器有日志时也带出来。
	if accessErr := snap.accessError(); accessErr != "" {
		out["collector_error"] = accessErr
	}
	// 文件存在但**只有标记行**（采集窗口里没采到任何真实日志，如整段无权限、容器没输出）：
	// 正文解释不了"为什么没有内容"，message 给出真实原因——现场恰恰是任务结束后来看。
	if window == "full" && offset == 0 && onlyMarkerLines(lines) {
		lead := "Pod " + podParam + " 的日志只有采集标记、没有可读内容"
		if msg := s.deployNotCollectedMessage(podParam, lead, snap, domain.TaskStatus(task.Status).IsTerminal()); msg != "" {
			out["message"] = msg
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// onlyMarkerLines 报告这些行是不是**只有**采集器标记行（`--- [ … ] ---`）与空行——
// 有它们在说明文件存在、采集跑过，但没有任何真实日志内容。
func onlyMarkerLines(lines []string) bool {
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, "--- [") || !strings.HasSuffix(t, "] ---") {
			return false
		}
	}
	return true
}

// deployLogsEmpty 是"没有日志可读"的 200 响应（排队期 / 外接模式 / 尚未落盘 / Pod 已回收）。
// logDir 是日志目录相对 Task 目录的引用（外接模式为空，省略）。
func deployLogsEmpty(taskID string, attemptNo int, logDir, message string) map[string]any {
	out := map[string]any{
		"task_id":     taskID,
		"attempt_no":  attemptNo,
		"pods":        []any{},
		"entries":     []any{},
		"gaps":        []any{},
		"window":      "full",
		"truncated":   false,
		"next_offset": 0,
		"message":     message,
	}
	if logDir != "" {
		out["log_dir"] = logDir
	}
	return out
}

// deployLogsWithoutEntries 在 deployLogsEmpty 之上补上采集器快照里的诊断信息：
//   - pods 非空时给出各 Pod 的容器拓扑（有快照的容器即使还没有日志文件也列出，size_bytes=0），
//     前端据此拼文件名、给容器页签，不必按 Pod 角色猜容器名；
//   - collector_error 原样带出采集器记录的命名空间级错误（没有权限等）。
//
// snap 为 nil（采集器没写过快照）时与 deployLogsEmpty 相同。
func (s *Server) deployLogsWithoutEntries(taskID string, attemptNo int, logDir, logsDir string, pods []string,
	snap *deployPodsSnapshot, message string) map[string]any {

	out := deployLogsEmpty(taskID, attemptNo, logDir, message)
	if snap == nil {
		return out
	}
	if len(pods) > 0 {
		out["pods"] = deployLogPods(pods, logsDir)
	}
	if accessErr := snap.accessError(); accessErr != "" {
		out["collector_error"] = accessErr
	}
	return out
}

// expectedDeployPods 是归档的 deploy-state.json 里记录的 Pod 名（runner 写的权威拓扑，
// 与 /deploy 的 pods[] 同源）：采集器还没跟上时，用它判断一个 Pod 是否属于该部署。
func (s *Server) expectedDeployPods(ctx context.Context, taskID string, attemptNo int) []string {
	pods, _, _ := readDeployStatePods(s.cfg.StorageRoot, taskID, s.deployStateCandidates(ctx, taskID, attemptNo))
	names := []string{}
	for _, p := range pods {
		if m, ok := p.(map[string]any); ok {
			if n, _ := m["name"].(string); n != "" {
				names = append(names, n)
			}
		}
	}
	return names
}

// deployPodsReserved 是平台/runner 自身占用的日志文件名（不是 Pod 日志）：
// runner 的 logs/deploy.log 与平台采集的 logs/stdout.log 曾被误判成 Pod（issue #190）。
var deployPodsReserved = map[string]bool{"deploy": true, "stdout": true, "stderr": true}

// listDeployPods 列出该部署已有 Pod 日志的 Pod 名。
//
// 权威来源是 collector 写的 pods.json（logcollect，§7.2）；没有 pods.json 时退回文件名
// 归并（历史目录 / collector 未启用），并排除平台保留名 deploy/stdout/stderr。
// Pod 名是 DNS-1123（不含点），所以 `<pod>.<container>.log` 去掉容器段即可归并。
func listDeployPods(logsDir string) []string {
	return listDeployPodsWith(logsDir, readDeployPodsSnapshot(logsDir))
}

func listDeployPodsWith(logsDir string, snap *deployPodsSnapshot) []string {
	if names := snap.podNames(); len(names) > 0 {
		return names
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".log")
		// 滚档段（<pod>.N.log / <pod>.<container>.N.log）归并回 pod 名。
		if i := strings.LastIndexByte(name, '.'); i > 0 && isSegmentSuffix(name[i+1:]) {
			name = name[:i]
		}
		// 多容器文件（<pod>.<container>.log）：Pod 名不含点，去掉容器段。
		if i := strings.LastIndexByte(name, '.'); i > 0 {
			name = name[:i]
		}
		if deployPodsReserved[name] {
			continue
		}
		seen[name] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- 采集器快照 pods.json（logcollect，execution §7.2）--------------------------------
//
// 读取端只取诊断与拓扑需要的字段。采集器在开流失败时把错误写进快照：
//   - access_error：命名空间级问题（argusd 的 ServiceAccount 没有 pods/log get 权限）；
//   - containers[].log_error / log_error_since：该容器的日志流打不开，以及从何时起。
// 没有这两项 = 采集器没有在失败（文件没落盘只可能是还没解析到部署 / 容器还没输出）。

type deployPodsSnapshot struct {
	namespace string
	accessErr string
	pods      map[string]*deployPodSnap
}

type deployPodSnap struct {
	name       string
	ready      bool
	restarts   int
	containers []deployContainerSnap
}

type deployContainerSnap struct {
	name          string // 采集器看到的容器名（单容器 Pod 的日志流对应默认容器 ""）
	logError      string
	logErrorSince string
}

func (s *deployPodsSnapshot) podNames() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.pods))
	for name := range s.pods {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (s *deployPodsSnapshot) accessError() string {
	if s == nil {
		return ""
	}
	return s.accessErr
}

// containerNames 是该 Pod 日志流的容器名清单（与落盘文件的约定一致）：单容器 Pod 只有
// 默认容器 ""（文件 <pod>.log），多容器 Pod 逐容器具名（<pod>.<container>.log）。
// 快照里没有这个 Pod 时返回 nil。
func (s *deployPodsSnapshot) containerNames(pod string) []string {
	p := s.pod(pod)
	if p == nil {
		return nil
	}
	if len(p.containers) <= 1 {
		return []string{""}
	}
	out := make([]string, 0, len(p.containers))
	for _, c := range p.containers {
		out = append(out, c.name)
	}
	return out
}

func (s *deployPodsSnapshot) pod(pod string) *deployPodSnap {
	if s == nil {
		return nil
	}
	return s.pods[pod]
}

// container 取该 Pod 上对应日志流的容器诊断；streamName 为空 = 默认容器。
func (p *deployPodSnap) container(streamName string) *deployContainerSnap {
	if p == nil {
		return nil
	}
	if len(p.containers) == 1 {
		if streamName == "" || streamName == p.containers[0].name {
			return &p.containers[0]
		}
		return nil
	}
	for i := range p.containers {
		if p.containers[i].name == streamName {
			return &p.containers[i]
		}
	}
	return nil
}

// readDeployPodsSnapshot 读采集器的 pods.json；没写过 / 解析失败返回 nil。
func readDeployPodsSnapshot(logsDir string) *deployPodsSnapshot {
	raw, err := os.ReadFile(filepath.Join(logsDir, "pods.json"))
	if err != nil || len(raw) == 0 {
		return nil
	}
	var doc struct {
		Namespace   string `json:"namespace"`
		AccessError string `json:"access_error"`
		Pods        []struct {
			Name       string `json:"name"`
			Ready      bool   `json:"ready"`
			Restarts   int    `json:"restarts"`
			Containers []struct {
				Name          string `json:"name"`
				LogError      string `json:"log_error"`
				LogErrorSince string `json:"log_error_since"`
			} `json:"containers"`
		} `json:"pods"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	snap := &deployPodsSnapshot{namespace: doc.Namespace, accessErr: doc.AccessError, pods: map[string]*deployPodSnap{}}
	for _, p := range doc.Pods {
		if p.Name == "" {
			continue
		}
		e := &deployPodSnap{name: p.Name, ready: p.Ready, restarts: p.Restarts}
		for _, c := range p.Containers {
			e.containers = append(e.containers, deployContainerSnap{name: c.Name, logError: c.LogError, logErrorSince: c.LogErrorSince})
		}
		snap.pods[p.Name] = e
	}
	return snap
}

// isSegmentSuffix 报告是不是滚档的数字段（"1"、"2"…）。
func isSegmentSuffix(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// podInList 报告 pod 是否在当前 Pod 列表里。
func podInList(pods []string, pod string) bool {
	for _, p := range pods {
		if p == pod {
			return true
		}
	}
	return false
}

// deployLogStream 是一个 (Pod, container) 的日志流。container 为空 = 默认容器
// （单容器 Pod 落盘为 <pod>.log；entries[].container 对它同样用空串）。
type deployLogStream struct {
	container string
	files     []string // 时间正序：滚段降序在前、活动段最后
}

// deployPodStreams 列出该 Pod 在日志目录里已有的日志流（默认容器在前，其余按容器名排序）。
//
// 文件命名与采集器（logcollect.follower）互为约定：
//   - 默认容器：<pod>.log，滚段 <pod>.N.log（N 越大越老）；
//   - 多容器 Pod：<pod>.<container>.log，滚段 <pod>.<container>.N.log。
//
// Pod 名是 DNS-1123（不含点），所以"去掉 .log、去掉数字滚段位之后，紧跟 Pod 名的第一个点"
// 之后就是容器名。
func deployPodStreams(logsDir, pod string) []deployLogStream {
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return nil
	}
	rolled := map[string][]int{} // container → 已存在的滚段编号
	live := map[string]bool{}    // 有活动段的 container
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".log")
		if i := strings.LastIndexByte(name, '.'); i > 0 && isSegmentSuffix(name[i+1:]) {
			if container, ok := deployStreamContainer(pod, name[:i]); ok {
				if n, _ := strconv.Atoi(name[i+1:]); n >= 1 && n <= 99 {
					rolled[container] = append(rolled[container], n)
				}
			}
			continue
		}
		if container, ok := deployStreamContainer(pod, name); ok {
			live[container] = true
		}
	}
	names := make([]string, 0, len(rolled)+len(live))
	for container := range live {
		names = append(names, container)
	}
	for container := range rolled {
		if !live[container] {
			names = append(names, container)
		}
	}
	sort.Strings(names)
	streams := make([]deployLogStream, 0, len(names))
	for _, container := range names {
		stream := deployLogStream{container: container}
		base := pod
		if container != "" {
			base = pod + "." + container
		}
		nums := append([]int(nil), rolled[container]...)
		sort.Sort(sort.Reverse(sort.IntSlice(nums)))
		for _, n := range nums {
			stream.files = append(stream.files, filepath.Join(logsDir, base+"."+strconv.Itoa(n)+".log"))
		}
		if live[container] {
			stream.files = append(stream.files, filepath.Join(logsDir, base+".log"))
		}
		if len(stream.files) > 0 {
			streams = append(streams, stream)
		}
	}
	return streams
}

// deployStreamContainer 报告日志文件名（不含 .log 与滚段位）属于该 Pod 的哪个容器；
// ok=false 表示不是这个 Pod 的文件。
func deployStreamContainer(pod, name string) (string, bool) {
	if name == pod {
		return "", true
	}
	if container, ok := strings.CutPrefix(name, pod+"."); ok && container != "" && !strings.Contains(container, ".") {
		return container, true
	}
	return "", false
}

// pickDeployLogStream 选出要读的流：container 为空取第一条（默认容器优先）；否则精确匹配，
// 该 Pod 没有这条流时返回 nil。
func pickDeployLogStream(logsDir, pod, container string) *deployLogStream {
	streams := deployPodStreams(logsDir, pod)
	if container == "" {
		if len(streams) > 0 {
			return &streams[0]
		}
		return nil
	}
	for i := range streams {
		if streams[i].container == container {
			return &streams[i]
		}
	}
	return nil
}

// deployContainerNames 列出该 Pod 已有日志流的容器名（空串 = 默认容器）。
func deployContainerNames(logsDir, pod string) []string {
	streams := deployPodStreams(logsDir, pod)
	out := make([]string, 0, len(streams))
	for i := range streams {
		out = append(out, streams[i].container)
	}
	return out
}

// deployPodLogSegments 返回该 Pod 默认容器的日志分段文件（当前段在前：*.N.log 降序 + <pod>.log）。
func deployPodLogSegments(logsDir, pod string) []string {
	for _, st := range deployPodStreams(logsDir, pod) {
		if st.container == "" {
			return st.files
		}
	}
	return nil
}

// deployLogPods 投影 Pod 页签数据（openapi DeployLogPod）。
// ready/restarts 取 collector 的 pods.json 快照（有则准，无则零值）。
// containers 是该 Pod 的容器日志流：有落盘文件的在前（size_bytes 为落盘字节数，默认容器在前、
// 其余按名称排序）；采集器已发现但还没落盘的容器也列出（size_bytes=0，可带 log_error）——
// 前端据此给出容器页签与文件名，不按 Pod 角色猜容器名（曾把单容器 Pod 显示成不存在的
// `<pod>.main.log`）。
func deployLogPods(pods []string, logsDir string) []map[string]any {
	facts := deployPodFacts(logsDir)
	type containerView struct {
		name          string
		size          int64
		logError      string
		logErrorSince string
	}
	out := make([]map[string]any, 0, len(pods))
	for _, p := range pods {
		fct := facts[p]
		var views []containerView
		size := int64(0)
		for _, st := range deployPodStreams(logsDir, p) {
			csize := int64(0)
			for _, f := range st.files {
				if fi, err := os.Stat(f); err == nil {
					csize += fi.Size()
				}
			}
			size += csize
			v := containerView{name: st.container, size: csize}
			if cs := fct.container(st.container); cs != nil {
				v.logError, v.logErrorSince = cs.logError, cs.logErrorSince
			}
			views = append(views, v)
		}
		streamed := map[string]bool{}
		for _, v := range views {
			streamed[v.name] = true
		}
		for _, cs := range fct.unstreamedContainers(streamed) {
			views = append(views, containerView{name: cs.name, logError: cs.logError, logErrorSince: cs.logErrorSince})
		}
		sort.SliceStable(views, func(i, j int) bool {
			if (views[i].name == "") != (views[j].name == "") {
				return views[i].name == ""
			}
			return views[i].name < views[j].name
		})
		containers := make([]map[string]any, 0, len(views))
		for _, v := range views {
			c := map[string]any{"name": v.name, "size_bytes": v.size}
			if v.logError != "" {
				c["log_error"] = v.logError
				if v.logErrorSince != "" {
					c["log_error_since"] = v.logErrorSince
				}
			}
			containers = append(containers, c)
		}
		var ready bool
		var restarts int
		if fct != nil {
			ready, restarts = fct.ready, fct.restarts
		}
		out = append(out, map[string]any{
			"name": p, "ready": ready, "restarts": restarts,
			"size_bytes": size,
			"containers": containers,
		})
	}
	return out
}

// unstreamedContainers 是快照里有、但 streamed（已有落盘文件的日志流）里还没有的容器，
// name 已换成日志流的容器名（单容器 Pod = 默认容器 ""）。
func (p *deployPodSnap) unstreamedContainers(streamed map[string]bool) []deployContainerSnap {
	if p == nil {
		return nil
	}
	var out []deployContainerSnap
	for _, c := range p.containers {
		name := c.name
		if len(p.containers) == 1 {
			name = ""
		}
		if !streamed[name] {
			out = append(out, deployContainerSnap{name: name, logError: c.logError, logErrorSince: c.logErrorSince})
		}
	}
	return out
}

// streamErrors 是该 Pod 各容器日志流的打开失败（去重），格式"自 <时间> 起：<错误>"。
func (p *deployPodSnap) streamErrors() []string {
	if p == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range p.containers {
		if c.logError == "" || seen[c.logError] {
			continue
		}
		seen[c.logError] = true
		if c.logErrorSince != "" {
			out = append(out, "自 "+c.logErrorSince+" 起："+c.logError)
		} else {
			out = append(out, c.logError)
		}
	}
	return out
}

// podLogAccessRemedy 是"没有 pods/log get 权限"的修复指引（服务 Pod 在 Genet 的命名空间，
// chart 的命名空间级 Role 管不到，必须是集群级授权）。
const podLogAccessRemedy = "请给 argusd 的 ServiceAccount 授予该命名空间 pods/log 的 get 权限" +
	"（Helm chart：保持 rbac.clusterRead 开启并升级 chart，<release>-view ClusterRole 已包含；也可自行绑定 Role / ClusterRole），" +
	"授权后运行中的任务会自动开始采集"

// collectorDisabled：argusd 没有配置存储根时编排层不构造采集器（orchestrator.New），不会有人写 Pod 日志。
func (s *Server) collectorDisabled() bool { return s.cfg == nil || s.cfg.StorageRoot == "" }

// deployNotCollectedMessage 解释"Pod 已知但拿不到日志内容"（lead 区分"文件还没落盘"与
// "文件只有采集标记"两种形态），原因以采集器快照为准：
//   - 采集器未启用（没配存储根）；
//   - 命名空间级没有读取 Pod 日志的权限（access_error；它同时会让每个容器的开流失败，
//     所以排在容器错误之前——权限是可修复的原因，容器的 forbidden 只是它的表现）；
//   - 该 Pod 的日志流打不开（快照记了每个容器的 log_error）；
//   - Task 已结束、采集已停止：这段日志无法补采；
//   - 其余：采集器还没跟上，落盘后自动显示。
func (s *Server) deployNotCollectedMessage(pod, lead string, snap *deployPodsSnapshot, taskEnded bool) string {
	if s.collectorDisabled() {
		return lead + "：部署 Pod 日志采集器未启用（argusd 没有配置存储根 storage_root），服务 Pod 日志不会被采集"
	}
	if accessErr := snap.accessError(); accessErr != "" {
		ns := snap.namespace
		if ns == "" {
			ns = "服务所在"
		}
		msg := lead + "：采集器没有读取 " + ns + " 命名空间 Pod 日志的权限（pods/log get；" + accessErr + "）"
		// 快照里各容器的开流失败是 Kubernetes 的原话（带 ServiceAccount 与资源名），管理员照着就能改 RBAC。
		if errs := snap.pod(pod).streamErrors(); len(errs) > 0 {
			msg += "。Kubernetes 返回：" + strings.Join(errs, "；")
		}
		return msg + "。" + podLogAccessRemedy + "；已结束任务的这段日志无法补采"
	}
	if errs := snap.pod(pod).streamErrors(); len(errs) > 0 {
		return lead + "：采集器打不开它的日志流（" + strings.Join(errs, "；") + "）"
	}
	if taskEnded {
		return lead + "：Task 已结束、采集已停止，这个 Pod 运行期间采集器没有写出它的日志" +
			"（采集器未运行、尚未解析到部署，或容器没有输出），这段日志无法补采"
	}
	return lead + "：采集器还没写出这个 Pod 的日志（尚未解析到部署，或容器还没有输出），落盘后自动显示"
}

// deployLogsEmptyMessage 区分三种"没有 Pod 日志"，说明断在哪一环：
//   - 采集器已解析部署（写出了 pods.json）但没匹配到 Pod：服务还没起来，或 label_selector 没命中；
//   - runner 的 deploy-state.json 已记录 Pod，但日志目录里还没有任何 <pod>.log：采集器没跟上
//     （未启用、刚启动、或还没解析到部署）；
//   - 连 Pod 快照都还没有：部署排队中，或 Pod 已回收。
func (s *Server) deployLogsEmptyMessage(ctx context.Context, taskID string, attemptNo int, logsDir string,
	snap *deployPodsSnapshot) string {

	if s.collectorDisabled() {
		return "部署 Pod 日志采集器未启用（argusd 没有配置存储根 storage_root），服务 Pod 日志不会被采集"
	}
	if snap != nil {
		msg := "采集器已启动但还没有匹配到服务 Pod：服务尚未就绪，或 deploy-state.json 的 label_selector 没有命中任何 Pod"
		if accessErr := snap.accessError(); accessErr != "" {
			msg += "。另外采集器没有读取 Pod 所在命名空间日志的权限，匹配到 Pod 后也读不到日志——" + accessErr + "。" + podLogAccessRemedy
		}
		return msg
	}
	if names := s.expectedDeployPods(ctx, taskID, attemptNo); len(names) > 0 {
		return fmt.Sprintf("部署已记录 %d 个 Pod（%s），但采集器还没有写出日志：logcollect 未运行、尚未解析到部署，或 Pod 日志尚未落盘",
			len(names), strings.Join(names, ", "))
	}
	return "当前没有 Deploy Pod（排队中或 Pod 已回收）"
}

// deployPodFacts 读 pods.json 的 name → {ready, restarts, containers}（读不到时空表）。
func deployPodFacts(logsDir string) map[string]*deployPodSnap {
	if snap := readDeployPodsSnapshot(logsDir); snap != nil {
		return snap.pods
	}
	return map[string]*deployPodSnap{}
}

// linesFromOffset 从分段拼接流读 offset 起的 limit 行。
func linesFromOffset(files []string, offset, limit int) []string {
	lines := readAllLines(files)
	if offset >= len(lines) {
		return []string{}
	}
	end := offset + limit
	if end > len(lines) {
		end = len(lines)
	}
	return lines[offset:end]
}

// tailLinesOf 取末尾 N 行。
func tailLinesOf(files []string, n int) []string {
	lines := readAllLines(files)
	if n >= len(lines) {
		return lines
	}
	return lines[len(lines)-n:]
}

// countLines 统计分段拼接流的总行数。
func countLines(files []string) int { return len(readAllLines(files)) }

// readAllLines 把分段文件按顺序拼成行数组（部署日志按行分页，行号坐标系就是它）。
func readAllLines(files []string) []string {
	var out []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line == "" && len(out) > 0 && out[len(out)-1] == "" {
				continue
			}
			out = append(out, line)
		}
	}
	return out
}

var _ = json.Marshal
