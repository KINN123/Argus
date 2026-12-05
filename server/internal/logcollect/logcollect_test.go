package logcollect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/artifactpath"
	"github.com/ucm-system/testplane/server/internal/ports"
)

// fakeSource 是可编程的 PodLogSource：Pod 集合可变，每个 (pod,container) 有固定台词，
// 流写完台词后挂住（follow 语义），Close（ctx 取消）才结束。
type fakeSource struct {
	mu   sync.Mutex
	pods []ports.PodInfo
	logs map[string][]string // pod\x00container → 当前容器实例台词（无时间戳前缀，写出时补）
	prev map[string][]string // pod\x00container → previous 容器实例台词（Previous 流返回）
	seq  int64               // 台词时间戳递增基准

	opens int // StreamLogs 次数（诊断用）
}

func (f *fakeSource) setPods(pods []ports.PodInfo) {
	f.mu.Lock()
	f.pods = pods
	f.mu.Unlock()
}

func (f *fakeSource) setLines(pod, container string, lines []string) {
	f.mu.Lock()
	f.logs[pod+"\x00"+container] = lines
	f.mu.Unlock()
}

func (f *fakeSource) setPrevious(pod, container string, lines []string) {
	f.mu.Lock()
	f.prev[pod+"\x00"+container] = lines
	f.mu.Unlock()
}

func (f *fakeSource) ListPods(ctx context.Context, namespace string) ([]ports.PodInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ports.PodInfo, len(f.pods))
	for i := range f.pods {
		out[i] = f.pods[i]
	}
	return out, nil
}

