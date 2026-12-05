package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ucm-system/testplane/server/internal/config"
)

// 采集器快照里有、但还没有日志文件的容器也要出现在 pods[].containers（size_bytes=0）：
// 前端据此拼文件名、给容器页签。此前"尚未落盘"的响应 pods 为空，前端按 Pod 角色猜容器名，
// 把单容器 Pod 显示成不存在的 <pod>.main.log。
func TestDeployLogPodsIncludeUnstreamedContainers(t *testing.T) {
	dir := t.TempDir()
	// 单容器 Pod（快照里的容器名是真实容器名，日志流是默认容器 ""）+ 开流失败记录。
	writeFile(t, dir, "pods.json", `{
	  "namespace": "genet-infer",
	  "access_error": "pods/log get forbidden",
	  "pods": [
	    {"name": "pod-single", "ready": true, "containers": [{"name": "vllm", "log_error": "forbidden", "log_error_since": "2026-12-05T12:00:00Z"}]},
	    {"name": "pod-multi", "ready": false, "restarts": 1, "containers": [{"name": "router"}, {"name": "vllm"}]}
	  ]
	}`)
	writeFile(t, dir, "pod-multi.router.log", "router-line\n")

	pods := deployLogPods([]string{"pod-single", "pod-multi"}, dir)
	if len(pods) != 2 {
		t.Fatalf("pods = %v", pods)
	}
	single, _ := pods[0]["containers"].([]map[string]any)
	if len(single) != 1 || single[0]["name"] != "" || single[0]["size_bytes"].(int64) != 0 {
		t.Fatalf("单容器 Pod 尚未落盘时应列出默认容器（size 0）：%v", pods[0]["containers"])
	}
	if single[0]["log_error"] != "forbidden" || single[0]["log_error_since"] != "2026-12-05T12:00:00Z" {
		t.Fatalf("容器的开流失败应随 containers 带出：%v", single[0])
	}
	multi, _ := pods[1]["containers"].([]map[string]any)
	// 有日志文件的 router 在前（按名称排序），没有文件的 vllm 紧随其后。
	if len(multi) != 2 || multi[0]["name"] != "router" || multi[0]["size_bytes"].(int64) != int64(len("router-line\n")) ||
		multi[1]["name"] != "vllm" || multi[1]["size_bytes"].(int64) != 0 {
		t.Fatalf("多容器 Pod 的容器流 = %v", pods[1]["containers"])
	}
	if _, ok := multi[0]["log_error"]; ok {
		t.Fatalf("没有失败的容器不应带 log_error：%v", multi[0])
	}
	if pods[1]["restarts"] != 1 || pods[1]["ready"] != false {
		t.Fatalf("ready/restarts 应取快照：%v", pods[1])
	}
}

// "日志文件尚未落盘"必须说出真实原因（采集器快照记录的），而不是一律"还没写出"。
func TestDeployNotOnDiskMessageReasons(t *testing.T) {
	srv := &Server{cfg: &config.Config{StorageRoot: t.TempDir()}}
	snap := func(body string) *deployPodsSnapshot { return readDeployPodsSnapshotOf(t, body) }

	if msg := srv.deployNotCollectedMessage("pod-a", "Pod pod-a 的日志文件尚未落盘", nil, false); !strings.Contains(msg, "日志文件尚未落盘：采集器还没写出") {
		t.Fatalf("没有快照、Task 运行中 = 采集器还没跟上：%q", msg)
	}
	if msg := srv.deployNotCollectedMessage("pod-a", "Pod pod-a 的日志文件尚未落盘", nil, true); !strings.Contains(msg, "Task 已结束") || !strings.Contains(msg, "无法补采") {
		t.Fatalf("没有快照、Task 已结束 = 采集已停止、无法补采：%q", msg)
	}
	msg := srv.deployNotCollectedMessage("pod-a", "Pod pod-a 的日志文件尚未落盘", snap(`{"namespace":"genet-infer","pods":[
		{"name":"pod-a","containers":[{"name":"vllm","log_error":"container vllm is waiting to start","log_error_since":"2026-12-05T12:00:00Z"}]}]}`), true)
	if !strings.Contains(msg, "采集器打不开它的日志流") || !strings.Contains(msg, "自 2026-12-05T12:00:00Z 起：container vllm is waiting to start") {
		t.Fatalf("容器开流失败应原样带出：%q", msg)
	}
	msg = srv.deployNotCollectedMessage("pod-a", "Pod pod-a 的日志文件尚未落盘", snap(`{"namespace":"genet-infer","access_error":"pods \"pod-a\" is forbidden: User cannot get resource \"pods/log\"","pods":[
		{"name":"pod-a","containers":[{"name":"vllm","log_error":"pods \"pod-a\" is forbidden","log_error_since":"2026-12-05T12:00:00Z"}]}]}`), true)
	for _, want := range []string{"日志文件尚未落盘", "没有读取 genet-infer 命名空间 Pod 日志的权限", "cannot get resource", "pods/log", "无法补采"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("无权限时的说明应包含 %q：%q", want, msg)
		}
	}
	// 同样的快照，0 Pod 场景（采集器没匹配到 Pod）也要点出权限问题。
	if msg := srv.deployLogsEmptyMessage(context.Background(), "task-x", 1, "", snap(`{"access_error":"forbidden","pods":[]}`)); !strings.Contains(msg, "还没有匹配到服务 Pod") || !strings.Contains(msg, "forbidden") {
		t.Fatalf("0 Pod 且无权限：%q", msg)
	}
	// 没配存储根：编排层根本不会构造采集器。
	disabled := &Server{cfg: &config.Config{}}
	if msg := disabled.deployNotCollectedMessage("pod-a", "Pod pod-a 的日志文件尚未落盘", nil, false); !strings.Contains(msg, "采集器未启用") {
		t.Fatalf("采集器未启用：%q", msg)
	}
	if msg := disabled.deployLogsEmptyMessage(context.Background(), "task-x", 1, "", nil); !strings.Contains(msg, "采集器未启用") {
		t.Fatalf("采集器未启用（0 Pod）：%q", msg)
	}
}

