package imagereg

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newTestClient 起一个假 Harbor，返回客户端与关闭函数。
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, func()) {
	t.Helper()
	srv := httptest.NewServer(h)
	c, err := NewClient(Options{BaseURL: srv.URL, Username: "robot", Password: "secret", Timeout: 5 * time.Second})
	if err != nil {
		srv.Close()
		t.Fatalf("NewClient: %v", err)
	}
	return c, srv.Close
}

func TestRepositoriesPaginatesFiltersAndDedupes(t *testing.T) {
	var gotAuth string
	var pages []string
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if !strings.HasPrefix(r.URL.Path, "/api/v2.0/repositories") {
			t.Errorf("意外路径 %s", r.URL.Path)
		}
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		w.Header().Set("Content-Type", "application/json")
		switch page {
		case "1":
			// 第 1 页满页（100 条），其中 2 条命中关键字、1 条重复。
			items := make([]map[string]any, 0, 100)
			items = append(items,
				map[string]any{"name": "flash_stor/vllm-ascend", "description": "推理镜像"},
				map[string]any{"repository_name": "team/base/cuda", "description": ""},
				map[string]any{"name": "flash_stor/vllm-ascend", "description": "重复项"},
			)
			for i := len(items); i < 100; i++ {
				items = append(items, map[string]any{"name": fmt.Sprintf("other/repo-%d", i)})
			}
			_ = json.NewEncoder(w).Encode(items)
		default:
			// 第 2 页不足一页 = 末页。
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "flash_stor/vllm-ascend-dup", "description": ""},
				{"name": "misc/other", "description": ""},
			})
		}
	})
	defer closeFn()

	repos, truncated, err := c.Repositories(context.Background(), "VLLM", 10)
	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if truncated {
		t.Fatalf("未命中 limit 不应截断")
	}
	if len(repos) != 2 {
		t.Fatalf("关键字过滤 + 去重后应剩 2 条, got %d: %+v", len(repos), repos)
	}
	if repos[0].Name != "flash_stor/vllm-ascend" || repos[1].Name != "flash_stor/vllm-ascend-dup" {
		t.Fatalf("结果不符: %+v", repos)
	}
	if len(pages) != 2 {
		t.Fatalf("应翻两页, got %v", pages)
	}
	if !strings.HasPrefix(gotAuth, "Basic ") {
		t.Fatalf("应带 Basic 凭据, got %q", gotAuth)
	}
}

func TestRepositoriesTruncatesAtLimit(t *testing.T) {
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		items := make([]map[string]any, 0, 100)
		for i := 0; i < 100; i++ {
			items = append(items, map[string]any{"name": fmt.Sprintf("p/repo-%d", i)})
		}
		_ = json.NewEncoder(w).Encode(items)
	})
	defer closeFn()

	repos, truncated, err := c.Repositories(context.Background(), "", 5)
	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if len(repos) != 5 || !truncated {
		t.Fatalf("命中 limit 应截断: len=%d truncated=%v", len(repos), truncated)
	}
}

