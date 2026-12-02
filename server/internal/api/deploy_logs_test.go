package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
