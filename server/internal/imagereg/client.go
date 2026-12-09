// Package imagereg 是镜像仓库（Harbor）的**只读**客户端与目录缓存（D-90）。
//
// 它服务 Web 提交页的镜像选择器：`GET /api/v1/images`（仓库树）与
// `GET /api/v1/images/tags`（标签分页）。边界：
//   - **只读**：只列仓库与标签，不推不拉不删；平台不托管镜像、不校验镜像存在性；
//   - **凭据只在服务端**：Basic auth（robot account 或用户名密码）由 argusd 从 env /
//     K8s Secret 注入，绝不经浏览器、也不进平台的 `secrets` 表（§12.4 红线）；
//   - **降级即数据**：未配置 / 鉴权失败 / TLS / 不可达 / 上游错误一律由 API 层回
//     200 + `available:false` + `reason`，前端退回手填，绝不挡提交。
//
// Harbor API（v2.0）：
//   - 仓库列表  GET /api/v2.0/repositories?page=&page_size=
//   - 标签列表  GET /api/v2.0/projects/{project}/repositories/{repo}/artifacts?with_tag=true&q=tags=*
//   - 兜底搜索  GET /api/v2.0/search?q=（老版本全局仓库接口不可用且给了关键字时）
package imagereg

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// 错误分类（必须可 errors.Is 断言；API 层据此映射 available:false 的 reason）。
var (
	ErrUnauthorized = errors.New("imagereg: unauthorized (401)")
	ErrForbidden    = errors.New("imagereg: forbidden (403)")
	ErrNotFound     = errors.New("imagereg: not found (404)")
	ErrTLS          = errors.New("imagereg: TLS 证书校验失败")
	ErrTimeout      = errors.New("imagereg: 请求超时")
	ErrNetwork      = errors.New("imagereg: 网络错误")
	ErrUpstream     = errors.New("imagereg: 上游错误 (5xx)")
	ErrBadResponse  = errors.New("imagereg: 响应异常")
)

// StatusError 携带 HTTP 状态与响应片段；errors.Is 可以匹配上面的哨兵。
// 原始响应体只截断保留一小段（排障够用，不放大日志；且**不含**凭据）。
type StatusError struct {
	Status int
	Body   string
	err    error
}

func (e *StatusError) Error() string {
	if e.Status == 0 {
		return e.err.Error()
	}
	return fmt.Sprintf("%s: HTTP %d%s", e.err.Error(), e.Status, bodySuffix(e.Body))
}

func (e *StatusError) Unwrap() error { return e.err }

func bodySuffix(body string) string {
	if body == "" {
		return ""
	}
	return " body=" + body
}

func statusErr(sentinel error, status int, body string) error {
	return &StatusError{Status: status, Body: truncateBody(body), err: sentinel}
}

func truncateBody(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 512 {
		return s
	}
	return s[:512] + "…"
}

// Repository 是 Harbor 仓库列表的一项（name 是含 project 的完整仓库名）。
type Repository struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Options 是客户端构造参数。
type Options struct {
	// BaseURL 例如 https://harbor.example.com，末尾斜杠自行裁剪。
	BaseURL string
	// Username / Password 走 HTTP Basic；两者都为空 = 匿名（公开 Harbor）。
	Username string
	Password string
	// CAFile 是自签 CA 的 PEM 路径；空 = 系统根证书。
	CAFile string
	// Insecure 仅排障；为 true 时调用方必须打 WARN 日志（本包不打，避免重复）。
	Insecure bool
	// Timeout 默认 15s；0 取默认。
	Timeout time.Duration
}

// Client 是 Harbor v2.0 的只读 HTTP 客户端。
type Client struct {
	base string
	user string
	pass string
	http *http.Client
}

// pageSize 是 Harbor 分页大小（v2.0 上限 100）。
const pageSize = 100

// maxScanPages 是关键字过滤时最多翻的页数（1 页 100 条 → 最多扫 2000 个仓库）。
// 命中上限即视为 truncated，提示前端收窄关键字——不让一次请求把 Harbor 拖垮。
const maxScanPages = 20

