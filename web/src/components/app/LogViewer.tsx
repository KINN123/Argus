import { useCallback, useMemo, useRef, useState, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { Banner, ErrorState } from '@/components/ui/states'
import { Dialog } from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'
import { useToast } from '@/components/ui/toast'
import { LogToolbar } from '@/components/app/LogToolbar'
import type { ApiErrorBody } from '@/api/types'
import { useFollowScroll } from '@/hooks/useFollowScroll'
import { logMarkerTone } from '@/lib/log-markers'
import { isTqdmProgressLine, splitLogLines, countFoldedRevisions } from '@/lib/log-text'
import { cn, copyText } from '@/lib/utils'

/** 后端 404 的 `detail.reason`：Pod 还没起来 / 还没写日志——不是错误，是「等」（#D）。 */
export function isLogNotReady(error: ApiErrorBody | null | undefined): boolean {
  const reason = (error?.detail as { reason?: string } | undefined)?.reason
  return error?.code === 'NOT_FOUND' && reason === 'log_not_ready'
}

type LineKind = 'plain' | 'time' | 'error' | 'restart' | 'gap' | 'ok'

const TIME_RE = /^(\[?\d{1,2}:\d{2}(?::\d{2})?\]?)\s*/

function classify(line: string): LineKind {
  if (/^---\s*\[container restarted/.test(line)) return 'restart'
  if (/^---\s*\[log gap:/.test(line)) return 'gap'
  if (/ERROR|Traceback|OOMKilled|error=|FAILED/.test(line)) return 'error'
  if (/结论：status=succeeded|accuracy=/.test(line)) return 'ok'
  if (TIME_RE.test(line)) return 'time'
  return 'plain'
}

const LINE_CLASS: Record<LineKind, string> = {
  plain: 'text-log-time',
  time: 'text-log-time',
  error: 'text-log-error',
  restart: 'text-log-warn',
  gap: 'text-log-error',
  ok: 'text-log-ok',
}

/**
 * 日志面板（原型深色终端风，底 #0b1220，design web-and-delivery §4.3）：
 * 行首时间变暗；`--- [container restarted` 琥珀；`--- [log gap:` 红虚线；ERROR/Traceback 红。
 *
 * 运行中的面板由调用方的 `useLogTail` 按游标**追加**文本（不是整块替换）；
 * 这里只负责：工具条（见 `LogToolbar`）、跟随最新 / 上滚暂停、以及终端本体。
 * 不在这里做虚拟滚动（P0 单次 ≤64KiB）；10k 行以上再上 Virtualizer。
 *
 * 「展开」不再把内嵌面板拉高（那样只是把整页撑长，宽度还是原来那一列），
 * 而是换成产物文件同款 `Dialog size="xl"`：固定视口大窗 + 窗内独立滚动（#203）。
 * `stretch` 留给本来就位于弹窗里的调用方（产物文本预览），不渲染展开钮。
 */
export function LogViewer({
  text,
  loading = false,
  error = null,
  coverage,
  live = false,
  ended = false,
  lastUpdatedAt = null,
  appended = 0,
  onRetry,
  source,
  className,
  /** 整页查看器用：滚动区吃满可用高度（44rem 上限只在嵌入形态保留） */
  stretch = false,
  testIdPrefix = 'log',
  /** 日志超过 2 MB，只加载了前 2 MB（见 useLogTail）；给完整文件入口，不静默截断 */
  truncated = false,
  /**
   * 日志还没就绪时「在等什么」（#D）：Pod 名 / 命名空间 / 阶段 / 阻塞原因。
   * 后端返回 `log_not_ready` 时渲染成黄色等待态（不是红色错误），把这些信息一并给出。
   */
  pending = null,
  expandTitle,
  expandDescription,
}: {
  text: string
  loading?: boolean
  error?: ApiErrorBody | null
  coverage?: string | null
  /** 正在追加（attempt / Task 都还没结束） */
  live?: boolean
  /** Task 已到终态：明确告诉用户日志不再更新 */
  ended?: boolean
  lastUpdatedAt?: number | null
  appended?: number
  onRetry?: () => void
  /** 日志文件（显示名 + 查看器链接）；不再用一长串路径当灰字 hint */
  source?: { label: string; href?: string | null; testId?: string }
  className?: string
  stretch?: boolean
  /** 同页可能有多个日志面板（Deploy / Attempt），测试钩子用前缀区分 */
  testIdPrefix?: string
  /** 等待 Pod 就绪的说明（标题 + 可选的 Pod 定位信息行 + 最近事件） */
  pending?: { title: string; lines?: string[]; events?: string[] } | null
  /** 只加载了前 2 MB（服务端单次 64 KiB，页面已续读；更大请打开完整文件） */
  truncated?: boolean
  /** 展开弹窗的标题；缺省用日志文件名（多 Runner 时调用方补上 Runner 名） */
  expandTitle?: ReactNode
  /** 展开弹窗的说明（覆盖区间 / 实时状态）；缺省按 coverage + live/ended 拼一句 */
  expandDescription?: ReactNode
}) {
  const toast = useToast()
  const lines = useMemo(() => splitLogLines(text), [text])
  const foldedRevisions = useMemo(() => countFoldedRevisions(text), [text])
  const follow = useFollowScroll(text, lines.length > 0)
  const notReady = isLogNotReady(error)
  /**
   * 「展开」打开的是弹窗（#203）：内嵌面板不再取消高度上限把整页撑长。
   * 注意展开态下只渲染弹窗里那一份终端——不保留内嵌副本，避免长日志渲染两遍。
   */
  const [expanded, setExpanded] = useState(false)
  const dialogOpen = expanded && !stretch

  /**
   * 弹窗内容在 Radix Portal 的第二次 commit 才挂上（Portal 先 `mounted=false`，layout effect 再置 true），
   * 父组件的 effect 拿到 ref 时还是 null；用回调 ref 在容器**挂载那一刻**贴底，
   * 避免大窗从第 1 行开始、要等下一轮日志才跳到底。
   */
  const attachScroller = useCallback((node: HTMLDivElement | null) => {
    follow.ref.current = node
    if (node) node.scrollTop = node.scrollHeight
  }, [follow.ref])

  /**
   * 关闭弹窗时展开按钮是重新挂载的（内嵌面板在展开态被卸载），Dialog 的「焦点还给触发元素」
   * 因此找不到目标；这里等内嵌面板挂回去后自己把焦点还给展开按钮，键盘用户不会掉到 body。
   */
  const panelRef = useRef<HTMLDivElement>(null)
  const closeDialog = () => {
    setExpanded(false)
    requestAnimationFrame(() => {
      panelRef.current
        ?.querySelector<HTMLButtonElement>(`[data-testid="${testIdPrefix}-expand"]`)
        ?.focus({ preventScroll: true })
    })
  }

  const copyAll = async () => {
    const ok = await copyText(lines.join('\n'))
    toast({ title: ok ? '已复制日志' : '复制失败，请手动选择文本', tone: ok ? 'ok' : 'err' })
  }

  const dialogDescription = expandDescription ?? ([
    coverage ? `覆盖 ${coverage}` : null,
    live ? '实时追加中' : ended ? 'Task 已结束，日志不再更新' : null,
  ].filter(Boolean).join(' · ') || undefined)

  const panel = (
    <div ref={panelRef} className={cn('flex min-w-0 flex-col gap-2', (stretch || dialogOpen) && 'min-h-0 flex-1', className)}>
      <LogToolbar
        testIdPrefix={testIdPrefix}
        source={source}
        live={live}
        ended={ended}
        coverage={coverage}
        lastUpdatedAt={lastUpdatedAt}
        appended={appended}
        following={live && lines.length > 0 ? follow.following : undefined}
        onPause={() => follow.setFollowing(false)}
        onResume={follow.resume}
        onCopy={text ? () => void copyAll() : undefined}
        expanded={expanded}
        onToggleExpand={stretch ? undefined : dialogOpen ? closeDialog : () => setExpanded(true)}
      />

      {truncated ? (
        <Banner
          tone="warn"
          data-testid={`${testIdPrefix}-truncated`}
          title="日志较大，这里只加载了前 2 MB"
          actions={
            source?.href ? (
              <Link to={source.href} className="text-xs font-medium text-primary-text hover:underline">
                打开完整日志
              </Link>
            ) : undefined
          }
        >
          服务端单次最多返回 64 KiB，页面已自动续读；完整原文请以 {source?.label ?? '日志文件'} 为准。
        </Banner>
      ) : null}

      {error && lines.length === 0 ? (
        notReady ? (
          // #D：Pod 还没起来 / 还没写日志。是「等」不是「错」——黄色、带轮询提示与 Pod 定位信息，
          // 不给「重试」按钮（useLogTail 自己会按拍重拉；点了也只是提前一拍）
          <div data-testid={`${testIdPrefix}-pending`} role="status" className={cn(dialogOpen && 'min-h-0 flex-1 overflow-auto')}>
            <Banner tone="warn" title={pending?.title ?? '等待 Pod 就绪，暂无日志'}>
              <span className="block">
                runner 的 Pod 尚未就绪或尚未写入日志，面板会自动刷新。
              </span>
              {pending?.lines?.length ? (
                <dl className="mt-2 grid gap-x-6 gap-y-1 font-mono text-2xs sm:grid-cols-2">
                  {pending.lines.map((line) => {
                    const [k, ...rest] = line.split('=')
                    return (
                      <div key={line} className="flex gap-2">
                        <dt className="shrink-0 text-fg-3">{k}</dt>
                        <dd className="min-w-0 break-all text-fg">{rest.join('=')}</dd>
                      </div>
                    )
                  })}
                </dl>
              ) : null}
              {pending?.events?.length ? (
                <ul className="mt-2 space-y-0.5 text-2xs text-fg-2" data-testid={`${testIdPrefix}-pending-events`}>
                  {pending.events.map((e) => (
                    <li key={e} className="break-all">
                      <span className="text-fg-3" aria-hidden>· </span>
                      {e}
                    </li>
                  ))}
                </ul>
              ) : null}
            </Banner>
          </div>
        ) : (
          <ErrorState error={error} onRetry={onRetry} compact />
        )
      ) : (
        <>
          {error ? (
            <p role="alert" className="text-xs text-danger-text">
              {error.code}：{error.message}（已收到的日志保留，下一轮会自动重试）
            </p>
          ) : null}
          <div
            className={cn(
              'relative min-w-0 overflow-hidden rounded-md bg-terminal',
              (stretch || dialogOpen) && 'flex min-h-0 flex-1 flex-col',
            )}
          >
            {loading && lines.length === 0 ? (
              <div className="flex flex-col gap-2 p-4">
                {Array.from({ length: 6 }).map((_, i) => (
                  <Skeleton key={i} className="h-3 bg-white/10" />
                ))}
              </div>
            ) : lines.length === 0 ? (
              <p className="px-4 py-6 text-center text-xs text-log-muted">还没有日志</p>
            ) : (
              <div
                ref={attachScroller}
                onScroll={follow.onScroll}
                data-testid={`${testIdPrefix}-scroller`}
                className={cn(
                  'overflow-auto px-4 py-3 font-mono text-xs leading-[22px]',
                  stretch || dialogOpen
                    ? 'min-h-0 flex-1'
                    : live
                      ? 'max-h-[28rem]'
                      : 'max-h-[36rem]',
                )}
                role="log"
                aria-live="off"
              >
                {lines.map((line, index) => {
                  // 平台标记行（restart / gap / terminated / collection stopped）：分隔样式，
                  // 行内容原样输出（用户要复制去搜）。不染底、不加框——一条黄字 + 两侧发丝线够了，
                  // 染底圆角条在黑底上像一张不可点的告警卡。
                  const markerTone = logMarkerTone(line)
                  if (markerTone) {
                    return (
                      <div
                        key={index}
                        data-testid="log-marker"
                        data-marker-tone={markerTone}
                        className={cn(
                          'my-1 flex items-center gap-3 text-center text-xs',
                          markerTone === 'warn' && 'text-log-warn',
                          markerTone === 'danger' && 'text-log-error',
                          markerTone === 'neutral' && 'text-log-muted',
                        )}
                      >
                        <span className="h-px flex-1 bg-white/10" aria-hidden />
                        <span className="whitespace-pre-wrap break-all">{line}</span>
                        <span className="h-px flex-1 bg-white/10" aria-hidden />
                      </div>
                    )
                  }
                  const kind = classify(line)
                  const match = TIME_RE.exec(line)
                  const progress = isTqdmProgressLine(line)
                  return (
                    <div
                      key={index}
                      data-testid={`${testIdPrefix}-line`}
                      data-log-progress={progress ? 'tqdm' : undefined}
                      className={cn(
                        'w-max min-w-full whitespace-pre',
                        LINE_CLASS[kind],
                        progress && 'text-log-ok',
                        kind === 'restart' && 'border-l-[3px] border-warn pl-2',
                        kind === 'gap' && 'border-l-[3px] border-danger pl-2',
                      )}
                    >
                      {match ? (
                        <>
                          <span className="text-log-muted">{match[0].trim()}</span>
                          {line.slice(match[0].length)}
                        </>
                      ) : (
                        line
                      )}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
          {foldedRevisions > 0 ? (
            <p data-testid={`${testIdPrefix}-folded`} className="text-2xs leading-4 text-fg-3">
              已按终端语义折叠 {foldedRevisions} 次回车（\r）进度刷新，只显示最后一次；下载仍是原始文件。
            </p>
          ) : null}
        </>
      )}
    </div>
  )

  if (!dialogOpen) return panel

  return (
    <Dialog
      open
      onClose={closeDialog}
      size="xl"
      title={expandTitle ?? (source?.label ? <span className="break-all font-mono text-sm">{source.label}</span> : '日志')}
      description={dialogDescription}
    >
      {panel}
    </Dialog>
  )
}