func (f *fakeSource) StreamLogs(ctx context.Context, namespace, pod, container string, opts ports.LogStreamOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	f.opens++
	var lines []string
	if opts.Previous {
		lines = append([]string(nil), f.prev[pod+"\x00"+container]...)
	} else {
		lines = append([]string(nil), f.logs[pod+"\x00"+container]...)
	}
	f.mu.Unlock()
	pr, pw := io.Pipe()
	go func() {
		// Previous 流 = 非 follow：写完即 EOF（对齐真实 k8s GetLogs 行为）。
		if opts.Previous {
			for i, l := range lines {
				ts := time.Now().UTC().Add(time.Duration(f.seq+int64(i)) * time.Millisecond).Format(time.RFC3339Nano)
				if _, err := pw.Write([]byte(ts + " " + l + "\n")); err != nil {
					break
				}
			}
			pw.Close()
			return
		}
		for i, l := range lines {
			ts := time.Now().UTC().Add(time.Duration(f.seq+int64(i)) * time.Millisecond).Format(time.RFC3339Nano)
			if _, err := pw.Write([]byte(ts + " " + l + "\n")); err != nil {
				pw.Close()
				return
			}
			// 写完台词挂住模拟 follow；ctx 取消（follower 重开/停止）时结束。
			select {
			case <-ctx.Done():
				pw.Close()
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
		<-ctx.Done()
		pw.Close()
	}()
	return pr, nil
}

func newFakeSource() *fakeSource {
	return &fakeSource{logs: map[string][]string{}, prev: map[string][]string{}}
}

func newTestManager(t *testing.T, src ports.PodLogSource, segmentBytes ...int64) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	maxBytes := int64(256)
	if len(segmentBytes) > 0 && segmentBytes[0] > 0 {
		maxBytes = segmentBytes[0]
	}
	m := New(Options{
		Source:             src,
		StorageRoot:        root,
		SegmentMaxBytes:    maxBytes,
		StatePollInterval:  5 * time.Millisecond,
		RediscoverInterval: 30 * time.Millisecond,
		StreamRetryWait:    5 * time.Millisecond,
		Logf:               t.Logf,
	})
	t.Cleanup(func() {
		m.StopAll("test end")
		m.Wait()
	})
	return m, root
}

// seedDeployState 写 runner 产出的 deploy-state.json（collector 的解析入口，旧布局目录）。
func seedDeployState(t *testing.T, root, taskID string, attemptNo, deploySeq int, doc deployStateDoc) {
	t.Helper()
	dir := filepath.Join(root, taskID, "attempts", strconv.Itoa(attemptNo), "runners", strconv.Itoa(deploySeq))
	seedDeployStateIn(t, dir, doc)
}

// seedDeployStateIn 在指定的 runner 输出目录写 deploy-state.json（可读布局用例直接给目录）。
func seedDeployStateIn(t *testing.T, runnerDir string, doc deployStateDoc) {
	t.Helper()
	if err := os.MkdirAll(runnerDir, 0o770); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(filepath.Join(runnerDir, "deploy-state.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func logsDirOf(root, taskID string, attemptNo, deploySeq int) string {
	return joinLogsDir(root, taskID, attemptNo, deploySeq)
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	waitForDump(t, timeout, what, "", cond)
}

// waitForDump 超时时把指定文件内容打进失败信息（调试用；dumpPath 为空则只报超时）。
func waitForDump(t *testing.T, timeout time.Duration, what, dumpPath string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	if dumpPath != "" {
		raw, _ := os.ReadFile(dumpPath)
		t.Fatalf("timeout waiting for %s; file %s content:\n%s\ndir entries: %v", what, dumpPath, raw, dirList(filepath.Dir(dumpPath)))
	}
	t.Fatalf("timeout waiting for %s", what)
}

func dirList(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{"(no dir: " + err.Error() + ")"}
	}
	out := []string{}
	for _, e := range entries {
		info, _ := e.Info()
		out = append(out, fmt.Sprintf("%s (%dB)", e.Name(), info.Size()))
	}
	return out
}

// fileContains 非致命地判断文件是否包含子串（waitFor 条件用；文件未出现返回 false）。
// fileExists 报告文件是否已存在。
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func fileContains(path, sub string) bool {
	raw, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(raw), sub)
}

func readLogFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func TestFollowDiscoveryAndPodsJSON(t *testing.T) {
	src := newFakeSource()
	src.setLines("arg-x-mock-llm-aaa", "", []string{"line-1", "line-2"})
	src.setPods([]ports.PodInfo{{
		Name: "arg-x-mock-llm-aaa", Namespace: "argus-svc", Phase: "Running", Node: "node-1", Ready: true,
		Labels:     map[string]string{"helm-release-name": "arg-x"},
		Containers: []ports.ContainerInfo{{Name: "mock-llm", Restarts: 0}},
	}})
	m, root := newTestManager(t, src)
	seedDeployState(t, root, "t-1", 1, 1, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-x", LabelSelector: "helm-release-name=arg-x", Phase: "ready",
	})
	m.Ensure("t-1", 1, 1)

	live := filepath.Join(logsDirOf(root, "t-1", 1, 1), "arg-x-mock-llm-aaa.log")
	waitFor(t, 3*time.Second, "live log content", func() bool {
		return fileContains(live, "line-2")
	})
	if !strings.Contains(readLogFile(t, live), "line-1") || !strings.Contains(readLogFile(t, live), "line-2") {
		t.Fatalf("live log missing lines: %s", readLogFile(t, live))
	}
	// pods.json：权威 Pod 清单 + 段区间。
	waitFor(t, 3*time.Second, "pods.json", func() bool {
		raw, err := os.ReadFile(filepath.Join(logsDirOf(root, "t-1", 1, 1), PodsJSONName))
		return err == nil && strings.Contains(string(raw), "arg-x-mock-llm-aaa")
	})
	pods := listDeployPodsCompat(logsDirOf(root, "t-1", 1, 1))
	if len(pods) != 1 || pods[0] != "arg-x-mock-llm-aaa" {
		t.Fatalf("pods.json pod list = %v", pods)
	}

	m.Stop("t-1", 1, "clean finished")
	m.Wait()
	content := readLogFile(t, live)
	if !strings.Contains(content, "--- [collection stopped: clean finished at ") {
		t.Fatalf("collection stopped marker missing: %s", content)
	}
}

// TestSelectorFallback：chart 没打 helm-release-name 标签时退回 instance 标签（issue #190）。
func TestSelectorFallback(t *testing.T) {
	src := newFakeSource()
	src.setLines("arg-y-svc-bbb", "", []string{"fallback-line"})
	src.setPods([]ports.PodInfo{{
		Name: "arg-y-svc-bbb", Namespace: "argus-svc",
		Labels:     map[string]string{"app.kubernetes.io/instance": "arg-y"},
		Containers: []ports.ContainerInfo{{Name: "c", Restarts: 0}},
	}})
	m, root := newTestManager(t, src)
	// label_selector 指向一个没人打的标签：兜底链生效。
	seedDeployState(t, root, "t-2", 1, 1, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-y", LabelSelector: "helm-release-name=arg-y",
	})
	m.Ensure("t-2", 1, 1)

	live := filepath.Join(logsDirOf(root, "t-2", 1, 1), "arg-y-svc-bbb.log")
	waitFor(t, 3*time.Second, "fallback follow", func() bool {
		return fileContains(live, "fallback-line")
	})
}

