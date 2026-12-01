// Package genet 是 Genet Open API 的只读客户端（观测功能工作包 B1）。
//
// 规格来源：Argus 观测功能实施指南 §1.2（实测响应字段）与 §3.1（工作包契约）。
// 只读、ctx 优先；已知字段强类型化，其余保留 Raw json.RawMessage（Genet 升级不炸）。
// 列表解析逐项容错：单项解析失败跳过该项，不让整体失败。
//
// 与 deploy runner 的 Genet 访问（AG_GENET_BASE_URL，D-70）完全独立：
// 本包服务观测层，配置走 AG_GENET_URL（红线 #12：不复用 runner 的配置项）。
package genet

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

// 错误分类（必须可 errors.Is 断言；指南 §3.1）。除 ErrNetwork 外与指南逐字对齐：
// ErrNetwork 是"连接失败/DNS 解析失败"这类非超时传输错误的兜底，快照层把它与
// ErrTimeout/ErrUpstream 一样归入 unreachable（指南 §3.1 detail 枚举的口径）。
var (
	ErrUnauthorized = errors.New("genet: unauthorized (401)")
	ErrForbidden    = errors.New("genet: forbidden (403)")
	ErrNotFound     = errors.New("genet: not found (404)")
	ErrTLS          = errors.New("genet: TLS 证书校验失败")
	ErrTimeout      = errors.New("genet: 请求超时")
	ErrNetwork      = errors.New("genet: 网络错误")
	ErrUpstream     = errors.New("genet: 上游错误 (5xx)")
	ErrBadResponse  = errors.New("genet: 响应异常")
)

// StatusError 携带 HTTP 状态与响应片段；errors.Is 可以匹配上面的哨兵。
// 原始响应体只截断保留一小段（排障够用，不放大日志）。
type StatusError struct {
	Status int    // HTTP 状态码（传输层错误为 0）
	Body   string // 截断后的响应体（≤512 字节）
	err    error  // 哨兵错误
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

// Options 是客户端构造参数（指南 §3.1 的契约）。
type Options struct {
	// BaseURL 例如 https://genet.dev.huawei.com，末尾斜杠自行裁剪。
	BaseURL string
	// APIKey 以 `Authorization: Bearer <key>` 携带。
	APIKey string
	// CAFile 是自签 CA 的 PEM 路径；空 = 系统根证书（指南 §1.1：单证书链）。
	CAFile string
	// Insecure 仅排障；为 true 时调用方必须打 WARN 日志（本包不打，避免重复）。
	Insecure bool
	// Timeout 默认 15s；0 取默认。
	Timeout time.Duration
}

// Client 是 Genet Open API 的只读 HTTP 客户端。
type Client struct {
	base string
	key  string
	http *http.Client
}

// NewClient 构造客户端。CAFile 给了却读不出/解析不了是错误（配错了立刻暴露，
// 不静默回退系统根证书——那会把 tls_error 伪装成偶发）。
func NewClient(o Options) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(o.BaseURL), "/")
	if base == "" {
		return nil, errors.New("genet: BaseURL 不能为空")
	}
	if u, err := url.Parse(base); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("genet: BaseURL %q 非法（需要 http/https）", base)
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.Insecure {
		// 仅排障（指南 §3.1）：调用方负责打 WARN。
		tlsCfg.InsecureSkipVerify = true
	} else if o.CAFile != "" {
		pem, err := os.ReadFile(o.CAFile)
		if err != nil {
			return nil, fmt.Errorf("genet: 读 CA %q: %w", o.CAFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("genet: CA %q 里没有可用证书", o.CAFile)
		}
		tlsCfg.RootCAs = pool
	}
	return &Client{
		base: base,
		key:  o.APIKey,
		http: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig:     tlsCfg,
				MaxIdleConnsPerHost: 4,
			},
		},
	}, nil
}