func TestRepositoriesFallsBackToSearch(t *testing.T) {
	var searchHit bool
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v2.0/repositories"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errors":[{"code":"NOT_IMPLEMENTED"}]}`))
		case r.URL.Path == "/api/v2.0/search":
			searchHit = true
			if got := r.URL.Query().Get("q"); got != "vllm" {
				t.Errorf("search q = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"repository": []map[string]any{{"name": "flash_stor/vllm-ascend"}},
			})
		default:
			t.Errorf("意外路径 %s", r.URL.Path)
		}
	})
	defer closeFn()

	repos, truncated, err := c.Repositories(context.Background(), "vllm", 10)
	if err != nil {
		t.Fatalf("应回退 search: %v", err)
	}
	if !searchHit || len(repos) != 1 || truncated {
		t.Fatalf("search 兜底不符: hit=%v repos=%+v truncated=%v", searchHit, repos, truncated)
	}
}

func TestTagsPaginatesAndEscapes(t *testing.T) {
	var gotPath, gotQuery string
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		gotQuery = r.URL.RawQuery
		items := make([]map[string]any, 0, pageSize)
		items = append(items, map[string]any{"tags": []map[string]any{{"name": "v1"}, {"name": "v1"}}})
		for i := len(items); i < pageSize; i++ {
			items = append(items, map[string]any{"tags": []map[string]any{{"name": fmt.Sprintf("t%d", i)}}})
		}
		_ = json.NewEncoder(w).Encode(items)
	})
	defer closeFn()

	tags, next, err := c.Tags(context.Background(), "flash_stor/vllm-ascend", 2)
	if err != nil {
		t.Fatalf("Tags: %v", err)
	}
	if next != 3 {
		t.Fatalf("满页应有下一页 3, got %d", next)
	}
	if len(tags) != pageSize || tags[0] != "v1" {
		t.Fatalf("标签去重/数量不符: len=%d first=%q", len(tags), tags[0])
	}
	if !strings.Contains(gotPath, "/api/v2.0/projects/flash_stor/repositories/vllm-ascend/artifacts") {
		t.Fatalf("路径不符: %s", gotPath)
	}
	if !strings.Contains(gotQuery, "with_tag=true") || !strings.Contains(gotQuery, "page=2") {
		t.Fatalf("查询参数不符: %s", gotQuery)
	}
}

func TestTagsRejectsBareImageName(t *testing.T) {
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("不该发请求: %s", r.URL.Path)
	})
	defer closeFn()

	if _, _, err := c.Tags(context.Background(), "nginx", 1); err == nil {
		t.Fatalf("裸镜像名应被拒绝")
	}
}

func TestTagsMapsStatusToSentinel(t *testing.T) {
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"message":"unauthorized"}]}`))
	})
	defer closeFn()

	_, _, err := c.Tags(context.Background(), "p/r", 1)
	if err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("401 应映射 ErrUnauthorized: %v", err)
	}
}

func TestBuildRepositoryTreeNestsAndSorts(t *testing.T) {
	nodes := BuildRepositoryTree([]Repository{
		{Name: "team/base/cuda"},
		{Name: "flash_stor/vllm-ascend"},
		{Name: "team/base/cuda"}, // 重复
		{Name: "  "},             // 空名忽略
	})
	if len(nodes) != 2 {
		t.Fatalf("顶层应 2 个节点, got %d: %+v", len(nodes), nodes)
	}
	// 排序按 key：flash_stor < team
	if nodes[0].Key != "flash_stor" || nodes[0].Type != NodeNamespace || nodes[0].IsLeaf {
		t.Fatalf("首节点应为 namespace: %+v", nodes[0])
	}
	leaf := nodes[0].Children[0]
	if !leaf.IsLeaf || leaf.Type != NodeImage || leaf.Image != "flash_stor/vllm-ascend" {
		t.Fatalf("叶子不符: %+v", leaf)
	}
	team := nodes[1]
	if team.Key != "team" || len(team.Children) != 1 {
		t.Fatalf("team 目录不符: %+v", team)
	}
	base := team.Children[0]
	if base.Key != "team/base" || len(base.Children) != 1 {
		t.Fatalf("嵌套目录不符: %+v", base)
	}
	if base.Children[0].Image != "team/base/cuda" {
		t.Fatalf("三层镜像叶子不符: %+v", base.Children[0])
	}
}

func TestCatalogCachesAndSingleFlights(t *testing.T) {
	var hits int
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "p/r"}})
	})
	defer closeFn()

	cat := NewCatalog(c, time.Minute, nil)
	for i := 0; i < 3; i++ {
		res, err := cat.Tree(context.Background(), "", 10)
		if err != nil {
			t.Fatalf("Tree: %v", err)
		}
		if res.Total != 1 || len(res.Nodes) != 1 {
			t.Fatalf("结果不符: %+v", res)
		}
	}
	if hits != 1 {
		t.Fatalf("TTL 内应只打一次 Harbor, hits=%d", hits)
	}

	// TTL 过期后重新打。
	cat.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if _, err := cat.Tree(context.Background(), "", 10); err != nil {
		t.Fatalf("Tree(过期): %v", err)
	}
	if hits != 2 {
		t.Fatalf("TTL 过期应重打, hits=%d", hits)
	}
}

func TestCatalogDoesNotCacheFailures(t *testing.T) {
	var hits int
	c, closeFn := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "p/r"}})
	})
	defer closeFn()

	cat := NewCatalog(c, time.Minute, nil)
	if _, err := cat.Tree(context.Background(), "", 10); err == nil {
		t.Fatalf("首次应失败")
	}
	res, err := cat.Tree(context.Background(), "", 10)
	if err != nil {
		t.Fatalf("失败不应缓存: %v", err)
	}
	if res.Total != 1 || hits != 2 {
		t.Fatalf("重试不符: res=%+v hits=%d", res, hits)
	}
}