// 没有落盘文件时，容器是否存在的判断退到采集器快照：快照里的容器 200（尚未落盘），
// 快照里没有的容器 404 container_not_found 并给出可选项。
func TestSnapshotContainerNames(t *testing.T) {
	snap := readDeployPodsSnapshotOf(t, `{"pods":[
		{"name":"pod-single","containers":[{"name":"vllm"}]},
		{"name":"pod-multi","containers":[{"name":"router"},{"name":"vllm"}]}]}`)
	if names := snap.containerNames("pod-single"); len(names) != 1 || names[0] != "" {
		t.Fatalf("单容器 Pod 的日志流是默认容器：%v", names)
	}
	if names := snap.containerNames("pod-multi"); len(names) != 2 || names[0] != "router" || names[1] != "vllm" {
		t.Fatalf("多容器 Pod 逐容器具名：%v", names)
	}
	if names := snap.containerNames("pod-missing"); names != nil {
		t.Fatalf("快照里没有的 Pod 不应给出容器清单：%v", names)
	}
}

func readDeployPodsSnapshotOf(t *testing.T, body string) *deployPodsSnapshot {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "pods.json", body)
	return readDeployPodsSnapshot(dir)
}

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// listDeployPods 的读取约定（issue #190）：
//  1. pods.json 是权威 Pod 清单（collector 写）；
//  2. 无 pods.json 时按文件名归并，排除平台保留名 deploy/stdout/stderr，
//     多容器文件（<pod>.<container>.log）归并回 pod 名。
func TestListDeployPodsReservedExcluded(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{
		"deploy.log",            // runner 自己的部署日志（曾被误判成 Pod）
		"stdout.log",            // 平台采集的 runner stdout（曾被误判成 Pod）
		"stdout.1.log",          // 保留名的滚段也要排除
		"arg-x-mock-llm-aa.log", // 单容器活动段
		"arg-x-mock-llm-aa.1.log",
		"arg-x-mock-llm-aa.2.log",   // 滚段归并回同一 Pod
		"arg-x-router-bb.log",       // 单容器
		"arg-x-engine-cc.proxy.log", // 多容器 <pod>.<container>.log
		"pods.json",
	} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pods := listDeployPods(dir)
	want := "arg-x-engine-cc,arg-x-mock-llm-aa,arg-x-router-bb"
	if got := strings.Join(pods, ","); got != want {
		t.Fatalf("listDeployPods = [%s], want [%s]", got, want)
	}
}

