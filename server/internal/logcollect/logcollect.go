// Package logcollect 部署 POD 日志采集（D-59 / execution.md §7.2 的 M1 实现）。
//
// 职责（§7.2）：deploy runner 起来后，按 deploy-state.json 的 namespace + label_selector
// 发现 Genet 渲染的服务 Pod，逐 Pod 流式跟读（follow + timestamps），一 Pod 一文件
// 持续追加到 deploy runner 的产物目录 logs/<pod>.log（多容器 <pod>.<container>.log）；
// 重启/gap/terminated/collection stopped 四种标记、pods.json 周期快照、200MiB 滚段；
// **clean 完成或 Task 终态**才停（§7.2/§8.6），不随 Pod 回收提前停。
//
// 位置与分层：adapter（control-plane.md C-1），只写文件与物理事实，不写库、不改状态；
// 生命周期由 orchestrator（controller 角色）驱动：launch deploy 行时 Ensure，
// clean 终态 / Task 终态 / 取消落终态时 Stop，ReconcileOnce 里对运行中的部署 Task 兜底 Ensure
// （进程重启恢复，恢复后按 §7.3 语义补 gap 标记，不伪造连续）。
//
// 单写者（§7.3）：每个日志文件只有本包的 follower 一个写者（O_APPEND），API 与 bundle 只读。
// Lease 选主与多副本续采是 §7.3 的 M2 内容，单 argusd 副本（本地/kind/当前部署形态）不需要。
package logcollect

import (
	"context"
	"sync"
	"time"

	"github.com/ucm-system/testplane/server/internal/ports"
)

// 采集节奏（§7.2：每 30s 重新发现；deploy-state 用短轮询等它出现）。
const (
	DefaultStatePollInterval  = 2 * time.Second
	DefaultRediscoverInterval = 30 * time.Second
	DefaultStreamRetryWait    = 3 * time.Second
	DefaultSegmentMaxBytes    = 200 << 20
	// DefaultStreamErrorSlowAfter：同一个开流错误持续这么久仍未恢复，才记一条告警。
	// 容器启动期的瞬时错误（还没起来、ContainerCreating）几秒内就会过去，不值得每次都报。
	DefaultStreamErrorSlowAfter = 30 * time.Second
	// MaxSegments 是单 Pod 保留的滚档段上限（api 读取窗口 deployPodLogSegments 只认 1..99）。
	MaxSegments = 99
	// PodsJSONName 是 Pod 拓扑快照文件名（与日志同目录）。
	PodsJSONName = "pods.json"
)

// Options 是 Manager 的构造输入（零值字段取默认）。
type Options struct {
	// Source 是 Pod 列举与日志流来源（executor 实现 ports.PodLogSource）。nil = 采集关闭。
	Source ports.PodLogSource
	// StorageRoot 是 controller 侧的产物根（<storage-root>）。空 = 采集关闭。
	StorageRoot string
	// SegmentMaxBytes 是单文件滚段阈值（§7.2：200MiB，config.AG_LOG_SEGMENT_MAX_BYTES 投影）。
	SegmentMaxBytes int64
	// StatePollInterval 是 deploy-state.json 出现前的轮询周期。
	StatePollInterval time.Duration
	// RediscoverInterval 是 Pod 重新发现与 pods.json 快照的周期（§7.2：30s）。
	RediscoverInterval time.Duration
	// StreamRetryWait 是日志流断开后的重开等待。
	StreamRetryWait time.Duration
	// StreamErrorSlowAfter 是开流错误的告警阈值（默认 30s，DefaultStreamErrorSlowAfter）。
	StreamErrorSlowAfter time.Duration
	// Logf 是日志钩子（nil = 静默）。
	Logf func(format string, args ...any)
}