// TestUnlabeledPodsIgnored：同 namespace 里不匹配 selector 的 Pod 不采集。
func TestUnlabeledPodsIgnored(t *testing.T) {
	src := newFakeSource()
	src.setLines("other-pod", "", []string{"should-not-appear"})
	src.setPods([]ports.PodInfo{{
		Name: "other-pod", Namespace: "argus-svc",
		Labels:     map[string]string{"app": "x"},
		Containers: []ports.ContainerInfo{{Name: "c"}},
	}})
	m, root := newTestManager(t, src)
	seedDeployState(t, root, "t-3", 1, 1, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-z", LabelSelector: "helm-release-name=arg-z",
	})
	m.Ensure("t-3", 1, 1)
	time.Sleep(80 * time.Millisecond)

	if _, err := os.Stat(filepath.Join(logsDirOf(root, "t-3", 1, 1), "other-pod.log")); err == nil {
		t.Fatal("unlabeled pod must not be collected")
	}
	m.Stop("t-3", 1, "test")
}

// TestRestartMarker：restartCount 增加后，先把 previous 前序日志补进同一文件（§8.6），
// 再落重启标记，然后跟新实例续写。**不新建 <pod>.previous.log**（会被 api 归并规则当别的 Pod）。
func TestRestartMarker(t *testing.T) {
	src := newFakeSource()
	// live 流只含首行；崩溃现场那一行只在 previous 日志里（模拟"流断开到崩溃之间"的缺口）。
	src.setLines("arg-r-pod", "", []string{"before-restart", "never-delivered-crash-trace"})
	src.setPrevious("arg-r-pod", "", []string{"previous-tail-crash-trace"})
	pod := ports.PodInfo{
		Name: "arg-r-pod", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-r"},
		Containers: []ports.ContainerInfo{{Name: "c", Restarts: 0}},
	}
	src.setPods([]ports.PodInfo{pod})
	// 段阈值 4KiB：本用例体量内不滚段，重启标记稳定落在活动段（滚段正确性由 TestSegmentRoll 单测）。
	m, root := newTestManager(t, src, 4096)
	seedDeployState(t, root, "t-4", 1, 1, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-r", LabelSelector: "helm-release-name=arg-r",
	})
	m.Ensure("t-4", 1, 1)
	live := filepath.Join(logsDirOf(root, "t-4", 1, 1), "arg-r-pod.log")
	waitFor(t, 3*time.Second, "initial line", func() bool {
		return fileContains(live, "before-restart")
	})

	// 容器重启：restartCount 0→1 + 台词换新（新容器实例的输出）。
	// 必须换一个新的 Containers 切片：pod.Containers 与 source 里已存的那份共享底层数组，
	// 原地改会与采集线程的读（rediscover 对比 restartCount）构成数据竞争。
	restarted := pod
	restarted.Containers = []ports.ContainerInfo{{Name: "c", Restarts: 1, LastExit: "OOMKilled"}}
	src.setPods([]ports.PodInfo{restarted})
	src.setLines("arg-r-pod", "", []string{"after-restart"})

	deadlineT4 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadlineT4) {
		if strings.Contains(concatSegments(logsDirOf(root, "t-4", 1, 1), "arg-r-pod"), "--- [container restarted #1 at ") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	logsDirT4 := logsDirOf(root, "t-4", 1, 1)
	content := concatSegments(logsDirT4, "arg-r-pod")
	if !strings.Contains(content, "--- [container restarted #1 at ") {
		t.Fatalf("restart marker missing; dir=%v\nconcat:\n%s", dirList(logsDirT4), content)
	}
	if !strings.Contains(content, "previous exit: OOMKilled") {
		t.Fatalf("restart marker missing previous exit: %s", content)
	}
	waitFor(t, 3*time.Second, "post-restart line", func() bool {
		return fileContains(live, "after-restart")
	})
	content = concatSegments(logsDirOf(root, "t-4", 1, 1), "arg-r-pod")
	idxPrev := strings.Index(content, "previous-tail-crash-trace")
	idxMark := strings.Index(content, "--- [container restarted #1")
	idxAfter := strings.Index(content, "after-restart")
	if idxPrev < 0 || idxMark < 0 || idxAfter < 0 || !(idxPrev < idxMark && idxMark < idxAfter) {
		t.Fatalf("order wrong: prev=%d mark=%d after=%d\n%s", idxPrev, idxMark, idxAfter, content)
	}
	// 命名：只有 <pod>.log / 滚段（+pods.json），没有 previous 之类的旁支文件。
	entries, _ := os.ReadDir(logsDirOf(root, "t-4", 1, 1))
	for _, e := range entries {
		if strings.Contains(e.Name(), "previous") {
			t.Fatalf("unexpected previous-named file: %s", e.Name())
		}
	}
}

