package api

// 部署 YAML 库集成测试（D-89；真 PG）。
//
// 覆盖：建条目（带首版 yaml）→ 列表 / 详情 / 单版本 → 追加版本（历史版本不可变）→
// 改元数据 → 校验 400 → 归档（列表消失、详情与版本 404、序号不复用）→ 审计；
// RBAC 另用 oidc 环境（dev 模式恒 admin，验不了 viewer 403）。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/store"
)

const deployYamlV1 = "service:\n  role: engine\n  type: ClusterIP\n  port: 80\nroles:\n  - name: engine\n    http:\n      ports: [8000]\n"
const deployYamlV2 = "service:\n  role: engine\n  type: ClusterIP\n  port: 80\nroles:\n  - name: engine\n    http:\n      ports: [8001]\n"

func deployYamlCreateBody(model, yaml, note string) string {
	return fmt.Sprintf(`{"model":%q,"framework":"vllm-ascend","ucm":"v0.20.0","machine_type":"A2 双机混部","yaml":%q,"note":%q}`,
		model, yaml, note)
}

// TestDeployYamls_LifecycleAndAudit 覆盖 7 个端点的正向闭环 + 审计 + 序号稳定。
func TestDeployYamls_LifecycleAndAudit(t *testing.T) {
	e := newAdminTestEnv(t)
	model := uniqueAdminName("GLM5.3")

	// 建条目（带首版 yaml → v1）。
	rec := e.do(http.MethodPost, "/api/v1/deploy-yamls", deployYamlCreateBody(model, deployYamlV1, "首版"), "ops")
	created := requireStatus(t, rec, http.StatusCreated)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("响应缺少 id: %v", created)
	}
	if created["latest_version"] != float64(1) || created["version_count"] != float64(1) {
		t.Fatalf("首版应为 v1: %v", created)
	}
	seq := created["seq"].(float64)
	if seq < 1 {
		t.Fatalf("seq 应 ≥1: %v", created)
	}

	// 列表（viewer 可读）能看到，按序号升序。
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls", "", "viewer")
	list := requireStatus(t, rec, http.StatusOK)
	items, _ := list["items"].([]any)
	found := false
	for _, it := range items {
		m := it.(map[string]any)
		if m["id"] == id {
			found = true
			if m["model"] != model || m["framework"] != "vllm-ascend" || m["machine_type"] != "A2 双机混部" {
				t.Fatalf("列表字段不对: %v", m)
			}
		}
	}
	if !found {
		t.Fatalf("列表缺少 %s: %v", id, items)
	}

	// 详情：条目 + 版本元数据（不含 yaml 正文）。
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id, "", "viewer")
	detail := requireStatus(t, rec, http.StatusOK)
	versions, _ := detail["versions"].([]any)
	if len(versions) != 1 {
		t.Fatalf("详情应回 1 个版本: %v", detail)
	}
	v1Meta := versions[0].(map[string]any)
	if _, has := v1Meta["yaml"]; has {
		t.Fatalf("详情里的版本列表不应带 yaml 正文: %v", v1Meta)
	}
	if sha, _ := v1Meta["sha256"].(string); len(sha) != 64 {
		t.Fatalf("sha256 应是 64 位 hex: %v", v1Meta)
	}

	// 单版本：回 yaml 原文。
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id+"/versions/1", "", "viewer")
	v1 := requireStatus(t, rec, http.StatusOK)
	if v1["yaml"] != deployYamlV1 {
		t.Fatalf("v1 原文不对: %v", v1["yaml"])
	}

	// 追加 v2（不可变：v1 原文不变、版本号递增）。
	rec = e.do(http.MethodPost, "/api/v1/deploy-yamls/"+id+"/versions",
		fmt.Sprintf(`{"yaml":%q,"note":"换端口"}`, deployYamlV2), "ops")
	v2 := requireStatus(t, rec, http.StatusCreated)
	if v2["version"] != float64(2) || v2["yaml"] != deployYamlV2 {
		t.Fatalf("v2 不对: %v", v2)
	}
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id+"/versions/1", "", "viewer")
	v1Again := requireStatus(t, rec, http.StatusOK)
	if v1Again["yaml"] != deployYamlV1 {
		t.Fatal("追加版本后 v1 原文被改写（版本必须不可变）")
	}
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id+"/versions/3", "", "viewer")
	requireError(t, rec, http.StatusNotFound, "NOT_FOUND")

	// 改元数据（yaml 不可改）。
	rec = e.do(http.MethodPatch, "/api/v1/deploy-yamls/"+id,
		`{"machine_type":"A2 单机 8 卡","ucm":"v0.21.0"}`, "ops")
	updated := requireStatus(t, rec, http.StatusOK)
	if updated["machine_type"] != "A2 单机 8 卡" || updated["ucm"] != "v0.21.0" {
		t.Fatalf("PATCH 未生效: %v", updated)
	}
	if updated["latest_version"] != float64(2) {
		t.Fatalf("PATCH 不应动版本: %v", updated)
	}

	// 归档：列表不再返回，详情与版本 404，再归档 404。
	rec = e.do(http.MethodDelete, "/api/v1/deploy-yamls/"+id, "", "ops")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE status = %d，期望 204\nbody=%s", rec.Code, rec.Body.String())
	}
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls", "", "viewer")
	list = requireStatus(t, rec, http.StatusOK)
	items, _ = list["items"].([]any)
	for _, it := range items {
		if it.(map[string]any)["id"] == id {
			t.Fatalf("归档后不应出现在列表: %v", it)
		}
	}
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id, "", "viewer")
	requireError(t, rec, http.StatusNotFound, "NOT_FOUND")
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id+"/versions/1", "", "viewer")
	requireError(t, rec, http.StatusNotFound, "NOT_FOUND")
	rec = e.do(http.MethodDelete, "/api/v1/deploy-yamls/"+id, "", "ops")
	requireError(t, rec, http.StatusNotFound, "NOT_FOUND")

	// 序号稳定：归档不回收序号，新条目取 max+1。
	rec = e.do(http.MethodPost, "/api/v1/deploy-yamls", deployYamlCreateBody(uniqueAdminName("GLM5.3"), deployYamlV1, ""), "ops")
	next := requireStatus(t, rec, http.StatusCreated)
	if next["seq"].(float64) <= seq {
		t.Fatalf("归档后序号被复用：next=%v prev=%v", next["seq"], seq)
	}

	// 审计：四个写动作各记一条 ok。
	var actions []string
	sawVersion := false
	for _, a := range e.auditRows(store.AuditFilter{ObjectType: objectTypeDeployYamlEntry, ObjectID: id}) {
		actions = append(actions, a.Action)
		// 追加版本的审计要能回答「加的是第几版」（版本号在事务里才确定）。
		if a.Action == actionDeployYamlVersionAdded {
			var detail map[string]any
			if err := json.Unmarshal(a.Detail, &detail); err == nil && detail["version"] == float64(2) {
				sawVersion = true
			}
		}
	}
	joined := strings.Join(actions, ",")
	for _, want := range []string{
		actionDeployYamlCreated, actionDeployYamlVersionAdded,
		actionDeployYamlUpdated, actionDeployYamlArchived,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("审计缺 %s（实际 %s）", want, joined)
		}
	}
	if !sawVersion {
		t.Fatal("deploy_yaml_version_added 审计应带 version=2")
	}
}

