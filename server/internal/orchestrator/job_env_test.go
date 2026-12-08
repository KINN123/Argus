package orchestrator

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ucm-system/testplane/server/internal/store"
)

// issue #246：runner 级 env 的优先级——高于 task.env（本行意图更具体），
// 平台 AG_* 的强制覆写在 buildEnv（不在本函数），exports 在其后（先到者胜）。
func TestRenderRunnerEnvRunnerEnvPrecedence(t *testing.T) {
	s := &Scheduler{} // StorageRoot 为空：跳过 exports 读取，直接测合并序
	taskEnv, _ := json.Marshal(map[string]string{
		"COMMON":    "from-task",
		"TASK_ONLY": "task",
	})
	runnerEnv, _ := json.Marshal(map[string]string{
		"COMMON":      "from-runner",
		"RUNNER_ONLY": "runner",
	})
	tk := &store.Task{Env: taskEnv}
	rr := &store.RunnerRun{Seq: 1, Env: runnerEnv}

	env, _, err := s.renderRunnerEnv(context.Background(), tk, rr, "")
	if err != nil {
		t.Fatalf("renderRunnerEnv: %v", err)
	}
	if env["COMMON"] != "from-runner" {
		t.Fatalf("COMMON = %q，runner env 应压过 task env", env["COMMON"])
	}
	if env["RUNNER_ONLY"] != "runner" || env["TASK_ONLY"] != "task" {
		t.Fatalf("两种来源都应保留: %v", env)
	}
}
