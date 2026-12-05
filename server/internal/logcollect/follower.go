package logcollect

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ucm-system/testplane/server/internal/ports"
)

// podFollower 跟随一个 (pod, container) 的日志流并写盘。
//
// 文件布局（§7.2，与 api.deployPodLogSegments 的读取顺序互为约定）：
//   - 活动段恒为 <pod>[.<container>].log（最新内容）；
//   - 滚段 <pod>….<N>.log：N 越大越老（读取顺序 [99..1, 活动段] = 时间正序）；
//     滚段时旧段整体上移一位（1→2、2→3…），活动段归档为新的 1，超 MaxSegments 丢最老段并置 truncated。
type podFollower struct {
	mgr       *Manager
	sess      *session
	pod       string
	container string // "" = 默认容器（单容器 Pod）
	file      string // 活动段绝对路径
	restarts  int32  // 最后观测的 restartCount（-1 = 尚未初始观测）

	ctx    context.Context
	cancel context.CancelFunc
	// kick 用于"流已结束、等 session 下一次重新发现分类（重启 / terminated）"的唤醒。
	kick chan struct{}

	// mu 保护下面的段状态（pods.json 快照与 session 收尾线程会读）。
	mu           sync.Mutex
	cur          *os.File
	curSize      int64
	curStart     string // 当前段首行 K8s 时间戳（RFC3339Nano 原文）
	curEnd       string // 当前段末行时间戳
	rolled       []segmentInfo
	truncated    bool
	restartPend  *restartPend    // 待写的重启标记（session 观测到 restartCount 增加时设置）
	streamCtx    context.Context // 当前日志流的 ctx（Restarted 借它打断 pump）
	streamCancel context.CancelFunc

	// 开流失败的现状（pods.json 快照与告警用）。streamErr 为空 = 没有在失败。
	streamErr       string
	streamErrSince  string // 该错误首次出现的时间（RFC3339）
	streamErrLogged bool   // 持续失败已告警过
}

type restartPend struct {
	count    int32
	lastExit string
}

// segmentInfo 是一段日志文件的区间事实（§7.2：pods.json 记每段 {file,start,end,restarts,truncated}）。
type segmentInfo struct {
	Pod       string `json:"pod"`
	Container string `json:"container,omitempty"`
	File      string `json:"file"` // 相对 logs/ 目录的文件名
	Start     string `json:"start,omitempty"`
	End       string `json:"end,omitempty"`
	Restarts  int32  `json:"restarts"`
	Bytes     int64  `json:"bytes"`
	Truncated bool   `json:"truncated,omitempty"`
}

func newPodFollower(mgr *Manager, sess *session, pod, container string) *podFollower {
	ctx, cancel := context.WithCancel(sess.ctx)
	return &podFollower{
		mgr:       mgr,
		sess:      sess,
		pod:       pod,
		container: container,
		file:      filepath.Join(sess.logsDir, logFileName(pod, container)),
		restarts:  -1, // 负值 = 尚未初始观测；session 首次发现时 adopt，不算重启
		ctx:       ctx,
		cancel:    cancel,
		kick:      make(chan struct{}, 1),
	}
}

func followerKey(pod, container string) string { return pod + "\x00" + container }

func splitFollowerKey(key string) (pod, container string) {
	pod, container, _ = strings.Cut(key, "\x00")
	return pod, container
}

// logFileName 是单容器/默认容器的活动段文件名（api 侧读取约定：<pod>.log）。
// 多容器 Pod 用 <pod>.<container>.log。
func logFileName(pod, container string) string {
	if container == "" {
		return pod + ".log"
	}
	return pod + "." + container + ".log"
}

// setStreamError 记录一次开流失败。错误内容变化时刷新快照（pods.json 的 log_error）；
// 同一个错误持续超过 StreamErrorSlowAfter 仍未恢复才记一条告警——容器启动期的瞬时错误
// 几秒内就会过去，不必每次都报，但"权限不足"这种永久性失败不能毫无痕迹。
func (f *podFollower) setStreamError(err error) {
	msg := err.Error()
	f.mu.Lock()
	changed := f.streamErr != msg
	if changed {
		f.streamErr = msg
		f.streamErrSince = nowRFC3339()
		f.streamErrLogged = false
	}
	since, _ := time.Parse(time.RFC3339, f.streamErrSince)
	slow := !f.streamErrLogged && time.Since(since) >= f.mgr.opts.StreamErrorSlowAfter
	if slow {
		f.streamErrLogged = true
	}
	f.mu.Unlock()
	if slow {
		f.mgr.opts.Logf("logcollect: WARN stream logs task=%s pod=%s container=%q failing since %s: %s",
			f.sess.taskID, f.pod, f.container, f.streamErrSince, msg)
	}
	if changed || slow {
		f.sess.refreshPodsJSON()
	}
}

