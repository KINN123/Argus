// snapshot.go 是 Genet 观测快照的缓存层（观测指南 §3.1）：
//
//   - TTL 默认 20s，Timeout 默认 15s，失败退避 60s，单飞（持锁刷新，同一形状照抄
//     internal/k8s/volcano.go——两套缓存语义会让 queue-status 与新页面给出不同的
//     "新鲜度"解释，指南 §9 明令禁止）。
//   - 失败时：Available=false、Detail 取枚举、Queue/PodGroups 置 nil、Releases 空；
//     若曾成功过则 Stale=true。绝不回放上一轮数字（验收 §7.2-5）。
//   - Detail 枚举（逐字）：disabled / auth_failed / tls_error / unreachable / schema_error。
//     tls_error 必须单列（红线 #2），否则运维会把证书问题当网络问题查半天。
package genet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// 快照降级枚举（观测指南 §3.1，逐字）。
const (
	DetailDisabled    = "disabled"     // 配置关闭（AG_GENET_URL 为空 / observe.enabled=false）
	DetailAuthFailed  = "auth_failed"  // 401 / 403
	DetailTLSError    = "tls_error"    // x509 校验失败（自签 CA 没配好）
	DetailUnreachable = "unreachable"  // 超时 / 网络不通 / 5xx
	DetailSchemaError = "schema_error" // 解码失败（返回了 HTML 等）
)

// SourceState 是观测双源之一的对外状态（openapi ObserveSourceState）。
type SourceState struct {
	Available bool    `json:"available"`
	Detail    *string `json:"detail"`
	Stale     bool    `json:"stale"`
}

// Snapshot 是一次 Genet 观测快照（成功或降级）。Available=false 时 Queue/PodGroups
// 为 nil、Releases 为空——调用方绝不能用旧数字顶替（红线 #1：不可达 ≠ 0）。
type Snapshot struct {
	Genet     SourceState       `json:"genet"`
	Queue     *QueueResponse    `json:"queue,omitempty"`
	PodGroups []PodGroupSummary `json:"pod_groups,omitempty"`
	Releases  []Release         `json:"releases,omitempty"`
	At        time.Time         `json:"at,omitempty"`
}

// SnapshotOptions 是缓存层参数。零值除 Enabled 外都有默认值。
type SnapshotOptions struct {
	// Enabled=false 时 Snapshot() 直接降级 disabled，不打 API。
	Enabled bool
	// TTL 是缓存新鲜度上限，默认 20s（AG_GENET_POLL_INTERVAL）。
	TTL time.Duration
	// Timeout 是单次采集的超时，默认 15s（AG_GENET_TIMEOUT）。
	Timeout time.Duration
	// Backoff 是连续失败后的退避窗口，默认 60s。
	Backoff time.Duration
	// Now 是时钟（测试注入用）。
	Now func() time.Time
	// Logger 可为空；连续失败只打第一条 WARN。
	Logger *slog.Logger
}