// do 发一次 GET 并返回状态码与响应体；错误已分类（errors.Is 可断言哨兵）。
// 指南 §1.1：`http://` 访问 Genet 会 308 跳 https——标准 client 自动跟随，
// 不做协议回退。
func (c *Client) do(ctx context.Context, path string) (int, []byte, error) {
	if c == nil || c.http == nil {
		return 0, nil, statusErr(ErrNetwork, 0, "")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", ErrBadResponse, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, classifyTransport(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, classifyTransport(err)
	}
	return resp.StatusCode, body, nil
}

// get 发 GET：非 2xx 返回分类错误；2xx 返回原始 body（调用方自己解码并回填 Raw）。
func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	status, body, err := c.do(ctx, path)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, statusErrorByCode(status, string(body))
	}
	return body, nil
}

// getJSON 发 GET 并把响应解码成 v（严格 JSON）。非 2xx / 解码失败返回分类错误。
func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	body, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("%w: 解码 %s 失败: %v", ErrBadResponse, path, err)
	}
	return nil
}

// statusErrorByCode 把非 2xx 状态码映射成哨兵（指南 §1.2 的错误语义）。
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

// classifyTransport 把传输层错误收敛到 TLS / 超时 / 网络。
// TLS 单列（红线 #2）：自签证书问题绝不能被当成网络问题查半天。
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
	// net/url.Error / 连接拒绝 / DNS 失败等都落这里（快照层归 unreachable）。
	return fmt.Errorf("%w: %v", ErrNetwork, err)
}

// ---- DTO -------------------------------------------------------------------
//
// 解析原则（指南 §3.1）：已知字段强类型化，其余保留 Raw；缺字段不是错误；
// omitempty 陷阱（红线 #3）：池空时 capability/physicalCapacity/overused 直接不出现，
// 缺字段 ≠ 0——数值一律走 flexInt64 / QuantityMap 的"缺失 = 零值 + 询问点"语义。

// Condition 是 PodGroup condition 的原文投影。
type Condition struct {
	Type               string     `json:"type"`
	Status             string     `json:"status"`
	Reason             string     `json:"reason"`
	Message            string     `json:"message"`
	LastTransitionTime *time.Time `json:"last_transition_time,omitempty"`
}

// QuantityMap 是"资源名 → 数量"映射（值可能是数字或字符串，统一成字符串原文）。
type QuantityMap map[string]string

func (m *QuantityMap) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || string(data) == "null" {
		*m = nil
		return nil
	}
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	out := make(QuantityMap, len(raw))
	for k, v := range raw {
		out[k] = rawScalarString(v)
	}
	*m = out
	return nil
}

// rawScalarString 把 JSON 标量转成字符串原文（数字不带引号原样）。
func rawScalarString(data json.RawMessage) string {
	s := strings.TrimSpace(string(data))
	if unq, err := strconv.Unquote(s); err == nil {
		return unq
	}
	return s
}

// flexInt64 容忍数字与数字字符串（"8" / 8 / "8.0"）；缺字段保持零值，
// 是否"给了"由调用方用 map / 指针判断，绝不把缺失当 0（红线 #3）。
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	s := rawScalarString(data)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt64(n)
		return nil
	}
	if fl, err := strconv.ParseFloat(s, 64); err == nil && fl == float64(int64(fl)) {
		*f = flexInt64(int64(fl))
		return nil
	}
	// 非法值保持 0；上层用 Has 计数字段是否存在的判断，不依赖它表达"未知"。
	*f = 0
	return nil
}

// QueueResponse 是 GET /api/open/queue 的应答。
type QueueResponse struct {
	Enabled          *bool  `json:"enabled"` // 缺省 = 没说；nil ≠ false
	SchedulerName    string `json:"schedulerName"`
	MetricsAvailable *bool  `json:"metricsAvailable"`
	PoolType         string `json:"poolType"`
	QueueName        string `json:"queueName"`
	Queue            *Queue `json:"queue"` // null = 队列尚未创建，不是空闲（红线口径 §2.6）
	Raw              json.RawMessage
}

