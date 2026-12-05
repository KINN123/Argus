package logcollect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ucm-system/testplane/server/internal/artifactpath"
	"github.com/ucm-system/testplane/server/internal/ports"
)

// ---- deploy-state.json（runner 周期原子改写；只取发现需要的字段）----------------

type deployStateDoc struct {
	Namespace     string `json:"namespace"`
	ReleaseName   string `json:"release_name"`
	LabelSelector string `json:"label_selector"`
	Phase         string `json:"phase"`
}

func joinStateFile(logsDir string) string {
	// deploy-state.json 在 deploy runner 的输出目录（logs/ 的上一级）。
	return filepath.Join(filepath.Dir(logsDir), "deploy-state.json")
}

// joinLogsDir 是 deploy runner 的日志目录（execution.md §7.2：一 Pod 一文件，落在
// deploy runner 的产物目录 logs/ 下）。artifactName 非空 = 可读布局
// runners/<deploy_runner>/logs/；旧 Task / 旧 attempt 仍是 attempts/<n>/runners/<seq>/logs/。
// 判定口径与编排层 runnerDir、读取端 api.runnerDirForRun 完全一致——三处任何一处不同，
// 日志就会写到一个没人读的目录（0.9.0 现场即如此）。
func joinLogsDir(storageRoot, taskID string, attemptNo, deploySeq int, artifactName ...string) string {
	if attemptNo == 1 && len(artifactName) > 0 && artifactName[0] != "" {
		return filepath.Join(storageRoot, taskID, filepath.FromSlash(artifactpath.RunnerDir(artifactName[0])), "logs")
	}
	return filepath.Join(storageRoot, taskID, filepath.FromSlash(artifactpath.LegacyRunnerDir(attemptNo, deploySeq)), "logs")
}

func readJSONFile(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return err
	}
	return json.Unmarshal(raw, v)
}

// ---- Pod 匹配（label_selector 等值匹配，客户端过滤）----------------------------

// matchPods 按 selector 兜底链取第一个非空匹配集。两个 selector 都是 release 作用域，
// 不存在跨 release 误配；label_selector 需 chart 打标（Genet 原生 chart / mock-llm 均已打），
// instance 标签是 Helm 标准标签（任意 chart 都有）。
func matchPods(pods []ports.PodInfo, selectors []string) []ports.PodInfo {
	for _, sel := range selectors {
		pairs := parseSelector(sel)
		if len(pairs) == 0 {
			continue
		}
		var out []ports.PodInfo
		for _, p := range pods {
			if matches(p.Labels, pairs) {
				out = append(out, p)
			}
		}
		if len(out) > 0 {
			sortPods(out)
			return out
		}
	}
	return nil
}

// parseSelector 解析 "a=b,c=d" 等值选择器（Deploy Pod 的发现依据就这一种形态）。
func parseSelector(sel string) [][2]string {
	var out [][2]string
	for _, part := range strings.Split(sel, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" || v == "" {
			continue
		}
		out = append(out, [2]string{strings.TrimSpace(k), strings.TrimSpace(v)})
	}
	return out
}

func matches(labels map[string]string, pairs [][2]string) bool {
	if len(pairs) == 0 {
		return false
	}
	for _, kv := range pairs {
		if labels[kv[0]] != kv[1] {
			return false
		}
	}
	return true
}

func sortPods(pods []ports.PodInfo) {
	sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })
}

func findPod(pods []ports.PodInfo, name string) *ports.PodInfo {
	for i := range pods {
		if pods[i].Name == name {
			return &pods[i]
		}
	}
	return nil
}

func findContainer(pod *ports.PodInfo, container string) *ports.ContainerInfo {
	for i := range pod.Containers {
		c := &pod.Containers[i]
		// container=="" 表示默认容器：单容器 Pod 时等价于它的唯一容器。
		if c.Name == container || (container == "" && len(pod.Containers) == 1) {
			return c
		}
	}
	return nil
}

// containersOf 决定要跟的容器集合：单容器 Pod 用默认容器（文件名 <pod>.log），
// 多容器 Pod 逐容器跟（文件名 <pod>.<container>.log，§7.2）。
func containersOf(pod *ports.PodInfo) []string {
	if len(pod.Containers) <= 1 {
		return []string{""}
	}
	out := make([]string, 0, len(pod.Containers))
	for _, c := range pod.Containers {
		out = append(out, c.Name)
	}
	return out
}