func TestListDeployPodsFromPodsJSON(t *testing.T) {
	dir := t.TempDir()
	// 有 pods.json 时以它为准（文件名扫描不参与）——即使盘上还有保留名文件。
	if err := os.WriteFile(filepath.Join(dir, "deploy.log"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pods.json"), []byte(
		`{"generated_at":"2026-12-02T00:00:00Z","pods":[{"name":"pod-only"},{"name":"pod-two"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	pods := listDeployPods(dir)
	if len(pods) != 2 || pods[0] != "pod-only" || pods[1] != "pod-two" {
		t.Fatalf("listDeployPods = %v, want [pod-only pod-two]", pods)
	}
}

// deployPodLogSegments 的读取顺序约定：滚段降序在前、活动段最后 = 时间正序。
// collector 的滚段实现（旧段上移、活动段归档为新 1）必须与它互为镜像。
func TestDeployPodLogSegmentsChronological(t *testing.T) {
	dir := t.TempDir()
	// 最老内容在 .2，其次 .1，最新在活动段。
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("pod.2.log", "2026-12-02T06:00:00Z old-1\n2026-12-02T06:00:01Z old-2\n")
	write("pod.1.log", "2026-12-02T06:01:00Z mid-1\n")
	write("pod.log", "2026-12-02T06:02:00Z new-1\n2026-12-02T06:02:01Z new-2\n")

	files := deployPodLogSegments(dir, "pod")
	if len(files) != 3 {
		t.Fatalf("segments = %d, want 3", len(files))
	}
	lines := readAllLines(files)
	// readAllLines 的既有语义：每个文件末尾换行产生一个 "" 行（保留原行为，不改行号坐标系）。
	want := []string{
		"2026-12-02T06:00:00Z old-1",
		"2026-12-02T06:00:01Z old-2",
		"",
		"2026-12-02T06:01:00Z mid-1",
		"",
		"2026-12-02T06:02:00Z new-1",
		"2026-12-02T06:02:01Z new-2",
		"",
	}
	if len(lines) != len(want) {
		t.Fatalf("lines = %v", lines)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
}

func TestDeployPodFacts(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pods.json"), []byte(
		`{"pods":[{"name":"pod-a","ready":true,"restarts":2},{"name":"pod-b"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	facts := deployPodFacts(dir)
	if len(facts) != 2 {
		t.Fatalf("facts = %v", facts)
	}
	if !facts["pod-a"].ready || facts["pod-a"].restarts != 2 {
		t.Fatalf("pod-a facts = %+v", facts["pod-a"])
	}
	if facts["pod-b"].ready || facts["pod-b"].restarts != 0 {
		t.Fatalf("pod-b facts = %+v", facts["pod-b"])
	}
}

// 多容器 Pod 每个容器一条日志流（<pod>.<container>.log）。此前 deployPodLogSegments 只认
// <pod>.log：页签里列得出这个 Pod，点进去却读不到日志。
func TestDeployPodStreamsMultiContainer(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("arg-x-engine.router.1.log", "router-old\n")
	write("arg-x-engine.router.log", "router-line-1\nrouter-line-2\n")
	write("arg-x-engine.decode.log", "decode-line-1\n")
	// 噪声：平台保留名、名字以该 Pod 名开头的另一个 Pod，都不得算进来。
	write("deploy.log", "x")
	write("stdout.log", "x")
	write("arg-x-engine-2.log", "other-pod\n")

	streams := deployPodStreams(dir, "arg-x-engine")
	if len(streams) != 2 || streams[0].container != "decode" || streams[1].container != "router" {
		t.Fatalf("streams = %+v，应为 [decode router]", streams)
	}
	if got := filepath.Base(streams[1].files[0]) + "," + filepath.Base(streams[1].files[1]); got != "arg-x-engine.router.1.log,arg-x-engine.router.log" {
		t.Fatalf("router 流的分段应按时间正序（滚段在前），得到 %v", streams[1].files)
	}
	if names := deployContainerNames(dir, "arg-x-engine"); strings.Join(names, ",") != "decode,router" {
		t.Fatalf("containers = %v", names)
	}
	// 不指定容器取第一条；指定则精确匹配；没有的容器返回 nil。
	if st := pickDeployLogStream(dir, "arg-x-engine", ""); st == nil || st.container != "decode" {
		t.Fatalf("缺省应取第一条流 decode，得到 %+v", st)
	}
	if st := pickDeployLogStream(dir, "arg-x-engine", "router"); st == nil || len(st.files) != 2 {
		t.Fatalf("router 流 = %+v", st)
	}
	if st := pickDeployLogStream(dir, "arg-x-engine", "vllm"); st != nil {
		t.Fatalf("不存在的容器应为 nil，得到 %+v", st)
	}
	if st := pickDeployLogStream(dir, "arg-x-engine-2", ""); st == nil || st.container != "" || len(st.files) != 1 {
		t.Fatalf("另一个 Pod 的默认流 = %+v", st)
	}
}

// 默认容器（<pod>.log）优先于具名容器；deployPodLogSegments 仍只返回默认容器（兼容既有调用）。
func TestDeployPodStreamsDefaultContainerFirst(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("pod.2.log", "old\n")
	write("pod.log", "new\n")
	write("pod.sidecar.log", "side\n")

	streams := deployPodStreams(dir, "pod")
	if len(streams) != 2 || streams[0].container != "" || streams[1].container != "sidecar" {
		t.Fatalf("streams = %+v，默认容器应排第一", streams)
	}
	files := deployPodLogSegments(dir, "pod")
	if len(files) != 2 || filepath.Base(files[0]) != "pod.2.log" || filepath.Base(files[1]) != "pod.log" {
		t.Fatalf("默认容器分段 = %v", files)
	}
	pods := deployLogPods([]string{"pod"}, dir)
	containers, _ := pods[0]["containers"].([]map[string]any)
	if len(containers) != 2 || containers[0]["name"] != "" || containers[1]["name"] != "sidecar" {
		t.Fatalf("pods[].containers = %v", pods[0]["containers"])
	}
}