func (o *Options) withDefaults() Options {
	if o.SegmentMaxBytes <= 0 {
		o.SegmentMaxBytes = DefaultSegmentMaxBytes
	}
	if o.StatePollInterval <= 0 {
		o.StatePollInterval = DefaultStatePollInterval
	}
	if o.RediscoverInterval <= 0 {
		o.RediscoverInterval = DefaultRediscoverInterval
	}
	if o.StreamRetryWait <= 0 {
		o.StreamRetryWait = DefaultStreamRetryWait
	}
	if o.StreamErrorSlowAfter <= 0 {
		o.StreamErrorSlowAfter = DefaultStreamErrorSlowAfter
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	return *o
}

// Manager 管理所有 (task, attempt) 的采集会话。并发安全。
type Manager struct {
	opts     Options
	mu       sync.Mutex
	sessions map[string]*session
	wg       sync.WaitGroup

	// namespace 级自检结果：probed 记录"查过"，查到没有权限时记下原因（nsErrors）。
	// 自检每个命名空间只做一次；以真实的开流结果为准——日志流成功打开就清掉 nsErrors
	// （markNamespaceOK），运维补上权限后提示自动消失，不重启 argusd。
	probed   map[string]bool
	nsErrors map[string]string
}

// New 构造 Manager。Source 或 StorageRoot 为空时返回的 Manager 所有方法都是 no-op
// （平台没挂存储 / 没有集群客户端时不影响主流程）。
func New(opts Options) *Manager {
	o := opts.withDefaults()
	return &Manager{
		opts:     o,
		sessions: make(map[string]*session),
		probed:   make(map[string]bool),
		nsErrors: make(map[string]string),
	}
}

// probeNamespace 在首次解析到某个服务命名空间时，自检一次当前身份能否读取该命名空间的
// Pod 日志（pods/log get）。没有这项权限时日志流会一直打不开，而 follower 只会静默重试，
// 现场表现是界面上一直"尚未落盘"、日志里毫无线索——所以在这里把原因说清楚。
// Source 不支持自检（未实现 PodLogAccessProbe）时跳过。
func (m *Manager) probeNamespace(ctx context.Context, ns string) {
	if ns == "" {
		return
	}
	m.mu.Lock()
	if m.probed[ns] {
		m.mu.Unlock()
		return
	}
	m.probed[ns] = true
	m.mu.Unlock()

	probe, ok := m.opts.Source.(ports.PodLogAccessProbe)
	if !ok {
		return
	}
	allowed, err := probe.CanReadPodLogs(ctx, ns)
	switch {
	case err != nil:
		m.opts.Logf("logcollect: WARN cannot verify pod log access in namespace %s: %v", ns, err)
	case !allowed:
		m.mu.Lock()
		m.nsErrors[ns] = "自检 SelfSubjectAccessReview 不允许在 " + ns + " 读取 pods/log"
		m.mu.Unlock()
		m.opts.Logf("logcollect: WARN no permission to read pod logs in namespace %s (pods/log get): "+
			"service pod logs will NOT be collected; grant it to the argusd ServiceAccount", ns)
	default:
		m.opts.Logf("logcollect: pod log access verified in namespace %s", ns)
	}
}

// markNamespaceOK 在某个命名空间的日志流成功打开后调用：权限已经具备，清掉自检记下的问题。
// 返回 true 表示清掉了一条既有问题（调用方据此刷新快照）。
func (m *Manager) markNamespaceOK(ns string) bool {
	if ns == "" {
		return false
	}
	m.mu.Lock()
	_, had := m.nsErrors[ns]
	delete(m.nsErrors, ns)
	m.mu.Unlock()
	if had {
		m.opts.Logf("logcollect: pod log access recovered in namespace %s (a log stream opened successfully)", ns)
	}
	return had
}

// NamespaceError 返回某命名空间的权限问题说明；没有问题时返回空串。
func (m *Manager) NamespaceError(ns string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nsErrors[ns]
}

// Enabled 报告采集是否可用（装配层健康检查与测试用）。
func (m *Manager) Enabled() bool { return m.opts.Source != nil && m.opts.StorageRoot != "" }

func sessionKey(taskID string, attemptNo int) string {
	return taskID + "/" + itoa(attemptNo)
}

// Ensure 确保该 (task, attempt) 的采集会话在跑（幂等；已在跑且目录一致则 no-op）。
// deploySeq 是 deploy runner 执行行号。artifactName 非空时日志落可读布局的产物目录
// runners/<deploy_runner>/logs/（§7.2，调用方传 artifactpath.NameForLayout 的结果）；
// 为空（旧 Task / 旧 attempt）时落 attempts/<n>/runners/<deploySeq>/logs/。
//
// 同一 (task, attempt) 已有会话但目录不同时，停掉旧会话再按新目录重起：读取端
// （/deploy/logs）按 deploy 行定位目录，会话若停在旧目录，日志写了也读不到。
func (m *Manager) Ensure(taskID string, attemptNo, deploySeq int, artifactName ...string) {
	if !m.Enabled() {
		return
	}
	logsDir := joinLogsDir(m.opts.StorageRoot, taskID, attemptNo, deploySeq, artifactName...)
	key := sessionKey(taskID, attemptNo)
	for {
		m.mu.Lock()
		old, ok := m.sessions[key]
		if !ok {
			break // 持锁创建并登记新会话（见下）
		}
		if old.logsDir == logsDir {
			m.mu.Unlock()
			return
		}
		m.opts.Logf("logcollect: session %s relocated: %s -> %s", key, old.logsDir, logsDir)
		// 与 Stop 同样的次序：先摘下会话、放锁，再等它退出——不拿着管理器锁阻塞别的
		// Ensure / Stop / StopAll。放锁期间若被并发 Ensure 抢先登记，回到循环头重新比对。
		delete(m.sessions, key)
		m.mu.Unlock()
		old.shutdown("deploy runner directory changed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{
		mgr:       m,
		taskID:    taskID,
		attemptNo: attemptNo,
		deploySeq: deploySeq,
		logsDir:   logsDir,
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
		followers: make(map[string]*podFollower),
	}
	m.sessions[key] = s
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		s.run()
	}()
	m.opts.Logf("logcollect: session started task=%s attempt=%d deploy_seq=%d", taskID, attemptNo, deploySeq)
	m.mu.Unlock()
}

// Stop 停掉该 (task, attempt) 的会话并阻塞到它退出；退出前给每个仍在跟的文件补
// `collection stopped` 标记并写最后一份 pods.json（§7.2：clean 完成或 Task 终态调用）。
// 幂等：没有会话时 no-op。
func (m *Manager) Stop(taskID string, attemptNo int, reason string) {
	m.mu.Lock()
	s := m.sessions[sessionKey(taskID, attemptNo)]
	delete(m.sessions, sessionKey(taskID, attemptNo))
	m.mu.Unlock()
	if s == nil {
		return
	}
	s.shutdown(reason)
}

// StopAll 停掉全部会话（argusd 优雅退出）。
func (m *Manager) StopAll(reason string) {
	m.mu.Lock()
	all := make([]*session, 0, len(m.sessions))
	for k, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, k)
	}
	m.mu.Unlock()
	for _, s := range all {
		s.shutdown(reason)
	}
}