// podRole 是展示性角色提示（与 runner 的约定一致：按名字猜，非权威）。
func podRole(name string) string {
	switch {
	case strings.Contains(name, "engine"):
		return "engine"
	case strings.Contains(name, "router"):
		return "router"
	default:
		return ""
	}
}

// ---- pods.json（§7.2：Pod 名、角色、节点、重启、就绪、每段区间）-----------------

type podsJSONDoc struct {
	GeneratedAt string `json:"generated_at"`
	Namespace   string `json:"namespace,omitempty"`
	Selector    string `json:"selector,omitempty"`
	// AccessError 是命名空间级的采集问题（例如没有读取 Pod 日志的权限）；正常时省略。
	AccessError string         `json:"access_error,omitempty"`
	Pods        []podJSONEntry `json:"pods"`
}

type podJSONEntry struct {
	Name       string          `json:"name"`
	Role       string          `json:"role,omitempty"`
	Node       string          `json:"node,omitempty"`
	Ready      bool            `json:"ready"`
	Restarts   int32           `json:"restarts"`
	Containers []containerJSON `json:"containers,omitempty"`
	Segments   []segmentInfo   `json:"segments"`
}

type containerJSON struct {
	Name     string `json:"name"`
	Restarts int32  `json:"restarts"`
	LastExit string `json:"last_exit,omitempty"`
	// LogError 是该容器日志流最近一次打开失败的错误原文（空 = 正常）；读取端据此解释
	// "日志文件尚未落盘"的原因。LogErrorSince 是该错误首次出现的时间。
	LogError      string `json:"log_error,omitempty"`
	LogErrorSince string `json:"log_error_since,omitempty"`
}

// writePodsJSON 每 30s（rediscover）与停采集时各写一份：temp + rename 原子落盘。
// 收尾快照传**最后一轮匹配集**（区间冻结在停采集时刻；bare Pod 会丢 containers 与
// 容器级 log_error——"任务结束后日志为什么没有"靠它回答）；只有从未发现过 Pod 时才是 nil，
// 此时仍把在跟的 Pod 记上（区间是仅存的事实）。
func (s *session) writePodsJSON(matched []ports.PodInfo) {
	s.mu.Lock()
	ns := s.ns
	selector := s.selector
	followers := make(map[string]*podFollower, len(s.followers))
	for k, f := range s.followers {
		followers[k] = f
	}
	s.mu.Unlock()

	doc := podsJSONDoc{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Namespace:   ns,
		Selector:    selector,
		AccessError: s.mgr.NamespaceError(ns),
		Pods:        []podJSONEntry{},
	}
	seen := map[string]bool{}
	addPod := func(p *ports.PodInfo) {
		if p == nil || seen[p.Name] {
			return
		}
		seen[p.Name] = true
		e := podJSONEntry{
			Name:  p.Name,
			Role:  podRole(p.Name),
			Node:  p.Node,
			Ready: p.Ready,
		}
		for _, c := range p.Containers {
			cj := containerJSON{Name: c.Name, Restarts: c.Restarts, LastExit: c.LastExit}
			// 单容器 Pod 的日志流不区分容器名（follower key 的 container 为空）。
			key := followerKey(p.Name, c.Name)
			if len(p.Containers) <= 1 {
				key = followerKey(p.Name, "")
			}
			if f := followers[key]; f != nil {
				cj.LogError, cj.LogErrorSince = f.StreamError()
			}
			e.Containers = append(e.Containers, cj)
			if c.Restarts > e.Restarts {
				e.Restarts = c.Restarts
			}
		}
		for k, f := range followers {
			podName, _ := splitFollowerKey(k)
			if podName != p.Name {
				continue
			}
			e.Segments = append(e.Segments, f.Segments()...)
		}
		doc.Pods = append(doc.Pods, e)
	}
	for i := range matched {
		addPod(&matched[i])
	}
	// 收尾快照（matched==nil）时把仍在跟、但已不在匹配集里的 Pod 也记上（区间是仅存的事实）。
	if matched == nil {
		for k := range followers {
			podName, _ := splitFollowerKey(k)
			if !seen[podName] {
				addPod(&ports.PodInfo{Name: podName, Namespace: ns})
			}
		}
	}

	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	writeFileAtomic(filepath.Join(s.logsDir, PodsJSONName), raw)
}

// writeFileAtomic temp + rename 原子写（与 orchestrator/osWriteFileAtomic 同式）。
func writeFileAtomic(path string, raw []byte) {
	_ = os.MkdirAll(filepath.Dir(path), 0o770)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}
