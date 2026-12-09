package api

// 部署 YAML 库（D-89；07 §5.8）。
//
// 语义要点：
//   - yaml 原文对平台**不透明**：只做语法级校验（复用 domain.ValidateYAMLInput，与提交期
//     `deploy.input` 同一口径）+ 大小上限（100 KiB，对齐 runner 侧 values ≤100KB 的 R11）；
//     语义完全归 Runner 与 Genet；
//   - 版本**追加式不可变**：只有 POST /deploy-yamls/{id}/versions 能加版本，没有任何端点能
//     改写或删除已存在的版本——「上次跑的是哪份 yaml」永远答得出来；
//   - 条目删除是**归档**（软删）：列表不再返回，行与全部版本保留供审计；
//   - 读 viewer+（注册在 prefix router）、写 operator+（requireRole 组）；
//   - 写操作与 audit_log 同事务提交（store.InAuditedTx），失败也记一条 rejected。

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/ucm-system/testplane/server/internal/domain"
	"github.com/ucm-system/testplane/server/internal/store"
)

const (
	// 审计动作（03 §4.6.1）与对象类型。
	actionDeployYamlCreated      = "deploy_yaml_created"
	actionDeployYamlUpdated      = "deploy_yaml_updated"
	actionDeployYamlVersionAdded = "deploy_yaml_version_added"
	actionDeployYamlArchived     = "deploy_yaml_archived"
	objectTypeDeployYamlEntry    = "deploy_yaml_entry"

	// deployYamlFieldMaxLen 是四个元数据字段的长度上限（与 D-58 的 200 字符同款）。
	deployYamlFieldMaxLen = 200
	// deployYamlNoteMaxLen 是版本备注的长度上限。
	deployYamlNoteMaxLen = 500
	// deployYamlMaxBytes 是 yaml 原文上限（100 KiB，R11）。
	deployYamlMaxBytes = 100 * 1024
)

// yamlErrLineRe 从 yaml.v3 的错误文案里取行号（形如 `yaml: line 12: ...`）。
var yamlErrLineRe = regexp.MustCompile(`line (\d+)`)

// ---- DTO ------------------------------------------------------------------

