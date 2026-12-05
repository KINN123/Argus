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
	pods := listDeployPods(logsDir)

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
		writeJSON(w, http.StatusOK, deployLogsEmpty(taskID, attemptNo, logDir,
			s.deployLogsEmptyMessage(ctx, taskID, attemptNo, logsDir)))
		return
	}

	containerParam := strings.TrimSpace(q.Get("container"))
	stream := pickDeployLogStream(logsDir, podParam, containerParam)
	if stream == nil {
		if containerParam != "" && len(deployPodStreams(logsDir, podParam)) > 0 {
			fail(w, r, http.StatusNotFound, domain.CodeNotFound,
				"Pod "+podParam+" 没有这个容器的日志流", map[string]any{
					"reason": "container_not_found", "pod": podParam,
					"container":            containerParam,
					"available_containers": deployContainerNames(logsDir, podParam),
				}, false)
			return
		}
		writeJSON(w, http.StatusOK, deployLogsEmpty(taskID, attemptNo, logDir,
			"Pod "+podParam+" 的日志文件尚未落盘：采集器还没写出这个 Pod 的日志（logcollect 未运行、尚未解析到部署，或容器还没有输出）"))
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

	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":     taskID,
		"attempt_no":  attemptNo,
		"pods":        deployLogPods(pods, logsDir),
		"entries":     []map[string]any{{"pod": podParam, "container": stream.container, "offset": offset, "line_count": len(lines), "text": strings.Join(lines, "\n")}},
		"gaps":        []any{},
		"window":      window,
		"truncated":   truncated,
		"next_offset": next,
		"log_dir":     logDir,
	})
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
	if pods := listDeployPodsFromJSON(logsDir); len(pods) > 0 {
		return pods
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

// listDeployPodsFromJSON 读 collector 的 pods.json 拓扑快照（权威 Pod 清单）。
func listDeployPodsFromJSON(logsDir string) []string {
	raw, err := os.ReadFile(filepath.Join(logsDir, "pods.json"))
	if err != nil || len(raw) == 0 {
		return nil
	}
	var doc struct {
		Pods []struct {
			Name string `json:"name"`
		} `json:"pods"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := make([]string, 0, len(doc.Pods))
	for _, p := range doc.Pods {
		if p.Name != "" {
			out = append(out, p.Name)
		}
	}
	sort.Strings(out)
	return out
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
// ready/restarts 取 collector 的 pods.json 快照（有则准，无则零值）；
// containers 列出该 Pod 已有日志文件的容器流（name 为空串 = 默认容器），多容器 Pod 据此切页签。
func deployLogPods(pods []string, logsDir string) []map[string]any {
	facts := deployPodFacts(logsDir)
	out := make([]map[string]any, 0, len(pods))
	for _, p := range pods {
		size := int64(0)
		containers := []map[string]any{}
		for _, st := range deployPodStreams(logsDir, p) {
			csize := int64(0)
			for _, f := range st.files {
				if st, err := os.Stat(f); err == nil {
					csize += st.Size()
				}
			}
			size += csize
			containers = append(containers, map[string]any{"name": st.container, "size_bytes": csize})
		}
		fct := facts[p]
		out = append(out, map[string]any{
			"name": p, "ready": fct.ready, "restarts": fct.restarts,
			"size_bytes": size,
			"containers": containers,
		})
	}
	return out
}

// deployLogsEmptyMessage 区分三种"没有 Pod 日志"，说明断在哪一环：
//   - 采集器已解析部署（写出了 pods.json）但没匹配到 Pod：服务还没起来，或 label_selector 没命中；
//   - runner 的 deploy-state.json 已记录 Pod，但日志目录里还没有任何 <pod>.log：采集器没跟上
//     （未启用、刚启动、或还没解析到部署）；
//   - 连 Pod 快照都还没有：部署排队中，或 Pod 已回收。
func (s *Server) deployLogsEmptyMessage(ctx context.Context, taskID string, attemptNo int, logsDir string) string {
	if _, err := os.Stat(filepath.Join(logsDir, "pods.json")); err == nil {
		return "采集器已启动但还没有匹配到服务 Pod：服务尚未就绪，或 deploy-state.json 的 label_selector 没有命中任何 Pod"
	}
	if names := s.expectedDeployPods(ctx, taskID, attemptNo); len(names) > 0 {
		return fmt.Sprintf("部署已记录 %d 个 Pod（%s），但采集器还没有写出日志：logcollect 未运行、尚未解析到部署，或 Pod 日志尚未落盘",
			len(names), strings.Join(names, ", "))
	}
	return "当前没有 Deploy Pod（排队中或 Pod 已回收）"
}

// deployPodFacts 从 pods.json 读 name → {ready, restarts}（读不到时零值）。
func deployPodFacts(logsDir string) map[string]struct {
	ready    bool
	restarts int
} {
	out := map[string]struct {
		ready    bool
		restarts int
	}{}
	raw, err := os.ReadFile(filepath.Join(logsDir, "pods.json"))
	if err != nil || len(raw) == 0 {
		return out
	}
	var doc struct {
		Pods []struct {
			Name     string `json:"name"`
			Ready    bool   `json:"ready"`
			Restarts int    `json:"restarts"`
		} `json:"pods"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return out
	}
	for _, p := range doc.Pods {
		if p.Name != "" {
			out[p.Name] = struct {
				ready    bool
				restarts int
			}{ready: p.Ready, restarts: p.Restarts}
		}
	}
	return out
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