// clearStreamError 在成功打开日志流后清除失败记录；返回是否清掉了一条既有记录。
func (f *podFollower) clearStreamError() bool {
	f.mu.Lock()
	had := f.streamErr != ""
	f.streamErr, f.streamErrSince, f.streamErrLogged = "", "", false
	f.mu.Unlock()
	return had
}

// StreamError 返回最近一次开流失败的错误原文与起始时间；没有失败时都返回空串。
func (f *podFollower) StreamError() (msg, since string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streamErr, f.streamErrSince
}

// run 是 follower 主循环：
//
//	开流 → 泵行 → 流结束 → 分类（重启标记 / gap 标记 / 等 session 分类）→ 重开。
func (f *podFollower) run() {
	defer f.closeCur()
	for {
		if f.ctx.Err() != nil {
			return
		}
		// 上一轮留下的重启事件：先补 previous 前序日志（§8.6），再落重启标记，然后跟新实例。
		if pr := f.takeRestart(); pr != nil {
			f.mgr.opts.Logf("logcollect: follower %s/%s processing restart #%d", f.pod, f.container, pr.count)
			f.fetchPrevious()
			f.appendMarker(fmt.Sprintf("--- [container restarted #%d at %s, previous exit: %s] ---",
				pr.count, nowRFC3339(), orNone(pr.lastExit)))
		}

		sctx, scancel := context.WithCancel(f.ctx)
		f.mu.Lock()
		f.streamCtx, f.streamCancel = sctx, scancel
		f.mu.Unlock()

		opts := ports.LogStreamOptions{Container: f.container, Follow: true, Timestamps: true}
		stream, err := f.mgr.opts.Source.StreamLogs(sctx, f.sess.ns, f.pod, f.container, opts)
		if err != nil {
			scancel()
			if f.ctx.Err() != nil {
				return
			}
			// Pod 尚未起（ContainerCreating）或已删除（404）时重试是正常的；但权限不足这类
			// 永久性失败也会走到这里——不能只静默重试，要把错误记下来（快照可见、持续失败告警）。
			// 已删除的 Pod 会在 session 重新发现时被 terminated 收掉。
			f.setStreamError(err)
			sleepCtx(f.ctx, f.mgr.opts.StreamRetryWait)
			continue
		}
		// 开流成功即证明该命名空间的权限没问题：清掉自检记下的权限问题（运维补权限后提示自动消失）。
		nsRecovered := f.mgr.markNamespaceOK(f.sess.ns)
		hadError := f.clearStreamError()
		if nsRecovered || hadError {
			f.sess.refreshPodsJSON()
		}
		perr := f.pump(stream)
		stream.Close()
		scancel()

		if f.ctx.Err() != nil {
			return
		}
		if pr := f.takeRestart(); pr != nil {
			// 流被 Restarted 打断：标记在下一轮循环开头统一落（先标记后开新流）。
			f.putRestart(pr)
			continue
		}
		if perr == nil || errors.Is(perr, io.EOF) || f.ctx.Err() != nil {
			// 流干净结束（容器退出 / Pod 删除中）。等 session 重新发现来分类：
			//   重启 → kick 唤醒，循环开头写重启标记再跟新实例（续写同一文件）；
			//   删除 → terminated 收尾；
			//   超过一个重新发现周期仍无事件 → 重开兜底（Pod 短暂不在 LIST 里又回来的场景）。
			select {
			case <-f.kick:
			case <-time.After(f.mgr.opts.RediscoverInterval):
			case <-f.ctx.Done():
				return
			}
			continue
		}
		// 流异常断开：标 gap（宁可标缺口也不伪造连续，§7.3），退避后重开。
		if f.lastEnd() != "" {
			f.appendMarker(fmt.Sprintf("--- [log gap: %s – %s, stream error: %v] ---",
				f.lastEnd(), nowRFC3339(), perr))
		}
		sleepCtx(f.ctx, f.mgr.opts.StreamRetryWait)
	}
}

// pump 把流按行追加进活动段（K8s timestamps=true 每行前缀 RFC3339Nano 时间戳，原样保留）。
func (f *podFollower) pump(stream io.Reader) error {
	br := bufio.NewReaderSize(stream, 64*1024)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			f.writeLine(line)
		}
		if err != nil {
			return err // io.EOF 原样返回，由调用方分类
		}
	}
}

// writeLine 规范化一行并按段阈值写入（纯空行不入盘）。
func (f *podFollower) writeLine(line string) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	ts := k8sLineTimestamp(line)
	f.mu.Lock()
	defer f.mu.Unlock()
	n := int64(len(line)) + 1
	if f.cur != nil && f.curSize+n > f.mgr.opts.SegmentMaxBytes {
		f.rollLocked()
	}
	if f.cur == nil {
		f.openCurLocked()
	}
	if f.cur == nil {
		return // 打不开（存储瞬断）：丢行 + 日志，语义按 gap 缺口处理
	}
	if _, werr := f.cur.WriteString(line + "\n"); werr != nil {
		f.mgr.opts.Logf("logcollect: WARN write %s: %v", f.file, werr)
		return
	}
	f.curSize += n
	if f.curStart == "" {
		f.curStart = ts
	}
	f.curEnd = ts
}