// NewClient 构造客户端。CAFile 给了却读不出 / 解析不了是错误（配错了立刻暴露，
// 不静默回退系统根证书——那会把 tls_error 伪装成偶发）。
func NewClient(o Options) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(o.BaseURL), "/")
	if base == "" {
		return nil, errors.New("imagereg: BaseURL 不能为空")
	}
	if u, err := url.Parse(base); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("imagereg: BaseURL %q 非法（需要 http/https）", base)
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.Insecure {
		tlsCfg.InsecureSkipVerify = true
	} else if o.CAFile != "" {
		pem, err := os.ReadFile(o.CAFile)
		if err != nil {
			return nil, fmt.Errorf("imagereg: 读 CA %q: %w", o.CAFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("imagereg: CA %q 里没有可用证书", o.CAFile)
		}
		tlsCfg.RootCAs = pool
	}
	return &Client{
		base: base,
		user: o.Username,
		pass: o.Password,
		http: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig:     tlsCfg,
				MaxIdleConnsPerHost: 4,
			},
		},
	}, nil
}

// Host 返回配置里的 registry host（scheme://host），供 API 层回显（不含任何凭据）。
func (c *Client) Host() string {
	if c == nil {
		return ""
	}
	if u, err := url.Parse(c.base); err == nil {
		return u.Scheme + "://" + u.Host
	}
	return c.base
}

// do 发一次 GET 并返回状态码、响应体与 `X-Total-Count`（没有则 -1）；错误已分类。
func (c *Client) do(ctx context.Context, path string) (int, []byte, int, error) {
	if c == nil || c.http == nil {
		return 0, nil, -1, statusErr(ErrNetwork, 0, "")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return 0, nil, -1, fmt.Errorf("%w: %v", ErrBadResponse, err)
	}
	if c.user != "" && c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, -1, classifyTransport(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, -1, classifyTransport(err)
	}
	total := -1
	if raw := strings.TrimSpace(resp.Header.Get("X-Total-Count")); raw != "" {
		if n, convErr := strconv.Atoi(raw); convErr == nil {
			total = n
		}
	}
	return resp.StatusCode, body, total, nil
}

// get 发 GET：非 2xx 返回分类错误；2xx 返回原始 body 与 X-Total-Count。
func (c *Client) get(ctx context.Context, path string) ([]byte, int, error) {
	status, body, total, err := c.do(ctx, path)
	if err != nil {
		return nil, -1, err
	}
	if status < 200 || status >= 300 {
		return nil, -1, statusErrorByCode(status, string(body))
	}
	return body, total, nil
}

func statusErrorByCode(status int, body string) error {
	switch {
	case status == http.StatusUnauthorized:
		return statusErr(ErrUnauthorized, status, body)
	case status == http.StatusForbidden:
		return statusErr(ErrForbidden, status, body)
	case status == http.StatusNotFound:
		return statusErr(ErrNotFound, status, body)
	case status >= 500 && status <= 599:
		return statusErr(ErrUpstream, status, body)
	default:
		return statusErr(ErrBadResponse, status, body)
	}
}

// classifyTransport 把传输层错误收敛到 TLS / 超时 / 网络（TLS 单列：自签证书问题
// 绝不能被当成网络问题查半天）。
func classifyTransport(err error) error {
	if err == nil {
		return nil
	}
	var tlsErr *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &tlsErr),
		errors.As(err, &unknownAuthority),
		errors.As(err, &hostnameErr),
		errors.As(err, &certInvalid):
		return fmt.Errorf("%w: %v", ErrTLS, err)
	}
	if ne, ok := err.(interface{ Timeout() bool }); ok && ne.Timeout() {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	return fmt.Errorf("%w: %v", ErrNetwork, err)
}

// harborRepo 是 /api/v2.0/repositories 的一项。两个名字字段都收（不同 Harbor 版本
// 分别给 `name` / `repository_name`），取第一个非空。
type harborRepo struct {
	Name           string `json:"name"`
	RepositoryName string `json:"repository_name"`
	Description    string `json:"description"`
}

func (h harborRepo) fullName() string {
	if n := strings.TrimSpace(h.Name); n != "" {
		return n
	}
	return strings.TrimSpace(h.RepositoryName)
}