// Queue 是队列对象（pool 空时 capability/physicalCapacity/overused 被省略）。
type Queue struct {
	Name             string      `json:"name"`
	State            string      `json:"state"`
	Weight           flexInt64   `json:"weight"`
	PoolType         string      `json:"poolType"`
	Allocated        QuantityMap `json:"allocated"`
	Capability       QuantityMap `json:"capability"`
	PhysicalCapacity QuantityMap `json:"physicalCapacity"`
	Overused         *bool       `json:"overused"` // 缺省 ≠ false（红线 #3）
	Running          flexInt64   `json:"running"`
	Pending          flexInt64   `json:"pending"`
	Inqueue          flexInt64   `json:"inqueue"`
	Unknown          flexInt64   `json:"unknown"`
	Completed        flexInt64   `json:"completed"`
	Raw              json.RawMessage
}

// PodGroupsResponse 是 GET /api/open/queue/podgroups 的应答（范围 = API Key 绑定的池/ns）。
type PodGroupsResponse struct {
	Enabled   *bool             `json:"enabled"`
	PoolType  string            `json:"poolType"`
	QueueName string            `json:"queueName"`
	PodGroups []PodGroupSummary `json:"podGroups"` // 只有摘要，可能漏采（指南 §1.2/§1.3）
	Raw       json.RawMessage
}

// PodGroupSummary 是 Genet 视角的一条 PodGroup（可能有 name/namespace，也可能只有
// phase + conditions；解析逐字段容错，缺了就是空）。
type PodGroupSummary struct {
	Name       string      `json:"name"`
	Namespace  string      `json:"namespace"`
	Phase      string      `json:"phase"`
	Conditions []Condition `json:"conditions"`
	Raw        json.RawMessage
}

// Reason 从后往前找第一个非空 conditions[i].message，回退 reason（Jenkins 口径
// Helm-Start-Service-MB.Jenkinsfile:617、§2.8）。
func (p *PodGroupSummary) Reason() string {
	if p == nil {
		return ""
	}
	for i := len(p.Conditions) - 1; i >= 0; i-- {
		if msg := strings.TrimSpace(p.Conditions[i].Message); msg != "" {
			return msg
		}
	}
	for i := len(p.Conditions) - 1; i >= 0; i-- {
		if r := strings.TrimSpace(p.Conditions[i].Reason); r != "" {
			return r
		}
	}
	return ""
}

// Endpoint 是 callInfo.endpoint（status ∈ ready / blocked / ...，以 Genet 为准）。
type Endpoint struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	URL     string `json:"url"`
}

// CallInfo 是 release 的调用信息（模型与端点）。
type CallInfo struct {
	Endpoint Endpoint `json:"endpoint"`
	Model    string   `json:"model"`
}

// ReleasePod 是 Genet 视角的一条 Pod（§1.2 release detail 的 pods[]）。
type ReleasePod struct {
	Name          string    `json:"name"`
	Namespace     string    `json:"namespace"`
	NodeName      string    `json:"nodeName"`
	Restarts      flexInt64 `json:"restarts"`
	RestartCount  flexInt64 `json:"restartCount"` // 两个名字都可能出，取和
	Ready         bool      `json:"ready"`
	Phase         string    `json:"phase"`
	WaitingReason string    `json:"waitingReason"`
	Raw           json.RawMessage
}

// Restarts 总数（两个可能的字段名取和，缺省 0）。
func (p ReleasePod) TotalRestarts() int64 { return int64(p.Restarts) + int64(p.RestartCount) }

// Release 是 helm release 概要（列表 light=true 与详情共用同一结构，字段缺了就是空）。
type Release struct {
	Name        string       `json:"name"`
	Namespace   string       `json:"namespace"`
	Status      string       `json:"status"`
	Description string       `json:"description"`
	CallInfo    CallInfo     `json:"callInfo"`
	Model       string       `json:"model"` // callInfo.model 的兜底（个别版本平铺）
	Pods        []ReleasePod `json:"pods"`
	Raw         json.RawMessage
}

// OperationRecord 是操作历史的一条（release 没建出来时的唯一失败原因，helm 原文）。
type OperationRecord struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Raw     json.RawMessage
}

