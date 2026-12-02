package api

// 模型目录列表（GET /api/v1/models）：提交页"模型路径"下拉框的数据源。
//
// 语义（07 §5.3）：
//   - 数据来自**统一共享挂载**里挂到 /models（或其别名）的 PVC——平台不登记模型，
//     目录列举用一次性探针 Job（modelprobe）在 profile.namespace 里现做；
//   - `?profile=` 必填：claim 是 namespace 作用域对象，探针要在 runner Job 的
//     同一 namespace 里跑才能看到同一个 PVC；
//   - 没有 /models 挂载、探针未接线、探针失败 → 一律 200 `available:false`：
//     下拉框是**增强**不是依赖，前端拿不到列表就回退手输框，绝不挡提交。
//
// 边界（§10.4：路径对平台是不透明字符串）：这里只列举 /models 挂载下的一级子目录并
// 补全为**完整路径**（挂载点 + / + 目录名），不校验模型内容、不解释模型格式；
// `model_path` 的语义归 Runner。

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"

	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/modelprobe"
)

// ModelProber 列出 namespace 里 claim 根目录下的模型目录（实现：modelprobe.Prober）。
// 结果类型用 modelprobe.Listing（ProbedAt 供前端展示新鲜度）。
type ModelProber interface {
	List(ctx context.Context, namespace, claimName string) (modelprobe.Listing, error)
}

// modelsMountPath 是模型目录在容器内的约定挂载点（D-63 默认值）。
const modelsMountPath = "/models"

// handleListModels 是 GET /api/v1/models?profile=<name>（viewer+）。
func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	profileName := r.URL.Query().Get("profile")
	if profileName == "" {
		s.rejectValidation(w, r, "list_models", "model_listing", "",
			"缺少 ?profile=：模型 PVC 是 namespace 作用域对象，需要用它定位探针的 namespace",
			map[string]any{"field": "profile"})
		return
	}
	prof, err := s.st.Profiles.Get(ctx, nil, profileName)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.rejectValidation(w, r, "list_models", "model_listing", profileName,
				"profile 不存在（先在管理台登记）", map[string]any{"field": "profile", "profile": profileName})
			return
		}
		s.failErr(w, r, err)
		return
	}

	// 找挂到 /models 的共享挂载：mount_path 精确命中优先，其次别名命中。
	spec, mountPath := s.resolveModelsMount(ctx)
	if spec == nil {
		writeJSON(w, http.StatusOK, modelsUnavailable("model_dir_not_mounted",
			"没有挂载点（或别名）指向 "+modelsMountPath+"，提交页不渲染下拉框"))
		return
	}
	// 数据源两级（D-81）：argusd 本地目录优先（零 Pod），否则回退一次性探针 Job。
	if listing, ok := s.modelsFromLocalDir(spec); ok {
		writeModelsOK(w, profileName, prof.Namespace, spec.ClaimName, mountPath, listing, "local")
		return
	}
	if s.modelProbe == nil {
		writeJSON(w, http.StatusOK, modelsUnavailable("probe_unavailable",
			"探针未接线（控制面没拿到 K8s 客户端或未启用 controller）"))
		return
	}

	listing, err := s.modelProbe.List(ctx, prof.Namespace, spec.ClaimName)
	if err != nil {
		// 探针失败不挡表单：记日志 + available:false，前端回退手输框。
		s.logger.Warn("模型目录探针失败（下拉框降级为手输）",
			"err", err, "profile", profileName, "namespace", prof.Namespace,
			"claim_name", spec.ClaimName)
		writeJSON(w, http.StatusOK, modelsUnavailable("probe_failed",
			"探针 Job 失败（PVC 不存在 / 镜像拉不动 / 超时），详情看控制面日志"))
		return
	}
	if listing.Models == nil {
		listing.Models = []string{}
	}
	writeModelsOK(w, profileName, prof.Namespace, spec.ClaimName, mountPath, listing, "probe")
}

// modelsFromLocalDir 尝试 argusd 本地目录（AG_MODEL_CATALOG_DIR，D-81）：
// 运维把同一 PVC 挂进控制面时零 Pod、毫秒级。未配置 / 读失败 / claim 对不上
// （该挂载是运行时新增的，本地目录追不上）→ false，调用方回退探针。
func (s *Server) modelsFromLocalDir(spec *domain.SharedMountSpec) (modelprobe.Listing, bool) {
	dir := s.cfg.ModelCatalogDir
	if dir == "" {
		return modelprobe.Listing{}, false
	}
	if claim := s.cfg.ModelCatalogClaim; claim != "" && claim != spec.ClaimName {
		s.logger.Info("模型目录：本地目录对应的 claim 与当前挂载不一致，回退探针",
			"local_claim", claim, "mount_claim", spec.ClaimName)
		return modelprobe.Listing{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.logger.Warn("模型目录：读本地目录失败，回退探针", "dir", dir, "err", err)
		return modelprobe.Listing{}, false
	}
	models := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			models = append(models, e.Name())
		}
	}
	sort.Strings(models)
	return modelprobe.Listing{Models: models, ProbedAt: s.now().UTC()}, true
}

// writeModelsOK 组 available:true 的应答；source ∈ {local, probe}（排障用，前端不依赖）。
// models 返回**完整路径**（mountPath + "/" + 目录名，D-85：前端直接用作 model_path，
// 不再自行拼挂载点前缀；目录名 = strings.TrimPrefix 去掉 mountPath+"/" 即可还原）。
func writeModelsOK(w http.ResponseWriter, profile, namespace, claim, mountPath string,
	listing modelprobe.Listing, source string) {
	if listing.Models == nil {
		listing.Models = []string{}
	}
	models := make([]string, 0, len(listing.Models))
	for _, name := range listing.Models {
		models = append(models, mountPath+"/"+name)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available":  true,
		"source":     source,
		"profile":    profile,
		"namespace":  namespace,
		"claim_name": claim,
		"mount_path": mountPath,
		"models":     models,
		"probed_at":  listing.ProbedAt.UTC(),
	})
}

// resolveModelsMount 找挂到 /models 的启用挂载：mount_path 命中优先，其次别名命中。
// 返回 (命中 spec, 命中路径)——别名命中时用别名（model_path 按 runner 容器内实际可见的路径拼）。
func (s *Server) resolveModelsMount(ctx context.Context) (*domain.SharedMountSpec, string) {
	specs := s.sharedMountsSpecs(ctx)
	var byAlias *domain.SharedMountSpec
	byAliasPath := ""
	for i := range specs {
		if specs[i].MountPath == modelsMountPath {
			return &specs[i], specs[i].MountPath
		}
		if byAlias == nil {
			for _, a := range specs[i].AliasPaths {
				if a == modelsMountPath {
					byAlias = &specs[i]
					byAliasPath = a
					break
				}
			}
		}
	}
	return byAlias, byAliasPath
}

// modelsUnavailable 组一个 available:false 的应答（reason + 人类可读说明）。
func modelsUnavailable(reason, message string) map[string]any {
	return map[string]any{
		"available": false,
		"reason":    reason,
		"message":   message,
	}
}
