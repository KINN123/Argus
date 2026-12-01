package api

// 观测层只读端点（观测功能工作包 B4，观测指南 §4）：
//
//	GET /api/v1/pool                  池视图（三类卡数分开：配额/物理/实际可调度）
//	GET /api/v1/podgroups             双源 PodGroup 并集
//	GET /api/v1/services              Genet 服务清单 + K8s Pod/事件合并
//	GET /api/v1/services/{release}    单项详情（Genet 原始 JSON 内联）
//	GET /api/v1/blocked               阻塞面板（按 layer 排序）
//
// 红线（§6）：降级是数据不是错误——**降级返回 200**，前端才能区分
// "观测不可用"和"后端挂了"；只有对象不存在返回 404 NOT_FOUND。
// 权限：全部 viewer 及以上（只读）。

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/observe"
)

// ObserveProvider 是观测层数据出口（实现：*observe.Composer，main.go 接线）。
// 未接线（nil）时全部端点降级 disabled——**不能返回 0 卡**（§3.4）。
type ObserveProvider interface {
	Pool(ctx context.Context) observe.PoolResponse
	PodGroups(ctx context.Context) observe.PodGroupsResponse
	Services(ctx context.Context) observe.ServicesResponse
	Service(ctx context.Context, name string) (observe.ServiceDetail, error)
	Blocked(ctx context.Context, limit int) observe.BlockedResponse
}

// blockedDefaultLimit 是 /blocked 的默认条数（§4.5：limit 非法忽略）。
const blockedDefaultLimit = 50

// handlePool 是 GET /api/v1/pool。
func (s *Server) handlePool(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		writeJSON(w, http.StatusOK, disabledPool())
		return
	}
	writeJSON(w, http.StatusOK, s.observe.Pool(r.Context()))
}

// handlePodGroups 是 GET /api/v1/podgroups。
func (s *Server) handlePodGroups(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		writeJSON(w, http.StatusOK, disabledSourcesWith(map[string]any{
			"queue": "", "pool_type": "",
			"summary": observe.PGSummary{Running: -1, Inqueue: -1, Pending: -1, Unknown: -1},
			"items":   []observe.PGItem{},
		}))
		return
	}
	writeJSON(w, http.StatusOK, s.observe.PodGroups(r.Context()))
}

// handleObserveServices 是 GET /api/v1/services。
func (s *Server) handleObserveServices(w http.ResponseWriter, r *http.Request) {
	if s.observe == nil {
		// summary 全 -1：未接线 ≠ "当前无服务"（红线 #1）。
		writeJSON(w, http.StatusOK, disabledSourcesWith(map[string]any{
			"items":   []observe.ServiceItem{},
			"summary": observe.ServiceSummary{Total: -1, Ready: -1, Blocked: -1, Unknown: -1},
		}))
		return
	}
	writeJSON(w, http.StatusOK, s.observe.Services(r.Context()))
}

// handleObserveService 是 GET /api/v1/services/{release}：
// 对象不存在 → 404 NOT_FOUND；其余一律 200（降级是数据）。
func (s *Server) handleObserveService(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(chi.URLParam(r, "release"))
	if s.observe == nil {
		s.failErr(w, r, domain.ErrNotFound)
		return
	}
	detail, err := s.observe.Service(r.Context(), name)
	if err != nil {
		if errors.Is(err, observe.ErrNotFound) {
			fail(w, r, http.StatusNotFound, domain.CodeNotFound, "对象不存在", nil, false)
			return
		}
		s.failErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// handleBlocked 是 GET /api/v1/blocked?limit=50。
func (s *Server) handleBlocked(w http.ResponseWriter, r *http.Request) {
	limit := atoiDefault(r.URL.Query().Get("limit"), blockedDefaultLimit)
	if s.observe == nil {
		writeJSON(w, http.StatusOK, disabledSourcesWith(map[string]any{
			"items": []observe.BlockedItem{},
		}))
		return
	}
	writeJSON(w, http.StatusOK, s.observe.Blocked(r.Context(), limit))
}

// disabledPool 是观测层未接线时的池降级形状（§3.4 逐字）：
// devices 空、devices_known=false——绝不能返回 0 卡（红线 #1）。
func disabledPool() map[string]any {
	return disabledSourcesWith(map[string]any{
		"pool": map[string]any{
			"devices":       []observe.DeviceView{},
			"devices_known": false,
		},
	})
}

// disabledSourcesWith 生成 {"sources": {genet/k8s 双 disabled}, ...extra}。
func disabledSourcesWith(extra map[string]any) map[string]any {
	d := "disabled"
	out := map[string]any{
		"sources": map[string]any{
			"genet": map[string]any{"available": false, "detail": &d, "stale": false},
			"k8s":   map[string]any{"available": false, "detail": &d, "stale": false},
		},
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}
