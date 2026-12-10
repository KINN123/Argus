package imagereg

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// TreeResult 是一次仓库树列举的结果。ProbedAt 既是新鲜度展示也是缓存时间戳
// （缓存命中时可能早于本次请求）。
type TreeResult struct {
	Nodes     []Node
	Total     int
	Limit     int
	Truncated bool
	// Excluded 是被排除规则隐藏的仓库数（#299：构建缓存仓库），供前端提示。
	Excluded int
	ProbedAt time.Time
}

// TagsResult 是一次标签分页的结果。NextPage 为 0 表示没有下一页。
type TagsResult struct {
	Tags     []string
	NextPage int
	ProbedAt time.Time
}

// Catalog 在客户端之上加 TTL 缓存 + 单飞：镜像仓很少变化，同 (keyword, limit) /
// (image, page) 短时间内的重复请求不打 Harbor。失败**不缓存**（下次请求重试）。
type Catalog struct {
	client *Client
	ttl    time.Duration
	logger *slog.Logger
	now    func() time.Time

	mu        sync.Mutex
	treeCache map[string]TreeResult
	tagCache  map[string]TagsResult
	inflight  map[string]*call
}

// call 是同 key 的并发请求共享物（单飞：只打一次 Harbor）。
type call struct {
	done chan struct{}
	val  any
	err  error
}

// NewCatalog 构造目录。ttl ≤ 0 用 5m；logger 为 nil 用 slog.Default()。
func NewCatalog(client *Client, ttl time.Duration, logger *slog.Logger) *Catalog {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Catalog{
		client:    client,
		ttl:       ttl,
		logger:    logger,
		now:       time.Now,
		treeCache: map[string]TreeResult{},
		tagCache:  map[string]TagsResult{},
		inflight:  map[string]*call{},
	}
}

// Host 透出 registry host（供 API 层回显，不含凭据）。
func (c *Catalog) Host() string { return c.client.Host() }

// Tree 返回仓库树（关键字子串过滤 + limit 截断）。
func (c *Catalog) Tree(ctx context.Context, keyword string, limit int) (TreeResult, error) {
	key := fmt.Sprintf("tree|%s|%d", keyword, limit)

	c.mu.Lock()
	if hit, ok := c.treeCache[key]; ok && c.now().Sub(hit.ProbedAt) < c.ttl {
		c.mu.Unlock()
		return hit, nil
	}
	c.mu.Unlock()

	v, err := c.single(ctx, key, func(ctx context.Context) (any, error) {
		repos, err := c.client.Repositories(ctx, keyword, limit)
		if err != nil {
			return nil, err
		}
		res := TreeResult{
			Nodes:     BuildRepositoryTree(repos.Repositories),
			Total:     len(repos.Repositories),
			Limit:     limit,
			Truncated: repos.Truncated,
			Excluded:  repos.Excluded,
			ProbedAt:  c.now().UTC(),
		}
		c.mu.Lock()
		c.treeCache[key] = res
		c.mu.Unlock()
		return res, nil
	})
	if err != nil {
		return TreeResult{}, err
	}
	return v.(TreeResult), nil
}

// Tags 返回某镜像某一页的标签。
func (c *Catalog) Tags(ctx context.Context, image string, page int) (TagsResult, error) {
	key := fmt.Sprintf("tags|%s|%d", image, page)

	c.mu.Lock()
	if hit, ok := c.tagCache[key]; ok && c.now().Sub(hit.ProbedAt) < c.ttl {
		c.mu.Unlock()
		return hit, nil
	}
	c.mu.Unlock()

	v, err := c.single(ctx, key, func(ctx context.Context) (any, error) {
		tags, next, err := c.client.Tags(ctx, image, page)
		if err != nil {
			return nil, err
		}
		res := TagsResult{Tags: tags, NextPage: next, ProbedAt: c.now().UTC()}
		c.mu.Lock()
		c.tagCache[key] = res
		c.mu.Unlock()
		return res, nil
	})
	if err != nil {
		return TagsResult{}, err
	}
	return v.(TagsResult), nil
}

// single 是单飞：同 key 并发只跑一次 fn，其余等待同一结果（ctx 取消可提前退出）。
func (c *Catalog) single(ctx context.Context, key string, fn func(context.Context) (any, error)) (any, error) {
	c.mu.Lock()
	if existing, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-existing.done:
			return existing.val, existing.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cur := &call{done: make(chan struct{})}
	c.inflight[key] = cur
	c.mu.Unlock()

	val, err := fn(ctx)

	c.mu.Lock()
	delete(c.inflight, key)
	c.mu.Unlock()

	// 先赋值再关 done：等待方醒来时结果必须已经可见。
	cur.val, cur.err = val, err
	close(cur.done)
	return val, err
}
