package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// readDeployStatePods 的读取约定（0.9.0 现场：归档落在 Task 根目录，读取端仍拼
// attempts/<n>/ → 盘上明明有 pods[]，接口却恒返回空）：
//  1. 落库引用指向哪就读哪（可读布局的归档在 Task 根目录）；
//  2. 引用指向的文件不在时，依次兜底到约定位置；
//  3. 候选只接受 Task 目录内的相对路径；
//  4. 都没有时 found=false（由 handler 给出 pods_message）。
func TestReadDeployStatePodsFollowsRef(t *testing.T) {
	root := t.TempDir()
	taskDir := filepath.Join(root, "t-1")
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(taskDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o770); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 两个位置内容不同：读到哪个名字，就说明按哪个位置读的。
	write("deploy-state.json", `{"pods":[{"name":"readable-pod","ready":true}],"generated_at":"2026-12-05T08:00:00+08:00"}`)
	write("attempts/1/deploy-state.json", `{"pods":[{"name":"legacy-pod"}]}`)

	pods, at, ok := readDeployStatePods(root, "t-1", []string{"deploy-state.json"})
	if !ok || len(pods) != 1 {
		t.Fatalf("按引用读 Task 根目录副本：ok=%v pods=%v", ok, pods)
	}
	if name := pods[0].(map[string]any)["name"]; name != "readable-pod" {
		t.Fatalf("pods[0].name = %v，应为 readable-pod", name)
	}
	if at == nil || !at.UTC().Equal(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("pods_generated_at = %v，应为归档时间（UTC）", at)
	}

	// 引用指向的文件不在 → 兜底到约定位置（旧 attempt 布局）。
	pods, _, ok = readDeployStatePods(root, "t-1", []string{"runners/gone/deploy-state.json", "attempts/1/deploy-state.json"})
	if !ok || len(pods) != 1 {
		t.Fatalf("兜底读旧布局副本：ok=%v pods=%v", ok, pods)
	}
	if name := pods[0].(map[string]any)["name"]; name != "legacy-pod" {
		t.Fatalf("pods[0].name = %v，应为 legacy-pod", name)
	}

	// 越界引用不读：..、绝对路径都不行，哪怕文件真的存在。
	outside := filepath.Join(root, "outside.json")
	if err := os.WriteFile(outside, []byte(`{"pods":[{"name":"outside"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if pods, _, ok := readDeployStatePods(root, "t-1", []string{"../outside.json", outside}); ok {
		t.Fatalf("越界引用不得读取：ok=%v pods=%v", ok, pods)
	}

	// 都没有 → found=false。
	if _, _, ok := readDeployStatePods(root, "t-404", []string{"deploy-state.json"}); ok {
		t.Fatal("没有归档副本时应 found=false")
	}
}