// Wait 等全部会话 goroutine 退出（测试与优雅关闭用）。
func (m *Manager) Wait() { m.wg.Wait() }

// session 是单个 (task, attempt) 的采集会话。
type session struct {
	mgr       *Manager
	taskID    string
	attemptNo int
	deploySeq int
	logsDir   string
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}

	mu         sync.Mutex
	resolved   bool
	ns         string
	release    string
	selector   string // label_selector 原文（deploy-state.json）
	phase      string
	stopReason string                  // Stop 的原因（finalize 写标记用）
	followers  map[string]*podFollower // key: pod + "\x00" + container
	// lastMatched 是最近一轮发现的匹配 Pod（刷新 pods.json 时复用，不重新 LIST）。
	lastMatched []ports.PodInfo
}

// run 是会话主循环：未解析时短轮询 deploy-state.json；解析后按 RediscoverInterval
// 重新发现 Pod（新增自动跟随、消失写 terminated）、对比 restartCount、写 pods.json。
func (s *session) run() {
	defer close(s.done)
	defer s.finalize()
	interval := s.mgr.opts.StatePollInterval
	rediscoverTicks := int(s.mgr.opts.RediscoverInterval / interval)
	if rediscoverTicks < 1 {
		rediscoverTicks = 1
	}
	since := 0
	for {
		select {
		case <-s.ctx.Done():
			return
		default:
		}
		if !s.isResolved() {
			s.tryResolve()
			if s.isResolved() {
				// 刚拿到定位键：立即发现一轮，不等满一个重新发现周期（否则首批 Pod
				// 要晚一个周期才开始跟）。
				s.rediscover()
				since = 0
			}
		} else if since >= rediscoverTicks {
			s.rediscover()
			since = 0
		}
		since++
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (s *session) isResolved() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resolved
}

// tryResolve 读 runner 产出的 deploy-state.json（原子改写，读到的一定是完整快照）。
// 文件未出现 / 解析失败都不致命：下一轮重读（§9.5）。
func (s *session) tryResolve() {
	var doc deployStateDoc
	if err := readJSONFile(joinStateFile(s.logsDir), &doc); err != nil {
		return // 尚未写出 / 读失败：下轮再试
	}
	if doc.Namespace == "" || (doc.LabelSelector == "" && doc.ReleaseName == "") {
		return // 还没写出定位键
	}
	s.mu.Lock()
	s.ns = doc.Namespace
	s.release = doc.ReleaseName
	s.selector = doc.LabelSelector
	s.phase = doc.Phase
	s.resolved = true
	s.mu.Unlock()
	s.mgr.opts.Logf("logcollect: resolved task=%s attempt=%d ns=%s selector=%q release=%q",
		s.taskID, s.attemptNo, s.ns, s.selector, s.release)
	// 知道服务在哪个命名空间了：自检一次有没有读日志的权限（每个命名空间只查一次）。
	s.mgr.probeNamespace(s.ctx, s.ns)
}

// selectorCandidates 是发现依据的兜底链（issue #190 M1）：
// 1) deploy-state.json 的 label_selector（E-7.2，chart 需要打该标签）；
// 2) app.kubernetes.io/instance=<release>（Helm 标准标签，任意 chart 都有）。
func (s *session) selectorCandidates() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if s.selector != "" {
		out = append(out, s.selector)
	}
	if s.release != "" {
		out = append(out, "app.kubernetes.io/instance="+s.release)
	}
	return out
}

