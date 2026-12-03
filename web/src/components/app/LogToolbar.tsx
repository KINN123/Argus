import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { ArrowUpRight, Copy, Maximize2, Minimize2, Pause, Play } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { cn, formatClock } from '@/lib/utils'

/**
 * 日志面板的工具条（runner 日志与部署 Pod 日志共用同一套，别再各写一份）：
 *
 * ```
 * [stdout.log ↗]  ● 追加中 · 覆盖区间 … · 最后更新 22:59:21        [跟随中 ⏸] [复制] [下载 .log]
 * ```
 *
 * 纪律（识图审计后定）：
 *  - 一个文件在一屏只出现一次，而且出现成**可点的链接**（↗ = 打开整页查看器）；
 *    不再把一长串路径当灰字 hint 摆在这里；
 *  - "日志还活着"只用一个信号表达：`● 追加中`；「已追加 N 行」只给读屏；
 *  - 已结束的日志不显示跟随开关和"最后更新"——没有东西可跟随（原来同一个工具条里
 *    左边写"不再更新"、右边却默认勾着"跟随最新"，自相矛盾）；
 *  - 动作是描边小按钮，不是和说明文字同色的灰字。
 */
export function LogToolbar({
  testIdPrefix,
  source,
  live = false,
  ended = false,
  coverage,
  lastUpdatedAt = null,
  appended = 0,
  following,
  onPause,
  onResume,
  onCopy,
  copying = false,
  /** 展开为大窗（issue #190 讨论补充）：给了 onToggleExpand 就渲染展开/收起按钮 */
  expanded = false,
  onToggleExpand,
  children,
  className,
}: {
  testIdPrefix: string
  /** 日志文件：显示名 + 可选的查看器链接（给了就渲染成 ↗ 链接） */
  source?: { label: string; href?: string | null; testId?: string }
  live?: boolean
  /** Task 已到终态：明确告诉用户日志不再更新 */
  ended?: boolean
  coverage?: string | null
  lastUpdatedAt?: number | null
  appended?: number
  /** 跟随状态；`live=false` 或没有内容时不渲染开关 */
  following?: boolean
  onPause?: () => void
  onResume?: () => void
  onCopy?: () => void
  copying?: boolean
  /** 展开为大窗：在弹窗里查看（固定视口、内部滚动），不再把内嵌面板拉高 */
  expanded?: boolean
  onToggleExpand?: () => void
  /** 面板特有的额外动作（下载 .log / 先看最新 …） */
  children?: ReactNode
  className?: string
}) {
  const showFollow = live && following !== undefined
  return (
    <div className={cn('flex flex-wrap items-center gap-x-3 gap-y-2', className)}>
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs text-fg-3">
        {source ? (
          source.href ? (
            <Link
              to={source.href}
              data-testid={source.testId}
              className="inline-flex h-8 max-w-full items-center gap-1 break-all font-mono text-xs text-primary-text hover:underline"
            >
              <span className="truncate">{source.label}</span>
              <ArrowUpRight className="size-3 shrink-0" aria-hidden />
              <span className="sr-only">查看</span>
            </Link>
          ) : (
            <span data-testid={source.testId} className="truncate font-mono text-xs text-fg-2" title={source.label}>
              {source.label}
            </span>
          )
        ) : null}
        {live ? (
          <span data-testid={`${testIdPrefix}-live`} className="inline-flex items-center gap-1.5 text-success-text">
            <span className="live-dot" aria-hidden />
            追加中
          </span>
        ) : null}
        {ended ? <span data-testid={`${testIdPrefix}-ended`}>Task 已结束，日志不再更新</span> : null}
        {coverage ? <span className="font-mono">覆盖 {coverage}</span> : null}
        {lastUpdatedAt != null && !ended ? (
          <span data-testid={`${testIdPrefix}-last-updated`} className="font-mono tabular-nums">
            最后更新 {formatClock(new Date(lastUpdatedAt).toISOString())}
          </span>
        ) : null}
        {appended > 0 ? (
          <span data-testid={`${testIdPrefix}-appended`} className="sr-only" aria-live="polite">
            已追加 {appended} 行
          </span>
        ) : null}
      </div>

      <div className="ml-auto flex flex-wrap items-center gap-1.5">
        {children}
        {showFollow ? (
          following ? (
            <Button
              size="sm"
              variant="secondary"
              data-testid={`${testIdPrefix}-follow-toggle`}
              aria-pressed="true"
              title="新日志到达时自动滚到底部；上滚会自动暂停"
              icon={<Pause className="size-3.5" aria-hidden />}
              onClick={onPause}
            >
              跟随中
            </Button>
          ) : (
            <Button
              size="sm"
              variant="secondary"
              data-testid={`${testIdPrefix}-follow-paused`}
              aria-pressed="false"
              className="border-warn/40 text-warn-text hover:bg-warn-weak hover:text-warn-text"
              icon={<Play className="size-3.5" aria-hidden />}
              onClick={onResume}
            >
              已暂停跟随 · 回到底部
            </Button>
          )
        ) : null}
        {onToggleExpand ? (
          <Button
            size="sm"
            variant="secondary"
            data-testid={`${testIdPrefix}-expand`}
            aria-pressed={expanded ? 'true' : 'false'}
            title={expanded ? '关闭大窗，回到内嵌视图' : '在弹窗中查看（固定视口，日志内部滚动）'}
            icon={
              expanded ? (
                <Minimize2 className="size-3.5" aria-hidden />
              ) : (
                <Maximize2 className="size-3.5" aria-hidden />
              )
            }
            onClick={onToggleExpand}
          >
            {expanded ? '收起' : '展开'}
          </Button>
        ) : null}
        {onCopy ? (
          <Button size="sm" variant="secondary" loading={copying} icon={<Copy className="size-3.5" aria-hidden />} onClick={onCopy}>
            复制
          </Button>
        ) : null}
      </div>
    </div>
  )
}