// concatSegments 按 api.deployPodLogSegments 的顺序（滚段降序 + 活动段）拼接一个 Pod 的日志。
func concatSegments(logsDir, pod string) string {
	var sb strings.Builder
	for i := MaxSegments; i >= 1; i-- {
		p := filepath.Join(logsDir, pod+"."+strconv.Itoa(i)+".log")
		if raw, err := os.ReadFile(p); err == nil {
			sb.Write(raw)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(logsDir, pod+".log")); err == nil {
		sb.Write(raw)
	}
	return sb.String()
}

// TestAdoptExistingRestarts：采集开始前 Pod 就已重启过 → 只落标注，不出重启标记。
func TestAdoptExistingRestarts(t *testing.T) {
	src := newFakeSource()
	src.setLines("arg-p-pod", "", []string{"fresh-instance-line"})
	src.setPods([]ports.PodInfo{{
		Name: "arg-p-pod", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-p"},
		Containers: []ports.ContainerInfo{{Name: "c", Restarts: 2}},
	}})
	m, root := newTestManager(t, src)
	seedDeployState(t, root, "t-4b", 1, 1, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-p", LabelSelector: "helm-release-name=arg-p",
	})
	m.Ensure("t-4b", 1, 1)
	live := filepath.Join(logsDirOf(root, "t-4b", 1, 1), "arg-p-pod.log")
	waitFor(t, 3*time.Second, "initial line", func() bool {
		return fileContains(live, "fresh-instance-line")
	})
	content := readLogFile(t, live)
	if !strings.Contains(content, "--- [pod already restarted #2 before collection started at ") {
		t.Fatalf("pre-collection restart note missing: %s", content)
	}
	if strings.Contains(content, "--- [container restarted #") {
		t.Fatalf("adopted restarts must not produce a witnessed restart marker: %s", content)
	}
}

// TestTerminatedMarker：Pod 消失 → terminated 标记（§7.2）。
func TestTerminatedMarker(t *testing.T) {
	src := newFakeSource()
	src.setLines("arg-t-pod", "", []string{"bye"})
	src.setPods([]ports.PodInfo{{
		Name: "arg-t-pod", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-t"},
		Containers: []ports.ContainerInfo{{Name: "c"}},
	}})
	m, root := newTestManager(t, src)
	seedDeployState(t, root, "t-5", 1, 1, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-t", LabelSelector: "helm-release-name=arg-t",
	})
	m.Ensure("t-5", 1, 1)
	live := filepath.Join(logsDirOf(root, "t-5", 1, 1), "arg-t-pod.log")
	waitFor(t, 3*time.Second, "line", func() bool {
		return fileContains(live, "bye")
	})

	src.setPods(nil)
	waitFor(t, 3*time.Second, "terminated marker", func() bool {
		return fileContains(live, "--- [pod terminated at ")
	})
}

// TestSegmentRoll：小段阈值触发滚段；[.1, 活动段] 拼接 = 时间正序（api 读取约定）。
func TestSegmentRoll(t *testing.T) {
	src := newFakeSource()
	var lines []string
	for i := 0; i < 30; i++ {
		lines = append(lines, fmt.Sprintf("content-%02d-with-padding", i))
	}
	src.setLines("arg-s-pod", "", lines)
	src.setPods([]ports.PodInfo{{
		Name: "arg-s-pod", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-s"},
		Containers: []ports.ContainerInfo{{Name: "c"}},
	}})
	m, root := newTestManager(t, src)
	seedDeployState(t, root, "t-6", 1, 1, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-s", LabelSelector: "helm-release-name=arg-s",
	})
	m.Ensure("t-6", 1, 1)
	logsDir := logsDirOf(root, "t-6", 1, 1)

	waitFor(t, 3*time.Second, "rolled segment", func() bool {
		_, err := os.Stat(filepath.Join(logsDir, "arg-s-pod.1.log"))
		return err == nil
	})
	// 等全部 30 行落盘（最后一个 Segments 里出现 content-29）再数行。
	waitFor(t, 3*time.Second, "all content flushed", func() bool {
		for i := MaxSegments; i >= 0; i-- {
			name := "arg-s-pod.log"
			if i > 0 {
				name = "arg-s-pod." + strconv.Itoa(i) + ".log"
			}
			if fileContains(filepath.Join(logsDir, name), "content-29") {
				return true
			}
		}
		return false
	})

	// 按 api.deployPodLogSegments 的顺序（滚段降序 + 活动段）拼接，时间戳必须单调不减。
	files := []string{}
	for i := MaxSegments; i >= 1; i-- {
		p := filepath.Join(logsDir, "arg-s-pod."+strconv.Itoa(i)+".log")
		if _, err := os.Stat(p); err == nil {
			files = append(files, p)
		}
	}
	files = append(files, filepath.Join(logsDir, "arg-s-pod.log"))
	if len(files) < 2 {
		t.Fatalf("expected >=2 segments, got %d", len(files))
	}
	var stamps []string
	for _, f := range files {
		for _, line := range strings.Split(readLogFile(t, f), "\n") {
			if ts := k8sLineTimestamp(line); ts != "" {
				stamps = append(stamps, ts)
			}
		}
	}
	if len(stamps) < 10 {
		t.Fatalf("too few timestamped lines: %d", len(stamps))
	}
	for i := 1; i < len(stamps); i++ {
		if stamps[i] < stamps[i-1] {
			t.Fatalf("segments not chronological at %d: %s > %s", i, stamps[i-1], stamps[i])
		}
	}

	// pods.json 里每段有区间事实。
	raw, err := os.ReadFile(filepath.Join(logsDir, PodsJSONName))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Contains(string(raw), `"file"`) && strings.Contains(string(raw), `"bytes"`)
	if !doc {
		t.Fatalf("pods.json missing segment facts: %s", raw)
	}
}