func (o SnapshotOptions) withDefaults() SnapshotOptions {
	if o.TTL <= 0 {
		o.TTL = 20 * time.Second
	}
	if o.Timeout <= 0 {
		o.Timeout = 15 * time.Second
	}
	if o.Backoff <= 0 {
		o.Backoff = 60 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

// Snapshooter 是带 TTL/单飞/退避的 Genet 快照生产者。
type Snapshooter struct {
	client *Client
	opt    SnapshotOptions

	mu         sync.Mutex
	snap       Snapshot      // 最近一次刷新的结果（成功或降级）
	at         time.Time     // 最近一次刷新的时刻
	loaded     bool          // 是否已经刷过一次（区分"从没数据"与"上次失败"）
	inflight   chan struct{} // 非 nil 表示有刷新在飞；关闭即完成
	retryAfter time.Time     // 失败退避窗口：此刻之前不再刷新
	failStreak int           // 连续失败次数（只为"每轮只打一条日志"）
}

// NewSnapshooter 构造快照生产者；client 为 nil 时所有刷新降级为 disabled
// （调用方没配 AG_GENET_URL 的形状）。
func NewSnapshooter(c *Client, o SnapshotOptions) *Snapshooter {
	o = o.withDefaults()
	return &Snapshooter{client: c, opt: o}
}

// Snapshot 实现 Genet 快照出口：TTL 命中回缓存；未命中单飞刷新；失败退避。
// 与 k8s.Volcano.VolcanoSnapshot 同一并发形状（指南 §9）。
func (s *Snapshooter) Snapshot(ctx context.Context) Snapshot {
	if s == nil {
		return degraded(DetailDisabled, false)
	}
	if !s.opt.Enabled {
		return degraded(DetailDisabled, false)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	// 1) TTL 命中：直接回缓存（失败快照也在 TTL 内复用，避免风暴）。
	if s.loaded && s.opt.Now().Sub(s.at) < s.opt.TTL {
		snap := s.snap
		s.mu.Unlock()
		return snap
	}
	// 2) 有刷新在飞：等它（单飞），不重复打 API。
	if s.inflight != nil {
		done := s.inflight
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		s.mu.Lock()
		snap := s.currentLocked()
		s.mu.Unlock()
		return snap
	}
	// 3) 失败退避窗口内：不再打 API，回上次结果（含降级快照）。
	if !s.retryAfter.IsZero() && s.opt.Now().Before(s.retryAfter) {
		snap := s.currentLocked()
		s.mu.Unlock()
		return snap
	}
	done := make(chan struct{})
	s.inflight = done
	s.mu.Unlock()

	snap, err := s.refresh(ctx)

	s.mu.Lock()
	s.inflight = nil
	wasAvailable := s.loaded && s.snap.Genet.Available
	if err != nil && wasAvailable {
		// 上次是好的、这次读不到：Stale=true，数字清空不回放（红线 #1 / 验收 §7.2-5）。
		snap.Genet.Stale = true
	}
	s.snap = snap
	s.at = s.opt.Now()
	s.loaded = true
	if err != nil {
		s.retryAfter = s.at.Add(s.opt.Backoff)
		s.failStreak++
		if s.failStreak == 1 {
			s.opt.Logger.Warn("Genet 观测快照降级",
				"detail", derefDetail(snap.Genet.Detail), "err", err,
				"retry_after", s.opt.Backoff.String())
		}
	} else {
		s.retryAfter = time.Time{}
		s.failStreak = 0
	}
	close(done)
	out := s.snap
	s.mu.Unlock()
	return out
}

// currentLocked 返回当前（可能过期的）快照；从没刷新成功过就报 disabled。
func (s *Snapshooter) currentLocked() Snapshot {
	if s.loaded {
		return s.snap
	}
	return degraded(DetailUnreachable, false)
}

// refresh 打一轮 Genet 三个只读端点：queue + podgroups + releases。
// 任一失败即整体降级（Genet 是单一来源，"半可用"没有意义——队列有了、
// 服务清单没有，页面会把"没服务"误读成"真没有"，违背红线 #1 的精神）。
func (s *Snapshooter) refresh(parent context.Context) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(parent, s.opt.Timeout)
	defer cancel()

	if s.client == nil {
		return degraded(DetailDisabled, false), errors.New("genet: 客户端未配置")
	}

	q, err := s.client.Queue(ctx)
	if err != nil {
		return degraded(classify(err), false), fmt.Errorf("queue: %w", err)
	}
	pgs, err := s.client.PodGroups(ctx)
	if err != nil {
		return degraded(classify(err), false), fmt.Errorf("podgroups: %w", err)
	}
	rels, err := s.client.Releases(ctx)
	if err != nil {
		return degraded(classify(err), false), fmt.Errorf("releases: %w", err)
	}

	podGroups := pgs.PodGroups
	if podGroups == nil {
		podGroups = []PodGroupSummary{}
	}
	if rels == nil {
		rels = []Release{}
	}
	return Snapshot{
		Genet:     SourceState{Available: true},
		Queue:     q,
		PodGroups: podGroups,
		Releases:  rels,
		At:        s.opt.Now(),
	}, nil
}

// classify 把客户端错误收敛到降级枚举（§3.1 的映射：401/403→auth_failed、
// TLS→tls_error、超时/5xx/网络→unreachable、解码→schema_error）。
func classify(err error) string {
	switch {
	case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrForbidden):
		return DetailAuthFailed
	case errors.Is(err, ErrTLS):
		return DetailTLSError
	case errors.Is(err, ErrTimeout), errors.Is(err, ErrNetwork), errors.Is(err, ErrUpstream):
		return DetailUnreachable
	case errors.Is(err, ErrBadResponse):
		return DetailSchemaError
	default:
		return DetailUnreachable
	}
}

// degraded 是唯一的降级出口：Available=false + 空/nil 数据。
// **绝不携带上一轮数字**——调用方（internal/observe）拿到的就是"没有"。
func degraded(detail string, stale bool) Snapshot {
	d := detail
	return Snapshot{
		Genet:     SourceState{Available: false, Detail: &d, Stale: stale},
		PodGroups: nil,
		Releases:  nil,
	}
}

func derefDetail(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