// openCurLocked 打开（或续写）活动段文件；续写不回填 curStart（区间从新流首行起算）。
func (f *podFollower) openCurLocked() {
	_ = os.MkdirAll(filepath.Dir(f.file), 0o770)
	fh, err := os.OpenFile(f.file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		f.mgr.opts.Logf("logcollect: WARN open %s: %v", f.file, err)
		return
	}
	if st, serr := fh.Stat(); serr == nil {
		f.curSize = st.Size()
	}
	f.cur = fh
	f.curStart, f.curEnd = "", ""
}

// rollLocked 归档活动段为 <file>.1 并把既有滚段整体上移（N 越大越老）。
func (f *podFollower) rollLocked() {
	if f.cur != nil {
		_ = f.cur.Close()
		f.cur = nil
	}
	// 1) 既有滚段 N → N+1（从最大 N 开始改名避免覆盖）；超出上限丢最老段。
	if n := len(f.rolled); n > 0 {
		if n >= MaxSegments {
			old := filepath.Join(f.sess.logsDir, f.rolled[n-1].File)
			_ = os.Remove(old)
			f.rolled = f.rolled[:n-1]
			f.truncated = true
		}
		for i := len(f.rolled) - 1; i >= 0; i-- {
			src := filepath.Join(f.sess.logsDir, f.rolled[i].File)
			dst := filepath.Join(f.sess.logsDir, segmentBaseName(f.pod, f.container, i+2))
			if rerr := os.Rename(src, dst); rerr != nil {
				f.mgr.opts.Logf("logcollect: WARN roll rename %s: %v", src, rerr)
			}
			f.rolled[i].File = segmentBaseName(f.pod, f.container, i+2)
		}
	}
	// 2) 活动段归档为新 1。
	seg := segmentInfo{
		Pod:       f.pod,
		Container: f.container,
		File:      segmentBaseName(f.pod, f.container, 1),
		Start:     f.curStart,
		End:       f.curEnd,
		Restarts:  f.restarts,
		Bytes:     f.curSize,
	}
	if rerr := os.Rename(f.file, filepath.Join(f.sess.logsDir, seg.File)); rerr != nil {
		f.mgr.opts.Logf("logcollect: WARN roll archive %s: %v", f.file, rerr)
	}
	f.rolled = append([]segmentInfo{seg}, f.rolled...)
	if f.truncated {
		f.rolled[len(f.rolled)-1].Truncated = true // 最老段（编号最大）承载 truncated 事实
	}
	// 3) 新活动段。
	f.curSize = 0
	f.curStart, f.curEnd = "", ""
	f.openCurLocked()
}

// appendMarker 把一条标记行写进活动段（标记计入段大小，可触发滚段）。
func (f *podFollower) appendMarker(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := int64(len(text)) + 1
	if f.cur != nil && f.curSize+n > f.mgr.opts.SegmentMaxBytes {
		f.rollLocked()
	}
	if f.cur == nil {
		f.openCurLocked()
	}
	if f.cur == nil {
		return
	}
	_, _ = f.cur.WriteString(text + "\n")
	f.curSize += n
	f.curEnd = ""
}

// takeRestart / putRestart 操作待写重启标记。
func (f *podFollower) takeRestart() *restartPend {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr := f.restartPend
	f.restartPend = nil
	return pr
}

func (f *podFollower) putRestart(pr *restartPend) {
	f.mu.Lock()
	f.restartPend = pr
	f.mu.Unlock()
}

// Restarted 由 session 在观测到 restartCount 增加时调用：断开当前流，
// 重启标记在循环开头落盘后以新容器实例重新跟（续写同一文件，§7.2）。
func (f *podFollower) Restarted(count int32, lastExit string) {
	f.mu.Lock()
	f.restartPend = &restartPend{count: count, lastExit: lastExit}
	f.restarts = count
	sc := f.streamCancel
	f.mu.Unlock()
	f.mgr.opts.Logf("logcollect: follower %s/%s restart event (count=%d exit=%s)", f.pod, f.container, count, lastExit)
	if sc != nil {
		sc()
	}
	select {
	case f.kick <- struct{}{}:
	default:
	}
}