// TestStopBeforeResolve：deploy-state 一直不出现时，Stop 也干净退出、不落任何文件。
func TestStopBeforeResolve(t *testing.T) {
	src := newFakeSource()
	m, root := newTestManager(t, src)
	m.Ensure("t-7", 1, 1)
	time.Sleep(30 * time.Millisecond)
	m.Stop("t-7", 1, "task finished")
	m.Wait()
	if _, err := os.Stat(logsDirOf(root, "t-7", 1, 1)); err == nil {
		// logs 目录可能由 Ensure 的其它路径创建——只要有内容就算失败。
		entries, _ := os.ReadDir(logsDirOf(root, "t-7", 1, 1))
		if len(entries) > 0 {
			t.Fatalf("unexpected files before resolve: %v", entries)
		}
	}
}

// listDeployPodsCompat 复刻 api.listDeployPods 的 pods.json 读取约定（避免测试跨包依赖）。
func listDeployPodsCompat(logsDir string) []string {
	raw, err := os.ReadFile(filepath.Join(logsDir, PodsJSONName))
	if err != nil {
		return nil
	}
	var doc podsJSONDoc
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := []string{}
	for _, p := range doc.Pods {
		out = append(out, p.Name)
	}
	return out
}

// TestReadableLayout：可读布局（D-87，首个 attempt）下 deploy runner 的产物目录是
// runners/<deploy_runner>/，日志与 pods.json 必须落它的 logs/ 下——与 /deploy/logs
// 按同一个 deploy 行定位到的读取目录一致。写到旧布局的 attempts/<n>/runners/<seq>/logs/
// 下了，读取端永远看不到（0.9.0 现场即如此：只有 deploy.log / stdout.log）。
func TestReadableLayout(t *testing.T) {
	src := newFakeSource()
	src.setLines("arg-x-mock-llm-aaa", "", []string{"readable-line"})
	src.setPods([]ports.PodInfo{{
		Name: "arg-x-mock-llm-aaa", Namespace: "argus-svc", Phase: "Running", Node: "node-1", Ready: true,
		Labels:     map[string]string{"helm-release-name": "arg-x"},
		Containers: []ports.ContainerInfo{{Name: "mock-llm", Restarts: 0}},
	}})
	m, root := newTestManager(t, src)
	const taskID, artifactName = "t-rb", "genet-deploy"
	runnerDir := filepath.Join(root, taskID, filepath.FromSlash(artifactpath.RunnerDir(artifactName)))
	seedDeployStateIn(t, runnerDir, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-x", LabelSelector: "helm-release-name=arg-x", Phase: "ready",
	})
	m.Ensure(taskID, 1, 1, artifactName)

	logsDir := filepath.Join(runnerDir, "logs")
	live := filepath.Join(logsDir, "arg-x-mock-llm-aaa.log")
	podsJSON := filepath.Join(logsDir, PodsJSONName)
	// 日志行与 pods.json 由采集器的不同步骤写出（pods.json 在发现之后原子写），两个都要等到，
	// 否则断言会与落盘竞争。
	waitForDump(t, 5*time.Second, "pod log and pods.json in readable layout", podsJSON, func() bool {
		return fileContains(live, "readable-line") && fileContains(podsJSON, "arg-x-mock-llm-aaa")
	})
	// pods.json 与日志同目录，读取端约定（文件名归并）能列出这个 Pod。
	if !fileContains(podsJSON, "arg-x-mock-llm-aaa") {
		t.Fatalf("pods.json 未落在可读布局目录 %s", logsDir)
	}
	if pods := listDeployPodsCompat(logsDir); len(pods) != 1 || pods[0] != "arg-x-mock-llm-aaa" {
		t.Fatalf("pods.json pod list = %v", pods)
	}
	// 可读布局下不得再创建旧布局目录（否则说明目录口径又漂了）。
	if _, err := os.Stat(filepath.Join(root, taskID, "attempts")); !os.IsNotExist(err) {
		t.Fatalf("可读布局下不应出现 attempts/ 目录（stat err=%v）", err)
	}
}