// TestDeployYamls_Validation 覆盖 400：元数据必填、yaml 语法错误、yaml 超限、备注超长。
func TestDeployYamls_Validation(t *testing.T) {
	e := newAdminTestEnv(t)

	cases := []struct {
		label string
		body  string
		path  string
		code  string
	}{
		{"model 为空", `{"model":"  ","framework":"vllm-ascend","ucm":"v0.20.0","machine_type":"A2","yaml":"service: {role: engine}"}`, "model", "REQUIRED"},
		{"yaml 为空", `{"model":"m1","framework":"vllm-ascend","ucm":"v0.20.0","machine_type":"A2","yaml":"   "}`, "yaml", "REQUIRED"},
		{"yaml 语法错误", `{"model":"m2","framework":"vllm-ascend","ucm":"v0.20.0","machine_type":"A2","yaml":"service: {role: engine"}`, "yaml", "INPUT_SYNTAX"},
		{"yaml 超 100KiB", fmt.Sprintf(`{"model":"m3","framework":"vllm-ascend","ucm":"v0.20.0","machine_type":"A2","yaml":%q}`,
			strings.Repeat("a", 100*1024+1)), "yaml", "INPUT_TOO_LARGE"},
		{"note 超长", fmt.Sprintf(`{"model":"m4","framework":"vllm-ascend","ucm":"v0.20.0","machine_type":"A2","yaml":"service: {role: engine}","note":%q}`,
			strings.Repeat("n", 501)), "note", "TOO_LONG"},
		{"model 超 200 字节", fmt.Sprintf(`{"model":%q,"framework":"vllm-ascend","ucm":"v0.20.0","machine_type":"A2","yaml":"service: {role: engine}"}`,
			strings.Repeat("m", 201)), "model", "TOO_LONG"},
	}
	for _, c := range cases {
		rec := e.do(http.MethodPost, "/api/v1/deploy-yamls", c.body, "ops")
		body := requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
		detail := detailOf(t, body)
		issues, _ := detail["issues"].([]any)
		if len(issues) == 0 {
			t.Fatalf("%s: 400 但没有 detail.issues: %v", c.label, body)
		}
		ok := false
		for _, it := range issues {
			m, _ := it.(map[string]any)
			if m["path"] == c.path && m["code"] == c.code {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("%s: 期望 issue path=%s code=%s，实际 %v", c.label, c.path, c.code, issues)
		}
	}

	// 失败也记审计（result=rejected）。
	rows := e.auditRows(store.AuditFilter{Action: actionDeployYamlCreated, ObjectType: objectTypeDeployYamlEntry})
	rejected := 0
	for _, row := range rows {
		var detail map[string]any
		if err := json.Unmarshal(row.Detail, &detail); err == nil && detail["result"] == "rejected" {
			rejected++
		}
	}
	if rejected < len(cases) {
		t.Fatalf("校验失败应各记一条 rejected 审计：rejected=%d cases=%d", rejected, len(cases))
	}

	// 追加版本同样校验 yaml。
	rec := e.do(http.MethodPost, "/api/v1/deploy-yamls", deployYamlCreateBody(uniqueAdminName("ok"), deployYamlV1, ""), "ops")
	created := requireStatus(t, rec, http.StatusCreated)
	id := created["id"].(string)
	rec = e.do(http.MethodPost, "/api/v1/deploy-yamls/"+id+"/versions", `{"yaml":"roles: ["}`, "ops")
	requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
	// 路径参数非法。
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id+"/versions/abc", "", "ops")
	requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")

	// PATCH 只改元数据：请求体带 yaml / note / version 一律 400（不能静默忽略后回 200）。
	for _, body := range []string{`{"yaml":"service: {role: engine}"}`, `{"note":"x"}`, `{"version":2}`} {
		rec = e.do(http.MethodPatch, "/api/v1/deploy-yamls/"+id, body, "ops")
		body := requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
		issues, _ := detailOf(t, body)["issues"].([]any)
		ok := false
		for _, it := range issues {
			if m, _ := it.(map[string]any); m["code"] == "UNSUPPORTED" {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("PATCH %s 应 400 UNSUPPORTED: %v", body, issues)
		}
	}
	// 元数据确实没被动过。
	rec = e.do(http.MethodGet, "/api/v1/deploy-yamls/"+id, "", "ops")
	if got := requireStatus(t, rec, http.StatusOK)["entry"].(map[string]any); got["latest_version"] != float64(1) {
		t.Fatalf("PATCH 被拒后版本不应变化: %v", got)
	}
}

// TestDeployYamls_RBAC 钉住 07 §2.3：读 viewer+、写 operator+（oidc 环境，dev 恒 admin 验不了）。
func TestDeployYamls_RBAC(t *testing.T) {
	idp := newFakeIdP(t, "testplane")
	srv, _, cleanup := oidcTestServer(t, idp)
	defer cleanup()

	token := func(groups []string, sub string) string {
		return idp.signToken(map[string]any{
			"iss": idp.base(), "sub": sub, "aud": idp.client,
			"groups": groups,
			"exp":    time.Now().Add(5 * time.Minute).Unix(),
		})
	}
	operator := token([]string{"tp-ops"}, "ops-bob")
	viewer := token([]string{"tp-viewers"}, "view-carol")

	do := func(method, path, body, bearer string) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rdr)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// viewer 可读列表。
	rec := do(http.MethodGet, "/api/v1/deploy-yamls", "", viewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer GET /deploy-yamls 应 200，得到 %d\nbody=%s", rec.Code, rec.Body.String())
	}

	// viewer 一切写操作 403。
	writeCases := []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/deploy-yamls", deployYamlCreateBody("rbac-m", deployYamlV1, "")},
		{http.MethodPatch, "/api/v1/deploy-yamls/dye_x", `{"model":"x"}`},
		{http.MethodPost, "/api/v1/deploy-yamls/dye_x/versions", fmt.Sprintf(`{"yaml":%q}`, deployYamlV1)},
		{http.MethodDelete, "/api/v1/deploy-yamls/dye_x", ""},
	}
	for _, c := range writeCases {
		rec := do(c.method, c.path, c.body, viewer)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("viewer %s %s 应 403，得到 %d\nbody=%s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	// operator 可写；写完 viewer 也能读到（含单版本原文）。
	rec = do(http.MethodPost, "/api/v1/deploy-yamls", deployYamlCreateBody("rbac-m", deployYamlV1, ""), operator)
	if rec.Code != http.StatusCreated {
		t.Fatalf("operator POST /deploy-yamls 应 201，得到 %d\nbody=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("解析创建响应失败: %v body=%s", err, rec.Body.String())
	}
	rec = do(http.MethodGet, "/api/v1/deploy-yamls/"+created.ID+"/versions/1", "", viewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer GET 单版本应 200，得到 %d\nbody=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "role: engine") {
		t.Fatalf("单版本响应应含 yaml 原文: %s", rec.Body.String())
	}
}