type deployYamlEntryDTO struct {
	ID            string    `json:"id"`
	Seq           int       `json:"seq"`
	Model         string    `json:"model"`
	Framework     string    `json:"framework"`
	UCM           string    `json:"ucm"`
	MachineType   string    `json:"machine_type"`
	LatestVersion int       `json:"latest_version"`
	VersionCount  int       `json:"version_count"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedBy     string    `json:"updated_by"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type deployYamlVersionDTO struct {
	EntryID   string    `json:"entry_id"`
	Version   int       `json:"version"`
	Note      *string   `json:"note"`
	SHA256    string    `json:"sha256"`
	SizeBytes int       `json:"size_bytes"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// Yaml 只在单版本端点（GET .../versions/{version}）与写入响应里出现；
	// 条目详情里的版本列表只回元数据。
	Yaml *string `json:"yaml,omitempty"`
}

type deployYamlDetailDTO struct {
	Entry    deployYamlEntryDTO     `json:"entry"`
	Versions []deployYamlVersionDTO `json:"versions"`
}

func toDeployYamlEntryDTO(e *store.DeployYamlEntry) deployYamlEntryDTO {
	return deployYamlEntryDTO{
		ID: e.ID, Seq: e.Seq, Model: e.Model, Framework: e.Framework, UCM: e.UCM,
		MachineType: e.MachineType, LatestVersion: e.LatestVersion,
		// 版本只增不删：条目内的版本数恒等于 latest_version。
		VersionCount: e.LatestVersion,
		CreatedBy:    e.CreatedBy, CreatedAt: e.CreatedAt,
		UpdatedBy: e.UpdatedBy, UpdatedAt: e.UpdatedAt,
	}
}

func toDeployYamlVersionDTO(v *store.DeployYamlVersion, withYaml bool) deployYamlVersionDTO {
	dto := deployYamlVersionDTO{
		EntryID: v.EntryID, Version: v.Version, Note: v.Note, SHA256: v.SHA256,
		SizeBytes: v.SizeBytes, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt,
	}
	if withYaml {
		yaml := v.Yaml
		dto.Yaml = &yaml
	}
	return dto
}

// ---- 请求体 ---------------------------------------------------------------

// deployYamlCreateRequest：建条目必须带首版 yaml（库里没有 yaml 的条目没有意义）。
type deployYamlCreateRequest struct {
	Model       string  `json:"model"`
	Framework   string  `json:"framework"`
	UCM         string  `json:"ucm"`
	MachineType string  `json:"machine_type"`
	Yaml        string  `json:"yaml"`
	Note        *string `json:"note"`
}

// deployYamlUpdateRequest：PATCH 只改元数据；省略的字段保留旧值。
type deployYamlUpdateRequest struct {
	Model       *string `json:"model"`
	Framework   *string `json:"framework"`
	UCM         *string `json:"ucm"`
	MachineType *string `json:"machine_type"`
}

type deployYamlVersionCreateRequest struct {
	Yaml string  `json:"yaml"`
	Note *string `json:"note"`
}

// ---- 校验 -----------------------------------------------------------------

// validateDeployYamlMeta 校验四个元数据字段（去首尾空白后非空、≤200 字节、无控制字符）。
// issue code 按失败原因分：空 → REQUIRED、超长 → TOO_LONG、控制字符 → INPUT_SYNTAX（07 §5.8）。
func validateDeployYamlMeta(model, framework, ucm, machineType string) []map[string]any {
	var issues []map[string]any
	check := func(path, v string) {
		trimmed := strings.TrimSpace(v)
		switch {
		case trimmed == "":
			issues = append(issues, map[string]any{
				"path": path, "code": domain.IssueCodeRequired, "message": path + " 不能为空",
			})
		case len(trimmed) > deployYamlFieldMaxLen:
			issues = append(issues, map[string]any{
				"path": path, "code": domain.IssueCodeTooLong,
				"message": path + " 不得超过 200 字节",
			})
		default:
			for _, r := range trimmed {
				if r < 0x20 || r == 0x7f {
					issues = append(issues, map[string]any{
						"path": path, "code": domain.IssueCodeInputSyntax,
						"message": path + " 不能含控制字符",
					})
					return
				}
			}
		}
	}
	check("model", model)
	check("framework", framework)
	check("ucm", ucm)
	check("machine_type", machineType)
	return issues
}

// validateDeployYamlText 校验 yaml 原文：非空、≤100 KiB、语法可解析（语义不解析）。
func validateDeployYamlText(raw string) []map[string]any {
	if strings.TrimSpace(raw) == "" {
		return []map[string]any{{
			"path": "yaml", "code": domain.IssueCodeRequired, "message": "yaml 不能为空",
		}}
	}
	if len(raw) > deployYamlMaxBytes {
		return []map[string]any{{
			"path": "yaml", "code": domain.IssueCodeInputTooLarge,
			"message": "yaml 超过 100 KiB 上限（runner 侧 values 上限同此）",
		}}
	}
	var issues []map[string]any
	for _, iss := range domain.ValidateYAMLInput(raw) {
		item := map[string]any{"path": "yaml", "code": iss.Code, "message": iss.Message}
		if m := yamlErrLineRe.FindStringSubmatch(iss.Message); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				item["line"] = n
			}
		}
		issues = append(issues, item)
	}
	return issues
}

// validateDeployYamlNote 校验版本备注（可空；非空时 ≤500 字节）。
func validateDeployYamlNote(note *string) []map[string]any {
	if note == nil {
		return nil
	}
	if len(*note) > deployYamlNoteMaxLen {
		return []map[string]any{{
			"path": "note", "code": domain.IssueCodeTooLong, "message": "note 不得超过 500 字节",
		}}
	}
	return nil
}

// deployYamlEntryID 取路径里的 entry_id（空串视为非法）。
func deployYamlEntryID(r *http.Request) (string, bool) {
	id := strings.TrimSpace(chi.URLParam(r, "entry_id"))
	return id, id != ""
}

// ---- 读（viewer+） --------------------------------------------------------

// handleListDeployYamls 是 GET /api/v1/deploy-yamls（viewer+）：未归档条目，按序号升序。
func (s *Server) handleListDeployYamls(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.DeployYamls.List(r.Context(), nil)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	items := make([]deployYamlEntryDTO, 0, len(rows))
	for i := range rows {
		items = append(items, toDeployYamlEntryDTO(&rows[i]))
	}
	writeJSON(w, http.StatusOK, paged[deployYamlEntryDTO]{Items: items})
}

// handleGetDeployYaml 是 GET /api/v1/deploy-yamls/{entry_id}（viewer+）：条目 + 全部版本元数据。
func (s *Server) handleGetDeployYaml(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := deployYamlEntryID(r)
	if !ok {
		fail(w, r, http.StatusBadRequest, domain.CodeValidationError, "路径里的 entry_id 非法",
			map[string]any{"param": "entry_id"}, false)
		return
	}
	entry, err := s.st.DeployYamls.Get(ctx, nil, id)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	versions, err := s.st.DeployYamls.ListVersions(ctx, nil, id)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	items := make([]deployYamlVersionDTO, 0, len(versions))
	for i := range versions {
		items = append(items, toDeployYamlVersionDTO(&versions[i], false))
	}
	writeJSON(w, http.StatusOK, deployYamlDetailDTO{Entry: toDeployYamlEntryDTO(entry), Versions: items})
}

// handleGetDeployYamlVersion 是 GET /api/v1/deploy-yamls/{entry_id}/versions/{version}（viewer+）：
// 单版本全文（Agent 取原文直接当 `deploy.input` 用）。
func (s *Server) handleGetDeployYamlVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := deployYamlEntryID(r)
	if !ok {
		fail(w, r, http.StatusBadRequest, domain.CodeValidationError, "路径里的 entry_id 非法",
			map[string]any{"param": "entry_id"}, false)
		return
	}
	version, err := strconv.Atoi(strings.TrimSpace(chi.URLParam(r, "version")))
	if err != nil || version < 1 {
		fail(w, r, http.StatusBadRequest, domain.CodeValidationError, "路径里的 version 必须是 ≥1 的整数",
			map[string]any{"param": "version"}, false)
		return
	}
	// 先确认条目还在（归档后的条目整体不可见），再取版本。
	if _, err := s.st.DeployYamls.Get(ctx, nil, id); err != nil {
		s.failErr(w, r, err)
		return
	}
	v, err := s.st.DeployYamls.GetVersion(ctx, nil, id, version)
	if err != nil {
		s.failErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDeployYamlVersionDTO(v, true))
}

// ---- 写（operator+） ------------------------------------------------------

// handleCreateDeployYaml 是 POST /api/v1/deploy-yamls（operator+，201）：
// 建条目并写入首版 yaml（v1）。
func (s *Server) handleCreateDeployYaml(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req deployYamlCreateRequest
	if !s.decodeAdminJSON(w, r, &req) {
		return
	}
	issues := validateDeployYamlMeta(req.Model, req.Framework, req.UCM, req.MachineType)
	issues = append(issues, validateDeployYamlText(req.Yaml)...)
	issues = append(issues, validateDeployYamlNote(req.Note)...)
	if len(issues) > 0 {
		s.rejectValidation(w, r, actionDeployYamlCreated, objectTypeDeployYamlEntry, "",
			"部署 YAML 条目校验失败", map[string]any{"issues": issues})
		return
	}
	model := strings.TrimSpace(req.Model)
	framework := strings.TrimSpace(req.Framework)
	ucm := strings.TrimSpace(req.UCM)
	machineType := strings.TrimSpace(req.MachineType)

	entry := &store.DeployYamlEntry{
		// ID 先在 handler 生成：审计条目要按 entry_id 归属（否则创建审计挂不到对象上）。
		ID:    store.NewDeployYamlEntryID(time.Now()),
		Model: model, Framework: framework, UCM: ucm, MachineType: machineType,
		CreatedBy: Actor(ctx), UpdatedBy: Actor(ctx),
	}
	version := &store.DeployYamlVersion{Yaml: req.Yaml, Note: req.Note, CreatedBy: Actor(ctx)}
	err := s.st.InAuditedTx(ctx, s.auditEntry(r, actionDeployYamlCreated, objectTypeDeployYamlEntry, entry.ID,
		map[string]any{"model": model, "framework": framework, "ucm": ucm, "machine_type": machineType,
			"version": 1, "size_bytes": len(req.Yaml)}), func(tx pgx.Tx) error {
		if err := s.st.DeployYamls.Create(ctx, tx, entry); err != nil {
			return err
		}
		version.EntryID = entry.ID
		return s.st.DeployYamls.AppendVersion(ctx, tx, version)
	})
	if err != nil {
		s.failDeployYamlWrite(w, r, actionDeployYamlCreated, entry.ID, err)
		return
	}
	entry.LatestVersion = version.Version
	s.logger.Info("deploy yaml entry created", "id", entry.ID, "seq", entry.Seq,
		"model", entry.Model, "version", version.Version)
	writeJSON(w, http.StatusCreated, toDeployYamlEntryDTO(entry))
}

// handleUpdateDeployYaml 是 PATCH /api/v1/deploy-yamls/{entry_id}（operator+，200）：
// 只改元数据；yaml 版本不可改（要换 yaml 请追加新版本）。
func (s *Server) handleUpdateDeployYaml(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := deployYamlEntryID(r)
	if !ok {
		s.rejectValidation(w, r, actionDeployYamlUpdated, objectTypeDeployYamlEntry, "",
			"路径里的 entry_id 非法", map[string]any{"param": "entry_id"})
		return
	}
	var req deployYamlUpdateRequest
	raw, ok := s.decodeAdminJSONRaw(w, r, &req)
	if !ok {
		return
	}
	// yaml 版本不可改：请求体里带 yaml / note / version 一律 400（不能"静默忽略后回 200"——
	// Agent 以为改成功了，其实什么都没发生）。要换 yaml 请 POST /versions。
	if key := jsonHasAnyKey(raw, "yaml", "note", "version"); key != "" {
		s.rejectValidation(w, r, actionDeployYamlUpdated, objectTypeDeployYamlEntry, id,
			"部署 YAML 条目只允许改元数据", map[string]any{"issues": []map[string]any{{
				"path": key, "code": domain.IssueCodeUnsupported,
				"message": key + " 不可修改：yaml 版本追加式不可变，请 POST /deploy-yamls/{entry_id}/versions 追加新版本",
			}}})
		return
	}
	cur, err := s.st.DeployYamls.Get(ctx, nil, id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.rejectWrite(w, r, actionDeployYamlUpdated, objectTypeDeployYamlEntry, id,
				http.StatusNotFound, domain.CodeNotFound, "部署 YAML 条目不存在或已归档",
				map[string]any{"entry_id": id}, false)
			return
		}
		s.failErr(w, r, err)
		return
	}
	model, framework, ucm, machineType := cur.Model, cur.Framework, cur.UCM, cur.MachineType
	if req.Model != nil {
		model = *req.Model
	}
	if req.Framework != nil {
		framework = *req.Framework
	}
	if req.UCM != nil {
		ucm = *req.UCM
	}
	if req.MachineType != nil {
		machineType = *req.MachineType
	}
	if issues := validateDeployYamlMeta(model, framework, ucm, machineType); len(issues) > 0 {
		s.rejectValidation(w, r, actionDeployYamlUpdated, objectTypeDeployYamlEntry, id,
			"部署 YAML 条目校验失败", map[string]any{"issues": issues})
		return
	}
	next := &store.DeployYamlEntry{
		ID: id, Model: strings.TrimSpace(model), Framework: strings.TrimSpace(framework),
		UCM: strings.TrimSpace(ucm), MachineType: strings.TrimSpace(machineType),
		UpdatedBy: Actor(ctx),
	}
	err = s.st.InAuditedTx(ctx, s.auditEntry(r, actionDeployYamlUpdated, objectTypeDeployYamlEntry, id,
		map[string]any{"model": next.Model, "framework": next.Framework, "ucm": next.UCM,
			"machine_type": next.MachineType}), func(tx pgx.Tx) error {
		return s.st.DeployYamls.UpdateMeta(ctx, tx, next)
	})
	if err != nil {
		s.failDeployYamlWrite(w, r, actionDeployYamlUpdated, id, err)
		return
	}
	next.Seq, next.LatestVersion = cur.Seq, cur.LatestVersion
	next.CreatedBy, next.CreatedAt = cur.CreatedBy, cur.CreatedAt
	s.logger.Info("deploy yaml entry updated", "id", id, "model", next.Model)
	writeJSON(w, http.StatusOK, toDeployYamlEntryDTO(next))
}

// handleCreateDeployYamlVersion 是 POST /api/v1/deploy-yamls/{entry_id}/versions（operator+，201）：
// 追加一个不可变的新版本。
func (s *Server) handleCreateDeployYamlVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := deployYamlEntryID(r)
	if !ok {
		s.rejectValidation(w, r, actionDeployYamlVersionAdded, objectTypeDeployYamlEntry, "",
			"路径里的 entry_id 非法", map[string]any{"param": "entry_id"})
		return
	}
	var req deployYamlVersionCreateRequest
	if !s.decodeAdminJSON(w, r, &req) {
		return
	}
	issues := append(validateDeployYamlText(req.Yaml), validateDeployYamlNote(req.Note)...)
	if len(issues) > 0 {
		s.rejectValidation(w, r, actionDeployYamlVersionAdded, objectTypeDeployYamlEntry, id,
			"部署 YAML 版本校验失败", map[string]any{"issues": issues})
		return
	}
	version := &store.DeployYamlVersion{EntryID: id, Yaml: req.Yaml, Note: req.Note, CreatedBy: Actor(ctx)}
	// 版本号在事务里才确定（latest_version + 1），所以审计条目也放进同一个事务里组装：
	// 业务写成功 → 审计带上真实的 version / sha256；审计写失败 → 整体回滚（与 InAuditedTx 同一语义）。
	err := s.st.InTx(ctx, func(tx pgx.Tx) error {
		if err := s.st.DeployYamls.AppendVersion(ctx, tx, version); err != nil {
			return err
		}
		if err := s.st.AppendAuditTx(ctx, tx, s.auditEntry(r, actionDeployYamlVersionAdded,
			objectTypeDeployYamlEntry, id, map[string]any{
				"version": version.Version, "sha256": version.SHA256, "size_bytes": len(req.Yaml),
			})); err != nil {
			return fmt.Errorf("api: 审计写入失败，业务变更已回滚: %w: %w", domain.ErrTx, err)
		}
		return nil
	})
	if err != nil {
		s.failDeployYamlWrite(w, r, actionDeployYamlVersionAdded, id, err)
		return
	}
	s.logger.Info("deploy yaml version appended", "id", id, "version", version.Version,
		"sha256", version.SHA256)
	writeJSON(w, http.StatusCreated, toDeployYamlVersionDTO(version, true))
}

// handleArchiveDeployYaml 是 DELETE /api/v1/deploy-yamls/{entry_id}（operator+，204）：
// 归档（软删）——列表不再返回，行与全部版本保留。
func (s *Server) handleArchiveDeployYaml(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := deployYamlEntryID(r)
	if !ok {
		s.rejectValidation(w, r, actionDeployYamlArchived, objectTypeDeployYamlEntry, "",
			"路径里的 entry_id 非法", map[string]any{"param": "entry_id"})
		return
	}
	err := s.st.InAuditedTx(ctx, s.auditEntry(r, actionDeployYamlArchived, objectTypeDeployYamlEntry, id,
		map[string]any{"entry_id": id}), func(tx pgx.Tx) error {
		return s.st.DeployYamls.Archive(ctx, tx, id, Actor(ctx))
	})
	if err != nil {
		s.failDeployYamlWrite(w, r, actionDeployYamlArchived, id, err)
		return
	}
	s.logger.Info("deploy yaml entry archived", "id", id)
	w.WriteHeader(http.StatusNoContent)
}

// failDeployYamlWrite 把写路径的错误映射成统一响应（与 admin 写端点同一套）：
// 事务/审计失败 → 5xx（已回滚）；不存在 → 404；并发冲突 → 409；其它 → failErr + rejected 审计。
func (s *Server) failDeployYamlWrite(w http.ResponseWriter, r *http.Request, action, id string, err error) {
	switch {
	case errors.Is(err, domain.ErrTx):
		s.failAuditTx(w, r, action, objectTypeDeployYamlEntry, id, err)
	case errors.Is(err, domain.ErrNotFound):
		s.rejectWrite(w, r, action, objectTypeDeployYamlEntry, id,
			http.StatusNotFound, domain.CodeNotFound, "部署 YAML 条目不存在或已归档",
			map[string]any{"entry_id": id}, false)
	case errors.Is(err, domain.ErrConflict):
		s.rejectWrite(w, r, action, objectTypeDeployYamlEntry, id,
			http.StatusConflict, domain.CodeConflict, "部署 YAML 条目状态已变化，请重试",
			map[string]any{"entry_id": id}, true)
	default:
		s.failWriteErr(w, r, action, objectTypeDeployYamlEntry, id, err)
	}
}