// TestEnsureRelocatesOnDirChange：同一 (task, attempt) 已有会话时，目录不变则保持原会话
// （幂等）；目录变了则停旧起新——读取端按 deploy 行定位目录，会话停在旧目录就等于没采。
func TestEnsureRelocatesOnDirChange(t *testing.T) {
	src := newFakeSource()
	src.setLines("arg-mv-pod", "", []string{"line-a", "line-b"})
	src.setPods([]ports.PodInfo{{
		Name: "arg-mv-pod", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-mv"},
		Containers: []ports.ContainerInfo{{Name: "c"}},
	}})
	m, root := newTestManager(t, src)
	const taskID = "t-mv"
	dirOf := func(name string) string {
		return filepath.Join(root, taskID, filepath.FromSlash(artifactpath.RunnerDir(name)))
	}
	state := deployStateDoc{Namespace: "argus-svc", ReleaseName: "arg-mv", LabelSelector: "helm-release-name=arg-mv"}
	seedDeployStateIn(t, dirOf("genet-deploy-a"), state)
	seedDeployStateIn(t, dirOf("genet-deploy-b"), state)

	m.Ensure(taskID, 1, 1, "genet-deploy-a")
	logA := filepath.Join(dirOf("genet-deploy-a"), "logs", "arg-mv-pod.log")
	waitFor(t, 3*time.Second, "log in first dir", func() bool { return fileContains(logA, "line-a") })

	// 同目录再 Ensure：不重起，旧文件里不该出现停止标记。
	m.Ensure(taskID, 1, 1, "genet-deploy-a")
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(readLogFile(t, logA), "collection stopped") {
		t.Fatalf("同目录 Ensure 不应重起会话: %s", readLogFile(t, logA))
	}

	// 换目录：旧会话收尾（旧文件补停止标记），新会话写新目录。
	m.Ensure(taskID, 1, 1, "genet-deploy-b")
	logB := filepath.Join(dirOf("genet-deploy-b"), "logs", "arg-mv-pod.log")
	waitFor(t, 3*time.Second, "old session stopped after relocation", func() bool {
		return fileContains(logA, "--- [collection stopped: deploy runner directory changed at ")
	})
	waitForDump(t, 3*time.Second, "log in relocated dir", logB, func() bool { return fileContains(logB, "line-b") })

	// 停止原因仍由编排层的停止时机决定（clean 完成）。
	m.Stop(taskID, 1, "clean finished")
	m.Wait()
	if !strings.Contains(readLogFile(t, logB), "--- [collection stopped: clean finished at ") {
		t.Fatalf("重起后的会话应响应 Stop: %s", readLogFile(t, logB))
	}
}

// TestEnsureConcurrentRelocate：目录不同的 Ensure 并发调用（派发与对账同时触发）时，会话替换
// 不死锁、不泄漏——结束后一次 Stop 就能让 Wait 返回（有泄漏的会话则永远不会退出）。
func TestEnsureConcurrentRelocate(t *testing.T) {
	src := newFakeSource()
	m, root := newTestManager(t, src)
	const taskID = "t-cc"
	state := deployStateDoc{Namespace: "argus-svc", ReleaseName: "arg-cc", LabelSelector: "helm-release-name=arg-cc"}
	for _, name := range []string{"genet-deploy-a", "genet-deploy-b"} {
		seedDeployStateIn(t, filepath.Join(root, taskID, filepath.FromSlash(artifactpath.RunnerDir(name))), state)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		name := "genet-deploy-a"
		if i%2 == 1 {
			name = "genet-deploy-b"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.Ensure(taskID, 1, 1, name)
		}()
	}
	ensured := make(chan struct{})
	go func() {
		wg.Wait()
		close(ensured)
	}()
	select {
	case <-ensured:
	case <-time.After(15 * time.Second):
		t.Fatal("并发 Ensure 未在 15s 内结束（疑似死锁）")
	}

	stopped := make(chan struct{})
	go func() {
		m.Stop(taskID, 1, "test end")
		m.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		t.Fatal("Stop + Wait 未在 15s 内结束（会话泄漏或死锁）")
	}
}

