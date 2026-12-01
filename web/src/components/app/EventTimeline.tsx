import { useEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown } from 'lucide-react'
import type { SseStatus } from '@/api/sse'
import type { TaskEvent } from '@/api/types'
import {
  EVENT_TYPE_CN,
  deployStateMeta,
  runnerStatusMeta,
  taskStatusMeta,
} from '@/lib/status'
import { cn, formatClock } from '@/lib/utils'

/**
 * 连接态**唯一口径**（B5）：页内横幅、事件区小字都从这里取，不再各自读 `SseStatus` 后各写一套文案。
 *
 * 只保留三态；「Task 已结束」不是连接态，是页面事实（`ended`），单独表达。
 */
export type ConnectionState = 'connecting' | 'live' | 'reconnecting'

export function connectionStateOf(status: SseStatus): ConnectionState {
  if (status === 'open') return 'live'
  if (status === 'connecting') return 'connecting'
  // reconnecting / polling / closed 都是「现在没连上」：降级轮询也算重连中，不另造第四态
  return 'reconnecting'
}

export const CONNECTION_LABEL: Record<ConnectionState, string> = {
  connecting: '正在连接事件流…',
  live: '实时更新中',
  reconnecting: '连接断开，正在自动重连',
}

/**
 * 事件圆点按**结果**着色（`to`），没有 `to` 才按事件类型。
 * 原来只按类型：`runner_finished` 一律绿点，于是「seq 3：失败」顶着绿点（识图审计：两位审阅者都指出
 * 整屏唯一的失败事件零红色语义）。
 */
function dotClass(event: TaskEvent): string {
  const to = event.to
  if (to && (event.type === 'runner_finished' || event.type === 'runner_started' || event.type === 'state_changed')) {
    if (to === 'failed') return 'bg-danger'
    if (to === 'succeeded') return 'bg-success'
    if (to === 'canceled' || to === 'skipped') return 'bg-fg-3'
    if (to === 'running' || to === 'preparing') return 'bg-primary'
    if (to === 'cancelling') return 'bg-warn'
  }
  if (event.type === 'task_finished') {
    if (to === 'failed' || to === 'service_unavailable') return 'bg-danger'
    if (to === 'succeeded') return 'bg-success'
    return 'bg-fg-3'
  }
  switch (event.type) {
    case 'submitted':
    case 'exports_harvested':
      return 'bg-line-strong'
    case 'runner_started':
    case 'state_changed':
      return 'bg-primary'
    case 'runner_finished':
    case 'clean_finished':
    case 'task_finished':
    case 'report.written':
      return 'bg-success'
    case 'cleanup_failed':
      return 'bg-warn'
    case 'resync_required':
      return 'bg-danger'
    default:
      return 'bg-line-strong'
  }
}

/** 状态 token → 人话（按事件类别取对应词典；未知值原样保留） */
function tokenLabel(event: TaskEvent, token: string | null | undefined): string {
  if (!token) return '开始'
  if (event.type === 'task_finished') return taskStatusMeta(token).label
  if (event.type === 'runner_finished' || event.type === 'runner_started') return runnerStatusMeta(token).label
  if (event.type === 'clean_finished') return deployStateMeta(token).label
  return token
}

/**
 * 事件文案：契约里状态转移在 `from` / `to`，说明性文字在 `payload.text`。
 *
 * B4：写给用户做判断 —— 不出现 `∅ → submitted` 这种协议写法，状态 token 一律翻成中文。
 * 能对上 runner 名就写名字（`accuracy-dataset-a 开始执行`），`seq 3` 只在读屏/排障时才有意义。
 */
function eventText(event: TaskEvent, runnerName: (seq: number | null | undefined) => string | undefined): string {
  const payload = event.payload ?? {}
  const text = typeof payload['text'] === 'string' ? payload['text'] : null
  const seq = event.runner_seq
  const who = (fallback: string) => (seq != null ? (runnerName(seq) ?? `seq ${seq}`) : fallback)
  if (text) return text

  if (event.type === 'submitted') {
    const trigger = typeof payload['trigger'] === 'string' ? payload['trigger'] : null
    if (trigger === 'retry') return `第 ${event.attempt_no ?? ''} 次尝试已创建（重试：重新部署并全量重跑）`
    const total = typeof payload['runner_count'] === 'number' ? payload['runner_count'] : null
    return total == null ? '已提交，等待执行' : `已提交 · 管道共 ${total} 个 runner`
  }
  if (event.type === 'runner_finished') {
    const code = typeof payload['error_code'] === 'string' ? payload['error_code'] : null
    const base = `${who('runner')}：${tokenLabel(event, event.to)}`
    return code ? `${base} · ${code}` : base
  }
  if (event.type === 'runner_started') return `${who('runner')} 开始执行`
  if (event.type === 'exports_harvested') return `${who('runner')} 的 exports 已收集`
  if (event.type === 'task_finished') return `Task 已结束 · ${tokenLabel(event, event.to)}`
  if (event.type === 'report.written') return '报告已生成'
  if (event.type === 'clean_finished') return 'service-clean 完成（拆除收口）'
  if (event.type === 'cleanup_failed') return 'service-clean 失败（不影响 Task 终态，进重放清单）'

  const base = EVENT_TYPE_CN[event.type] ?? event.type
  if (event.from || event.to) {
    return `${base}：${tokenLabel(event, event.from)} → ${tokenLabel(event, event.to)}`
  }
  if (event.reason) return `${base}（${event.reason}）`
  return base
}