// OperationHistoryResponse 是 GET /api/open/helm/operation-history 的应答。
type OperationHistoryResponse struct {
	Items    []OperationRecord `json:"items"`
	Total    int               `json:"total"`
	Page     int               `json:"page"`
	PageSize int               `json:"pageSize"`
	Raw      json.RawMessage
}

// ---- 只读方法 ---------------------------------------------------------------

// Queue 拉取池队列水位。
func (c *Client) Queue(ctx context.Context) (*QueueResponse, error) {
	body, err := c.get(ctx, "/api/open/queue")
	if err != nil {
		return nil, err
	}
	var out QueueResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("%w: 解码 /api/open/queue 失败: %v", ErrBadResponse, err)
	}
	out.Raw = body
	return &out, nil
}

// PodGroups 拉取池范围的 PodGroup 摘要。
func (c *Client) PodGroups(ctx context.Context) (*PodGroupsResponse, error) {
	body, err := c.get(ctx, "/api/open/queue/podgroups")
	if err != nil {
		return nil, err
	}
	var out PodGroupsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("%w: 解码 /api/open/queue/podgroups 失败: %v", ErrBadResponse, err)
	}
	out.Raw = body
	return &out, nil
}

// Releases 拉取服务清单（light=true；指南 §1.2：服务清单入口）。
func (c *Client) Releases(ctx context.Context) ([]Release, error) {
	var wrap struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := c.getJSON(ctx, "/api/open/helm/releases?light=true", &wrap); err != nil {
		return nil, err
	}
	out := make([]Release, 0, len(wrap.Items))
	for _, item := range wrap.Items { // 逐项容错：单项坏了跳过，不让整体失败
		var r Release
		if err := json.Unmarshal(item, &r); err != nil {
			continue
		}
		r.Raw = item
		out = append(out, r)
	}
	return out, nil
}

// Release 拉取单个 release 详情；不存在返回 ErrNotFound（404 {"error":"helm release not found"}）。
func (c *Client) Release(ctx context.Context, name string) (*Release, error) {
	var r Release
	if err := c.getJSON(ctx, "/api/open/helm/releases/"+url.PathEscape(name), &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// ReleasePods 拉取 release 的 Pod 明细（Genet 视角）。
func (c *Client) ReleasePods(ctx context.Context, name string) ([]ReleasePod, error) {
	var wrap struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := c.getJSON(ctx, "/api/open/helm/releases/"+url.PathEscape(name)+"/pods", &wrap); err != nil {
		return nil, err
	}
	out := make([]ReleasePod, 0, len(wrap.Items))
	for _, item := range wrap.Items {
		var p ReleasePod
		if err := json.Unmarshal(item, &p); err != nil {
			continue
		}
		p.Raw = item
		out = append(out, p)
	}
	return out, nil
}

// OperationHistory 拉取操作历史（status 常用 "failed"；指南 §1.2）。
func (c *Client) OperationHistory(ctx context.Context, workload, status string, pageSize int) (*OperationHistoryResponse, error) {
	if pageSize <= 0 {
		pageSize = 5
	}
	path := fmt.Sprintf("/api/open/helm/operation-history?workloadName=%s&status=%s&page=1&pageSize=%d",
		url.QueryEscape(workload), url.QueryEscape(status), pageSize)
	var out OperationHistoryResponse
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FailedOperationMessage 取 release 最近一次失败操作的原因原文（helm stderr）。
// 找不到失败记录返回空串 + nil（与 Jenkins fetchInstallFailureReason 的"取不到就算了"一致，
// Helm-Start-Service-MB.Jenkinsfile:1386）。
func (c *Client) FailedOperationMessage(ctx context.Context, release string) (string, error) {
	hist, err := c.OperationHistory(ctx, release, "failed", 5)
	if err != nil {
		return "", err
	}
	for i := range hist.Items {
		if msg := strings.TrimSpace(hist.Items[i].Message); msg != "" {
			return msg, nil
		}
	}
	return "", nil
}