// fetchPrevious 把"上一份容器实例"的日志尾部补进当前段（§8.6 previous 段）。
//
// 命名约定（issue #190 讨论）：**续写同一文件，不新建 <pod>.previous.log**——
// api.listDeployPods 按文件名归并 Pod，多出来的后缀会被当成别的 Pod/容器。
// 去重：SinceTime = 当前段末行时间戳，k8s 只回"我们流断开之后"新产生的行
// （重启多发生在两次重发现之间，那一窗口的崩溃现场只存在于 previous 日志里）。
// 拿不到（previous 未保留 / 权限）按 gap 语义标注缺口，不伪造连续。
func (f *podFollower) fetchPrevious() {
	f.mu.Lock()
	since := f.curEnd
	f.mu.Unlock()
	opts := ports.LogStreamOptions{Container: f.container, Previous: true, Timestamps: true}
	if since != "" {
		if tt, perr := time.Parse(time.RFC3339Nano, since); perr == nil {
			opts.SinceTime = &tt
		}
	}
	// 有界读取：previous 流是非 follow 的有限流，真实 k8s 写完即 EOF；
	// 超时兜底防病态数据源把 run 循环挂死。
	pctx, pcancel := context.WithTimeout(f.ctx, f.mgr.opts.RediscoverInterval)
	stream, err := f.mgr.opts.Source.StreamLogs(pctx, f.sess.ns, f.pod, f.container, opts)
	if err != nil {
		pcancel()
		f.appendMarker(fmt.Sprintf("--- [log gap: %s – %s, previous container log unavailable: %v] ---",
			orUnknown(since), nowRFC3339(), err))
		return
	}
	perr := f.pump(stream)
	pcancel()
	stream.Close()
	if perr != nil && !errors.Is(perr, io.EOF) && f.ctx.Err() == nil {
		f.appendMarker(fmt.Sprintf("--- [log gap: %s – %s, previous container log read error: %v] ---",
			orUnknown(since), nowRFC3339(), perr))
	}
}

// adoptRestarts 记录首次观测到的 restartCount。
// 返回 true 表示"采集开始前就已经重启过"——落一条标注（读者不会误以为文件
// 从 Pod 诞生起就连续），不当作 witnessed restart 出重启标记。
func (f *podFollower) adoptRestarts(count int32) bool {
	f.mu.Lock()
	was := f.restarts
	if f.restarts < 0 {
		f.restarts = count
	}
	f.mu.Unlock()
	if was < 0 && count > 0 {
		f.appendMarker(fmt.Sprintf("--- [pod already restarted #%d before collection started at %s] ---",
			count, nowRFC3339()))
		return true
	}
	return false
}

// Terminated 由 session 在 Pod 从匹配集消失时调用：补 terminated 标记并结束 follower。
func (f *podFollower) Terminated() {
	f.appendMarker(fmt.Sprintf("--- [pod terminated at %s] ---", nowRFC3339()))
	f.cancel()
	f.closeCur()
}

// Stopped 由 session 收尾时调用（collection stopped，§7.2）。
// 此时 session ctx 已取消——只有仍被 session 跟踪（未 terminated）的 follower 会走到这里，
// 标记必须无条件落盘（run 循环可能已退出，appendMarker 会重新打开文件，写完必须关闭，
// 否则 Windows 上句柄泄漏会让产物目录删不掉）。
func (f *podFollower) Stopped(reason string) {
	f.appendMarker(fmt.Sprintf("--- [collection stopped: %s at %s] ---", reason, nowRFC3339()))
	f.cancel()
	f.closeCur()
}

func (f *podFollower) closeCur() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cur != nil {
		_ = f.cur.Close()
		f.cur = nil
	}
}

func (f *podFollower) currentRestarts() int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.restarts
}

// Segments 返回该 follower 的全部段事实（滚段[旧→新] + 活动段），pods.json 用。
func (f *podFollower) Segments() []segmentInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]segmentInfo, 0, len(f.rolled)+1)
	out = append(out, f.rolled...)
	if f.cur != nil || f.curSize > 0 {
		out = append(out, segmentInfo{
			Pod: f.pod, Container: f.container,
			File:     logFileName(f.pod, f.container),
			Start:    f.curStart,
			End:      f.curEnd,
			Restarts: f.restarts,
			Bytes:    f.curSize,
		})
	}
	return out
}

// segmentBaseName 是滚段文件名（".1"…，N 越大越老）。
func segmentBaseName(pod, container string, n int) string {
	if container == "" {
		return pod + "." + strconv.Itoa(n) + ".log"
	}
	return pod + "." + container + "." + strconv.Itoa(n) + ".log"
}

// k8sLineTimestamp 从带时间戳前缀的日志行里取 K8s 时间戳原文（非时间戳行返回 ""）。
func k8sLineTimestamp(line string) string {
	i := strings.IndexByte(line, ' ')
	if i <= 0 {
		return ""
	}
	ts := line[:i]
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		return ""
	}
	return ts
}

func (f *podFollower) lastEnd() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.curEnd
}

func orNone(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
