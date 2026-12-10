package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ucm-system/testplane/server/internal/imagereg"
)

// fakeImageCatalog 是 ImageCatalog 的假实现（记录调用并回放预设结果）。
type fakeImageCatalog struct {
	tree    imagereg.TreeResult
	tags    imagereg.TagsResult
	treeErr error
	tagsErr error
	host    string

	treeCalls int
	tagCalls  int
	lastLimit int
	lastPage  int
}

func (f *fakeImageCatalog) Tree(ctx context.Context, keyword string, limit int) (imagereg.TreeResult, error) {
	f.treeCalls++
	f.lastLimit = limit
	return f.tree, f.treeErr
}

func (f *fakeImageCatalog) Tags(ctx context.Context, image string, page int) (imagereg.TagsResult, error) {
	f.tagCalls++
	f.lastPage = page
	return f.tags, f.tagsErr
}

func (f *fakeImageCatalog) Host() string { return f.host }

func TestListImages_NotConfigured(t *testing.T) {
	e := newAdminTestEnvWith(t, nil) // 不注入 ImageCatalog
	rec := e.do(http.MethodGet, "/api/v1/images", "", "viewer")
	got := requireStatus(t, rec, http.StatusOK)
	if got["available"] != false || got["reason"] != "registry_not_configured" {
		t.Fatalf("未配置应 available:false + registry_not_configured: %v", got)
	}

	// 标签端点同样降级（但仍先校验必填参数）。
	rec = e.do(http.MethodGet, "/api/v1/images/tags", "", "viewer")
	requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")

	rec = e.do(http.MethodGet, "/api/v1/images/tags?image=p/r", "", "viewer")
	got = requireStatus(t, rec, http.StatusOK)
	if got["available"] != false {
		t.Fatalf("未配置时标签端点应降级: %v", got)
	}
}

func TestListImages_Tree(t *testing.T) {
	fake := &fakeImageCatalog{
		host: "https://harbor.example.com",
		tree: imagereg.TreeResult{
			Nodes: []imagereg.Node{
				{Key: "flash_stor", Title: "flash_stor", Type: imagereg.NodeNamespace, Children: []imagereg.Node{
					{Key: "flash_stor/vllm-ascend", Title: "vllm-ascend", Type: imagereg.NodeImage,
						Image: "flash_stor/vllm-ascend", IsLeaf: true},
				}},
			},
			Total:     1,
			Limit:     200,
			Truncated: false,
			Excluded:  4,
			ProbedAt:  time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
		},
	}
	e := newAdminTestEnvWith(t, func(d *Deps) { d.ImageCatalog = fake })

	rec := e.do(http.MethodGet, "/api/v1/images?keyword=vllm", "", "viewer")
	got := requireStatus(t, rec, http.StatusOK)
	if got["available"] != true || got["registry"] != "https://harbor.example.com" {
		t.Fatalf("应 available:true + registry 回显: %v", got)
	}
	nodes, _ := got["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("应有 1 个顶层节点: %v", got["nodes"])
	}
	if got["truncated"] != false {
		t.Fatalf("truncated 应为 false: %v", got["truncated"])
	}
	if got["excluded_count"] != float64(4) {
		t.Fatalf("excluded_count 应回显 4: %v", got["excluded_count"])
	}
	if fake.lastLimit != imageTreeDefaultLimit {
		t.Fatalf("缺省 limit 应为 %d, got %d", imageTreeDefaultLimit, fake.lastLimit)
	}

	// limit 边界：非法 → 400；超上限 → 400；合法 → 透传。
	rec = e.do(http.MethodGet, "/api/v1/images?limit=abc", "", "viewer")
	requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
	rec = e.do(http.MethodGet, "/api/v1/images?limit=0", "", "viewer")
	requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
	rec = e.do(http.MethodGet, "/api/v1/images?limit=99999", "", "viewer")
	requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
	rec = e.do(http.MethodGet, "/api/v1/images?limit=50", "", "viewer")
	requireStatus(t, rec, http.StatusOK)
	if fake.lastLimit != 50 {
		t.Fatalf("limit 应透传 50, got %d", fake.lastLimit)
	}
}

func TestListImages_DegradesOnUpstreamError(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"auth", imagereg.ErrUnauthorized, "auth_failed"},
		{"tls", imagereg.ErrTLS, "tls_error"},
		{"network", imagereg.ErrNetwork, "unreachable"},
		{"timeout", imagereg.ErrTimeout, "unreachable"},
		{"upstream", imagereg.ErrUpstream, "upstream_error"},
		{"bad response", imagereg.ErrBadResponse, "upstream_error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newAdminTestEnvWith(t, func(d *Deps) {
				d.ImageCatalog = &fakeImageCatalog{treeErr: c.err, tagsErr: c.err, host: "https://harbor.example.com"}
			})
			rec := e.do(http.MethodGet, "/api/v1/images", "", "viewer")
			got := requireStatus(t, rec, http.StatusOK)
			if got["available"] != false || got["reason"] != c.reason {
				t.Fatalf("应降级 %s: %v", c.reason, got)
			}
			// 降级应答里不能带 registry / nodes 等正常字段。
			if _, ok := got["nodes"]; ok {
				t.Fatalf("降级应答不应带 nodes: %v", got)
			}
		})
	}
}

func TestListImageTags(t *testing.T) {
	fake := &fakeImageCatalog{
		host: "https://harbor.example.com",
		tags: imagereg.TagsResult{
			Tags:     []string{"v0.30.0-ucm-0.9.1", "latest"},
			NextPage: 2,
			ProbedAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
		},
	}
	e := newAdminTestEnvWith(t, func(d *Deps) { d.ImageCatalog = fake })

	// 缺 image → 400。
	rec := e.do(http.MethodGet, "/api/v1/images/tags", "", "viewer")
	body := requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")
	if detailOf(t, body)["field"] != "image" {
		t.Fatalf("detail.field 应为 image: %v", body["detail"])
	}

	// 非法 page → 400。
	rec = e.do(http.MethodGet, "/api/v1/images/tags?image=p/r&page=0", "", "viewer")
	requireError(t, rec, http.StatusBadRequest, "VALIDATION_ERROR")

	rec = e.do(http.MethodGet, "/api/v1/images/tags?image=flash_stor/vllm-ascend", "", "viewer")
	got := requireStatus(t, rec, http.StatusOK)
	if got["available"] != true || got["image"] != "flash_stor/vllm-ascend" {
		t.Fatalf("应答不符: %v", got)
	}
	tags, _ := got["tags"].([]any)
	if len(tags) != 2 || tags[0] != "v0.30.0-ucm-0.9.1" {
		t.Fatalf("标签不符: %v", got["tags"])
	}
	if got["next_page"] != float64(2) {
		t.Fatalf("next_page 应为 2: %v", got["next_page"])
	}
	if fake.lastPage != 1 {
		t.Fatalf("缺省 page 应为 1, got %d", fake.lastPage)
	}

	// 没有下一页时不回 next_page。
	fake.tags = imagereg.TagsResult{Tags: []string{"v1"}, NextPage: 0, ProbedAt: time.Now().UTC()}
	rec = e.do(http.MethodGet, "/api/v1/images/tags?image=p/r&page=3", "", "viewer")
	got = requireStatus(t, rec, http.StatusOK)
	if _, ok := got["next_page"]; ok {
		t.Fatalf("无下一页时不应回 next_page: %v", got)
	}
	if fake.lastPage != 3 {
		t.Fatalf("page 应透传 3, got %d", fake.lastPage)
	}
}