/** 不超过这个条数就全部展示，不分关键 / 过程 */
const SHOW_ALL_LIMIT = 8

/**
 * 关键事件 = 能改变判断的那几类：提交、开始跑、落终态、失败、清理、需要重建。
 * `runner_started` / `exports_harvested` / `report.written` 这类过程事件把 6 个节点的管道又回放一遍，
 * 18 条里失败的只有 1 条（识图审计）——默认只给关键的，其余折叠进「展开全部」。
 */
function isKeyEvent(event: TaskEvent): boolean {
  switch (event.type) {
    case 'submitted':
    case 'task_finished':
    case 'clean_finished':
    case 'cleanup_failed':
    case 'resync_required':
      return true
    case 'runner_finished':
      return event.to !== 'succeeded'
    case 'state_changed':
      return event.to === 'running' || event.to === 'cancelling' || event.to === 'failed' || event.to === 'canceled'
    default:
      return false
  }
}

export function EventTimeline({
  events,
  connection,
  ended = false,
  runnerName,
}: {
  events: TaskEvent[]
  connection: ConnectionState
  /** Task 已终态：事件是历史回放，不再推送 */
  ended?: boolean
  /** seq → runner 名（详情页把当前 attempt 的 runners 传进来；目录等没有 runner 的地方不传） */
  runnerName?: (seq: number | null | undefined) => string | undefined
}) {
  const listRef = useRef<HTMLOListElement>(null)
  const [expanded, setExpanded] = useState(false)

  const collapsible = events.length > SHOW_ALL_LIMIT
  const visible = useMemo(() => {
    if (!collapsible || expanded) return events
    return events.filter(isKeyEvent)
  }, [events, collapsible, expanded])
  const hiddenCount = events.length - visible.length

  /*
   * 自动滚到最新：只滚**列表自己**。原来对底部哨兵 `scrollIntoView`，它会把整个 <main> 一起拖到底——
   * 执行细节页一打开 scrollTop 就是 1800+，页头、执行概览、管道时间线全被滚出视口
   * （实测 1833 / 2725；识图审计的执行细节截图因此全是被滚走后的中段）。
   */
  useEffect(() => {
    const list = listRef.current
    if (!list) return
    list.scrollTop = list.scrollHeight
  }, [visible.length, expanded])

  return (
    <div className="flex min-w-0 flex-col gap-2">
      <div className="flex items-center gap-2 text-xs text-fg-3">
        {ended ? (
          <span>历史事件</span>
        ) : connection === 'live' ? (
          <span className="inline-flex items-center gap-1.5 text-success-text">
            <span className="live-dot" aria-hidden />
            实时更新中
          </span>
        ) : (
          <span className={connection === 'reconnecting' ? 'text-warn-text' : undefined}>
            {CONNECTION_LABEL[connection]}
          </span>
        )}
        <span className="ml-auto tabular-nums">共 {events.length} 条</span>
      </div>

      {events.length === 0 ? (
        <p className="py-4 text-center text-xs text-fg-3">还没有事件</p>
      ) : (
        /* 竖向时间线：时间列 · 圆点 + 连接线 · 事件文案。
           `role="list"`：Tailwind preflight 把 ol 的 list-style 清掉了，显式补回列表语义。 */
        <ol ref={listRef} role="list" className="max-h-[22rem] overflow-y-auto pr-1">
          {visible.map((event, index) => {
            const first = index === 0
            const last = index === visible.length - 1
            const failed =
              event.to === 'failed' || event.to === 'service_unavailable' || event.type === 'resync_required'
            return (
              <li key={`${event.seq}-${event.type}`} className="relative flex gap-3 pb-4 last:pb-0">
                <span className="w-14 shrink-0 font-mono text-2xs leading-5 text-fg-3">{formatClock(event.at)}</span>
                <span className="relative flex w-3.5 shrink-0 justify-center" aria-hidden>
                  {/* 连接线贯穿整行；首行从圆点中心起、末行到圆点中心止。
                      圆点用与卡面同色的描边把线"截断"，不需要 ring（审计只认两级阴影）。 */}
                  <span
                    className={cn(
                      'absolute w-px bg-line-soft',
                      first ? 'top-2.5 bottom-0' : last ? 'top-0 h-2.5' : 'inset-y-0',
                    )}
                  />
                  <span
                    className={cn(
                      'relative mt-1 box-content size-1.5 rounded-full border-[3px] border-surface',
                      dotClass(event),
                    )}
                  />
                </span>
                <p className={cn('min-w-0 flex-1 text-xs leading-5', failed ? 'font-medium text-danger-text' : 'text-fg-2')}>
                  {eventText(event, runnerName ?? (() => undefined))}
                </p>
              </li>
            )
          })}
        </ol>
      )}
      {hiddenCount > 0 ? (
        <button
          type="button"
          data-testid="events-expand-all"
          aria-expanded={expanded}
          onClick={() => setExpanded(true)}
          className="inline-flex h-8 items-center gap-1 self-start text-xs font-medium text-primary-text hover:underline"
        >
          <ChevronDown className="size-3.5" aria-hidden />
          展开全部 {events.length} 条（另有 {hiddenCount} 条过程事件）
        </button>
      ) : expanded && collapsible ? (
        <button
          type="button"
          onClick={() => setExpanded(false)}
          className="inline-flex h-8 items-center gap-1 self-start text-xs font-medium text-primary-text hover:underline"
        >
          只看关键事件
        </button>
      ) : null}
    </div>
  )
}
