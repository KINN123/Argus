import { useMemo } from 'react'
import { ErrorState } from '@/components/ui/states'
import { Skeleton } from '@/components/ui/skeleton'
import { useToast } from '@/components/ui/toast'
import { LogToolbar } from '@/components/app/LogToolbar'
import type { ApiErrorBody } from '@/api/types'
import { useFollowScroll } from '@/hooks/useFollowScroll'
import { logMarkerTone } from '@/lib/log-markers'
import { cn, copyText } from '@/lib/utils'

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
}) {
  const toast = useToast()
  const lines = useMemo(() => (text ? text.split('\n') : []), [text])
  const follow = useFollowScroll(text, lines.length > 0)

  const copyAll = async () => {
    const ok = await copyText(text)
    toast({ title: ok ? '已复制日志' : '复制失败，请手动选择文本', tone: ok ? 'ok' : 'err' })
  }

  return (
    <div className={cn('flex min-w-0 flex-col gap-2', stretch && 'min-h-0 flex-1', className)}>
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
      />

      {error && lines.length === 0 ? (
        <ErrorState error={error} onRetry={onRetry} compact />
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
              stretch && 'flex min-h-0 flex-1 flex-col',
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
                ref={follow.ref}
                onScroll={follow.onScroll}
                data-testid={`${testIdPrefix}-scroller`}
                className={cn(
                  'overflow-auto px-4 py-3 font-mono text-xs leading-[22px]',
                  stretch ? 'min-h-0 flex-1' : live ? 'max-h-[28rem]' : 'max-h-[36rem]',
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
                  return (
                    <div
                      key={index}
                      data-testid={`${testIdPrefix}-line`}
                      className={cn(
                        'whitespace-pre-wrap break-all',
                        LINE_CLASS[kind],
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
        </>
      )}
    </div>
  )
}