// rediscover 一轮重新发现：匹配 → 起新 follower / 重启对比 / 收掉消失的 / 写 pods.json。
func (s *session) rediscover() {
	s.mu.Lock()
	ns := s.ns
	s.mu.Unlock()
	pods, err := s.mgr.opts.Source.ListPods(s.ctx, ns)
	if err != nil {
		if s.ctx.Err() == nil {
			s.mgr.opts.Logf("logcollect: WARN list pods task=%s: %v", s.taskID, err)
		}
		return
	}
	matched := matchPods(pods, s.selectorCandidates())

	s.mu.Lock()
	// 1) 新 Pod（或新容器）→ 起 follower。
	for i := range matched {
		pod := &matched[i]
		for _, c := range containersOf(pod) {
			key := followerKey(pod.Name, c)
			if _, ok := s.followers[key]; ok {
				continue
			}
			f := newPodFollower(s.mgr, s, pod.Name, c)
			s.followers[key] = f
			s.mgr.wg.Add(1)
			go func() {
				defer s.mgr.wg.Done()
				f.run()
			}()
		}
	}
	// 2) 重启对比：该 follower 对应容器的 restartCount 增加 → 通知它重开（重启标记）。
	//    首次观测（restarts<0）只 adopt 基线，不出标记。
	for key, f := range s.followers {
		podName, container := splitFollowerKey(key)
		pod := findPod(matched, podName)
		if pod == nil {
			continue
		}
		ci := findContainer(pod, container)
		if ci == nil {
			continue
		}
		if f.currentRestarts() < 0 {
			// 首次观测：只记基线；采集前已重启过的落一条标注（不算 witnessed restart）。
			f.adoptRestarts(ci.Restarts)
		} else if ci.Restarts > f.currentRestarts() {
			f.Restarted(ci.Restarts, ci.LastExit)
		}
	}
	// 3) 消失的 Pod → terminated 标记并收掉（§7.2：消失的写标记）。
	for key, f := range s.followers {
		podName, _ := splitFollowerKey(key)
		if findPod(matched, podName) == nil {
			f.Terminated()
			delete(s.followers, key)
		}
	}
	s.mu.Unlock()

	s.mu.Lock()
	s.lastMatched = matched
	s.mu.Unlock()
	s.writePodsJSON(matched)
}

// refreshPodsJSON 在两轮发现之间刷新快照：follower 的开流失败状态变了（出错 / 恢复），
// 读取端靠 pods.json 的 log_error 解释"日志为什么还没落盘"，不能等到下一轮（30s）才更新。
func (s *session) refreshPodsJSON() {
	s.mu.Lock()
	matched := s.lastMatched
	s.mu.Unlock()
	if matched == nil {
		return // 还没发现过 Pod：下一轮发现会写完整快照
	}
	s.writePodsJSON(matched)
}

// shutdown 取消会话并等待退出（Manager.Stop / StopAll 调用）。
func (s *session) shutdown(reason string) {
	s.mu.Lock()
	s.stopReason = reason
	s.mu.Unlock()
	s.cancel()
	<-s.done
}

// finalize 是会话退出前的收尾：给仍在跟的文件补 collection stopped 标记（§7.2），
// 再写最后一份 pods.json（range 冻结在停采集时刻）。
func (s *session) finalize() {
	s.mu.Lock()
	reason := s.stopReason
	followers := make([]*podFollower, 0, len(s.followers))
	for _, f := range s.followers {
		followers = append(followers, f)
	}
	resolved := s.resolved
	// 收尾快照沿用最后一轮匹配的拓扑：bare Pod（只有名字）会丢掉 containers——
	// 容器级的 log_error 是"任务结束后日志为什么没有"的答案，现场恰恰是这时候看的。
	matched := s.lastMatched
	s.mu.Unlock()
	if reason == "" {
		reason = "unknown"
	}
	for _, f := range followers {
		f.Stopped(reason)
	}
	if resolved {
		s.writePodsJSON(matched)
	}
	s.mgr.opts.Logf("logcollect: session stopped task=%s attempt=%d reason=%q", s.taskID, s.attemptNo, reason)
}