// failingSource 是可控的日志源：开流可以持续失败（模拟权限不足这类永久性错误），
// 并实现 PodLogAccessProbe 以驱动命名空间的权限自检。
type failingSource struct {
	fakeSource
	fail    atomic.Bool
	allowed atomic.Bool
	probes  atomic.Int32

	mu   sync.Mutex
	logs []string
}

func (f *failingSource) logf(format string, args ...any) {
	f.mu.Lock()
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
	f.mu.Unlock()
}

// logLines 返回包含 contains 的日志行。
func (f *failingSource) logLines(contains string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, line := range f.logs {
		if strings.Contains(line, contains) {
			out = append(out, line)
		}
	}
	return out
}

func (f *failingSource) StreamLogs(ctx context.Context, namespace, pod, container string, opts ports.LogStreamOptions) (io.ReadCloser, error) {
	if f.fail.Load() {
		return nil, errors.New(`pods "arg-fail-0" is forbidden: User "system:serviceaccount:argus:argus" cannot get path "/logs"`)
	}
	return io.NopCloser(strings.NewReader("2026-12-05T10:00:00.000000000Z recovered-line\n")), nil
}

func (f *failingSource) CanReadPodLogs(ctx context.Context, namespace string) (bool, error) {
	f.probes.Add(1)
	return f.allowed.Load(), nil
}

func newFailingManager(t *testing.T, src *failingSource) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	m := New(Options{
		Source:               src,
		StorageRoot:          root,
		SegmentMaxBytes:      256,
		StatePollInterval:    5 * time.Millisecond,
		RediscoverInterval:   20 * time.Millisecond,
		StreamRetryWait:      5 * time.Millisecond,
		StreamErrorSlowAfter: 60 * time.Millisecond,
		Logf:                 src.logf,
	})
	t.Cleanup(func() {
		m.StopAll("test end")
		m.Wait()
	})
	return m, root
}

func seedFailingTask(t *testing.T, root, taskID string) string {
	t.Helper()
	runnerDir := filepath.Join(root, taskID, filepath.FromSlash(artifactpath.RunnerDir("genet-deploy")))
	seedDeployStateIn(t, runnerDir, deployStateDoc{
		Namespace: "argus-svc", ReleaseName: "arg-fail", LabelSelector: "helm-release-name=arg-fail",
	})
	return filepath.Join(runnerDir, "logs")
}

// TestStreamFailureIsVisible：日志流一直打不开（典型原因：argusd 的 ServiceAccount 没有
// pods/log get 权限）时不能只静默重试——快照（pods.json）要写明每个容器的失败原因，
// 命名空间级的权限问题也要记下来，持续失败要告警且只告警一次；恢复后失败记录清除。
// 此前这条路径完全无声：现场表现为界面一直显示"尚未落盘"，日志里没有任何线索。
func TestStreamFailureIsVisible(t *testing.T) {
	src := &failingSource{}
	src.fail.Store(true)
	src.setPods([]ports.PodInfo{{
		Name: "arg-fail-0", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-fail"},
		Containers: []ports.ContainerInfo{{Name: "main"}},
	}})
	m, root := newFailingManager(t, src)
	const taskID = "t-fail"
	logsDir := seedFailingTask(t, root, taskID)
	podsJSON := filepath.Join(logsDir, PodsJSONName)
	m.Ensure(taskID, 1, 1, "genet-deploy")

	waitForDump(t, 3*time.Second, "stream error recorded in pods.json", podsJSON, func() bool {
		return fileContains(podsJSON, `"log_error"`) && fileContains(podsJSON, "is forbidden")
	})
	if !fileContains(podsJSON, `"access_error"`) {
		t.Fatalf("没有 pods/log 权限时 pods.json 应带 access_error：\n%s", readLogFile(t, podsJSON))
	}
	if got := len(src.logLines("no permission to read pod logs in namespace argus-svc")); got != 1 {
		t.Fatalf("应有一条命名空间权限告警，得到 %d 条", got)
	}

	// 持续失败：告警一次，不随重试刷屏。
	waitFor(t, 3*time.Second, "slow-failure warning", func() bool { return len(src.logLines("WARN stream logs")) > 0 })
	time.Sleep(150 * time.Millisecond)
	if got := len(src.logLines("WARN stream logs")); got != 1 {
		t.Fatalf("同一个开流错误持续失败应只告警一次，得到 %d 条", got)
	}
	// 权限自检每个命名空间只做一次。
	if got := src.probes.Load(); got != 1 {
		t.Fatalf("权限自检应每个命名空间一次，得到 %d 次", got)
	}

	// 恢复（运维补上了权限）：失败记录与命名空间级的权限问题都清除，日志开始落盘——
	// 以真实的开流结果为准，不需要重启 argusd，界面上"没有权限"的提示随之消失。
	src.fail.Store(false)
	live := filepath.Join(logsDir, "arg-fail-0.log")
	waitForDump(t, 3*time.Second, "log after recovery", live, func() bool { return fileContains(live, "recovered-line") })
	waitForDump(t, 3*time.Second, "stream error and access error cleared", podsJSON, func() bool {
		return !fileContains(podsJSON, `"log_error"`) && !fileContains(podsJSON, `"access_error"`)
	})
	if got := len(src.logLines("pod log access recovered in namespace argus-svc")); got != 1 {
		t.Fatalf("恢复时应有一条权限恢复日志，得到 %d 条", got)
	}
}

