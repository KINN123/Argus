package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ucm-system/testplane/server/internal/artifactpath"
	"github.com/ucm-system/testplane/server/internal/domain"
)

// 部署端点族（03 §4.4 / D-70）：平台不直连 Genet——部署由内置 service-deploy runner
// 执行，状态经 deploy-state.json 副本承载。本端点读 tasks.deploy（增量合并列）与
// deploy-state.json 归档副本，phase ∈ queued|accepted|deploying|ready|blocked；
// queue.position 恒 null（D-46）。外接模式（无部署）返回 deploy:null、pods:[]。
// 归档副本的位置以 task_attempts.deploy_state_ref 为准（可读布局在 Task 根目录，
// 旧 attempt 在 attempts/<n>/，artifactpath.DeployStateRef）。

// handleTaskDeploy 是 GET /api/v1/tasks/{task_id}/deploy（openapi DeploySnapshot）。
func (s *Server) handleTaskDeploy(w http.ResponseWriter, r *http.Request) {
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
	attemptNo := task.CurrentAttempt
	if attemptNo < 1 {
		attemptNo = 1
	}

	resp := map[string]any{
		"task_id": taskID,
		"deploy":  nil,
		"pods":    []any{},
	}
	if len(task.Deploy) > 0 {
		resp["deploy"] = json.RawMessage(task.Deploy)
	}
	// Pod 拓扑来自归档副本 deploy-state.json 的 pods[]（service-deploy 周期改写，
	// 平台按 attempt 归档，C-5.3.2）。盘上没有就明确说明原因，不静默返回空数组。
	pods, genAt, found := readDeployStatePods(s.cfg.StorageRoot, taskID, s.deployStateCandidates(ctx, taskID, attemptNo))
	switch {
	case found && len(pods) > 0:
		resp["pods"] = pods
	case found:
		// 副本已归档但 runner 还没写出 Pod（部署排队中 / 刚受理）。
		resp["pods_message"] = "deploy-state.json 已归档但还没有 Pod 快照：部署排队中或服务尚未创建 Pod"
	default:
		resp["pods_message"] = "deploy-state.json 尚未产生 Pod 快照：service-deploy 还在排队或尚未写入（C-5.3.2）"
	}
	if genAt != nil {
		resp["pods_generated_at"] = genAt
	}
	resp["deploy_timeout_seconds"] = int(s.cfg.DeployTimeout.Seconds())
	writeJSON(w, http.StatusOK, resp)
}

// deployStateCandidates 给出归档副本的候选位置（相对 Task 目录，先到先得）：
// 落库的 task_attempts.deploy_state_ref 优先，其后是两个约定位置——兼容"文件已归档
// 但引用还没落库"的瞬间，以及没有引用的旧记录。
func (s *Server) deployStateCandidates(ctx context.Context, taskID string, attemptNo int) []string {
	var out []string
	if att, err := s.st.Attempts.Get(ctx, nil, taskID, attemptNo); err == nil && att.DeployStateRef != nil {
		if ref := strings.TrimSpace(*att.DeployStateRef); ref != "" {
			out = append(out, ref)
		}
	}
	if attemptNo == 1 {
		out = append(out, artifactpath.DeployStateRef(attemptNo, "deploy")) // 可读布局：Task 根目录
	}
	out = append(out, artifactpath.DeployStateRef(attemptNo, "")) // 旧 attempt：attempts/<n>/
	return out
}

// readDeployStatePods 依次尝试候选位置，读归档副本里的 pods[]（结构由 runner 契约定义，
// 平台只透传）。解析失败 / 缺失返回 found=false（UI 提示"尚未产生"，不判部署失败）。
//
// 位置以候选为准而不是在这里另拼一份：归档端改了落点而读取端没跟上时，盘上明明有
// pods[]，接口却恒返回空。候选只接受 Task 目录内的相对路径（safeJoin 拒绝绝对路径与 ..）。
func readDeployStatePods(root, taskID string, candidates []string) ([]any, *time.Time, bool) {
	seen := map[string]bool{}
	for _, ref := range candidates {
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		full, ok := safeJoin(root, taskID, ref)
		if !ok {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil || len(raw) == 0 {
			continue // 尚未归档 / 该位置没有文件：试下一个
		}
		var doc struct {
			Pods        []any      `json:"pods"`
			GeneratedAt *time.Time `json:"generated_at"`
			UpdatedAt   *time.Time `json:"updated_at"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		if doc.Pods == nil {
			doc.Pods = []any{}
		}
		at := doc.GeneratedAt
		if at == nil {
			at = doc.UpdatedAt
		}
		if at != nil {
			u := at.UTC()
			at = &u
		}
		return doc.Pods, at, true
	}
	return nil, nil, false
}