// Repositories 列出仓库（可带关键字做**客户端**子串过滤，大小写不敏感，匹配
// 仓库名与描述）。返回 (仓库, 是否截断, error)：
//   - 截断 = 命中 limit 或扫描页数上限时仍有更多结果，前端应提示收窄关键字；
//   - 全局仓库接口失败且给了关键字时，回退 /api/v2.0/search。
func (c *Client) Repositories(ctx context.Context, keyword string, limit int) ([]Repository, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	kw := strings.ToLower(strings.TrimSpace(keyword))
	seen := map[string]bool{}
	out := make([]Repository, 0, min(limit, pageSize))
	truncated := false

	for page := 1; page <= maxScanPages; page++ {
		path := fmt.Sprintf("/api/v2.0/repositories?page=%d&page_size=%d", page, pageSize)
		body, _, err := c.get(ctx, path)
		if err != nil {
			if page == 1 && kw != "" {
				// 老 Harbor 的全局仓库接口可能不可用；有关键字时用 search 兜底。
				if repos, sErr := c.searchRepositories(ctx, keyword, limit); sErr == nil {
					return repos, false, nil
				}
			}
			return nil, false, err
		}
		var items []harborRepo
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, false, fmt.Errorf("%w: 解码仓库列表失败: %v", ErrBadResponse, err)
		}
		for _, it := range items {
			name := it.fullName()
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			if kw != "" && !strings.Contains(strings.ToLower(name), kw) &&
				!strings.Contains(strings.ToLower(it.Description), kw) {
				continue
			}
			out = append(out, Repository{Name: name, Description: it.Description})
			if len(out) >= limit {
				truncated = true
				return out, truncated, nil
			}
		}
		if len(items) < pageSize {
			break // 末页
		}
		if page == maxScanPages {
			truncated = true
		}
	}
	return out, truncated, nil
}

// searchRepositories 是 /api/v2.0/search?q= 的兜底（只取 repository 结果）。
func (c *Client) searchRepositories(ctx context.Context, keyword string, limit int) ([]Repository, error) {
	path := "/api/v2.0/search?q=" + url.QueryEscape(keyword)
	body, _, err := c.get(ctx, path)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Repository []harborRepo `json:"repository"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("%w: 解码搜索结果失败: %v", ErrBadResponse, err)
	}
	out := make([]Repository, 0, len(payload.Repository))
	for _, it := range payload.Repository {
		name := it.fullName()
		if name == "" {
			continue
		}
		out = append(out, Repository{Name: name, Description: it.Description})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// harborArtifact 是 /artifacts?with_tag=true 的一项。
type harborArtifact struct {
	Tags []struct {
		Name string `json:"name"`
	} `json:"tags"`
}

// Tags 列某个镜像（`project/repository`）的标签名，按页返回。
// 返回 (标签, 下一页页码或 0, error)；镜像名必须是 `project/repo` 形态。
func (c *Client) Tags(ctx context.Context, image string, page int) ([]string, int, error) {
	project, repo, ok := strings.Cut(strings.TrimSpace(image), "/")
	if !ok || project == "" || repo == "" {
		return nil, 0, fmt.Errorf("%w: 镜像名需要是 project/repository 形态，收到 %q", ErrBadResponse, image)
	}
	if page <= 0 {
		page = 1
	}
	path := fmt.Sprintf("/api/v2.0/projects/%s/repositories/%s/artifacts?page=%d&page_size=%d&with_tag=true&q=tags=*",
		url.PathEscape(project), url.PathEscape(repo), page, pageSize)
	body, _, err := c.get(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	var items []harborArtifact
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, 0, fmt.Errorf("%w: 解码标签列表失败: %v", ErrBadResponse, err)
	}
	tags := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		for _, t := range it.Tags {
			name := strings.TrimSpace(t.Name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			tags = append(tags, name)
		}
	}
	next := 0
	if len(items) == pageSize {
		next = page + 1 // 满页 = 可能还有下一页（前端按 next_page 继续要）
	}
	return tags, next, nil
}