// TestProbeVerifiesAccessOnce：有权限时自检只记一条确认日志，同一命名空间的多个 Task 只查一次，
// 快照不带 access_error。
func TestProbeVerifiesAccessOnce(t *testing.T) {
	src := &failingSource{}
	src.allowed.Store(true)
	src.setPods([]ports.PodInfo{{
		Name: "arg-fail-0", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-fail"},
		Containers: []ports.ContainerInfo{{Name: "main"}},
	}})
	m, root := newFailingManager(t, src)
	logsA := seedFailingTask(t, root, "t-ok-a")
	seedFailingTask(t, root, "t-ok-b")
	m.Ensure("t-ok-a", 1, 1, "genet-deploy")
	m.Ensure("t-ok-b", 1, 1, "genet-deploy")

	waitFor(t, 3*time.Second, "both tasks resolved", func() bool { return src.probes.Load() > 0 })
	time.Sleep(100 * time.Millisecond)
	if got := src.probes.Load(); got != 1 {
		t.Fatalf("同一命名空间应只自检一次，得到 %d 次", got)
	}
	if got := len(src.logLines("pod log access verified in namespace argus-svc")); got != 1 {
		t.Fatalf("应有一条权限确认日志，得到 %d 条", got)
	}
	podsJSON := filepath.Join(logsA, PodsJSONName)
	waitFor(t, 3*time.Second, "pods.json written", func() bool { return fileExists(podsJSON) })
	if fileContains(podsJSON, "access_error") {
		t.Fatalf("有权限时 pods.json 不应带 access_error：\n%s", readLogFile(t, podsJSON))
	}
}

// TestFinalSnapshotKeepsContainers：收尾快照必须保留最后一轮匹配的容器拓扑——
// 容器级 log_error（例如"没有 pods/log 权限"）是任务结束后回答"日志为什么没有"的依据；
// 现场恰恰是任务结束才来看日志。此前收尾用裸 Pod（只有名字），containers 与 log_error 全丢。
func TestFinalSnapshotKeepsContainers(t *testing.T) {
	src := &failingSource{}
	src.fail.Store(true)
	src.setPods([]ports.PodInfo{{
		Name: "arg-fail-0", Namespace: "argus-svc",
		Labels:     map[string]string{"helm-release-name": "arg-fail"},
		Containers: []ports.ContainerInfo{{Name: "main"}},
	}})
	m, root := newFailingManager(t, src)
	const taskID = "t-final"
	logsDir := seedFailingTask(t, root, taskID)
	podsJSON := filepath.Join(logsDir, PodsJSONName)
	m.Ensure(taskID, 1, 1, "genet-deploy")

	waitForDump(t, 3*time.Second, "stream error recorded", podsJSON, func() bool {
		return fileContains(podsJSON, `"log_error"`)
	})

	// 收集停止（clean finished / Task 终态）：收尾快照仍要带着容器与 log_error。
	m.StopAll("clean finished")
	m.Wait()
	raw, err := os.ReadFile(podsJSON)
	if err != nil {
		t.Fatalf("收尾后应仍有 pods.json：%v", err)
	}
	var doc podsJSONDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("pods.json 解析失败：%v", err)
	}
	if len(doc.Pods) != 1 {
		t.Fatalf("收尾快照应保留匹配的 Pod：%s", string(raw))
	}
	pod := doc.Pods[0]
	if len(pod.Containers) == 0 || pod.Containers[0].LogError == "" {
		t.Fatalf("收尾快照丢失了容器级 log_error：%s", string(raw))
	}
	if !strings.Contains(pod.Containers[0].LogError, "is forbidden") {
		t.Fatalf("log_error 应是开流失败原文：%q", pod.Containers[0].LogError)
	}
}
