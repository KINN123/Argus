import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { ArrowRight, RefreshCw } from 'lucide-react'
import { api } from '@/api'
import type { QueueStatus } from '@/api/types'
import { PoolPanel } from '@/components/app/PoolPanel'
import { TasksTable } from '@/components/app/TasksTable'
import { Button } from '@/components/ui/button'
import { KpiSkeleton } from '@/components/ui/skeleton'
import { ErrorState } from '@/components/ui/states'
import { useAsync } from '@/hooks/useAsync'
import { useInterval } from '@/hooks/useInterval'
import { formatClock, formatNumber } from '@/lib/utils'
import { cn } from '@/lib/utils'

/**
 * 概览（D-62：与 Task 列表合并）。
 *
 * 刷新口径（web-and-delivery §2 + §2.4「列表不会自动刷新」）：
 *  - 排队摘要 = 一次 `queue-status`，便宜，每 30 秒自动重拉；
 *  - KPI = `getDashboardStats()`（真实接口下是 tasks ×200 + runners + queue-status 三次请求），每 60 秒；
 *    两者都在页面不可见时不打，出错时停掉等手动刷新；
 *  - Task 表不自动刷新，页头「刷新」一键重拉三路。
 *
 * 自明性（2026-12-01 识图审计）：
 *  - KPI 四卡是**真入口**：点进行中 → 列表筛执行中，点排队 → 集群页（卡内就有 runner 名与「看队列」），
 *    点成功率 → 列表筛失败，点 Runner 数 → Runner 目录；hover 有底色，不再"长得像入口却不可点"；
 *  - 排队信息只出现一次（在 KPI 卡里），不再有全宽横幅；
 *  - 没有教用户看界面的话——刷新机制一句话都不解释，更新时间缩进角落。
 */
const QUEUE_POLL_MS = 30_000
const STATS_POLL_MS = 60_000

export function DashboardPage() {
  const statsQuery = useAsync(() => api.getDashboardStats(), [])
  const queueQuery = useAsync(() => api.getQueueStatus(), [])
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null)
  /** 传给表格的刷新信号：页头「刷新」时 +1，表格据此重拉列表与列筛选候选值 */
  const [tableRefreshKey, setTableRefreshKey] = useState(0)

  const stats = statsQuery.data
  const queue: QueueStatus | null = queueQuery.data ?? null
  const loading = statsQuery.loading
  const error = statsQuery.error ?? queueQuery.error

  useEffect(() => {
    if (statsQuery.data || queueQuery.data) setUpdatedAt(new Date())
  }, [statsQuery.data, queueQuery.data])

  useInterval(queueQuery.reload, queueQuery.error ? null : QUEUE_POLL_MS)
  useInterval(statsQuery.reload, statsQuery.error ? null : STATS_POLL_MS)

  const refreshAll = () => {
    statsQuery.reload()
    queueQuery.reload()
    setTableRefreshKey((key) => key + 1)
  }

  const waitingRunners = queue?.waiting?.runners ?? []
  const firstWaiting = waitingRunners[0]

  return (
    <>
      {/* 页头只留动作：标题就是面包屑里那个「概览」，不再重复一个大 H1（也不放 h1，避免与面包屑重复） */}
      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button
          variant="secondary"
          icon={<RefreshCw className="size-4" aria-hidden />}
          data-testid="overview-refresh"
          aria-label="刷新 KPI 与 Task 列表"
          onClick={refreshAll}
        >
          刷新
        </Button>
        <Link to="/submit">
          <Button variant="primary" data-testid="new-task">
            新建 Task
          </Button>
        </Link>
      </div>

      {error ? <ErrorState error={error} onRetry={refreshAll} /> : null}

      <section className="grid grid-cols-2 gap-3 xl:grid-cols-4 xl:gap-4" aria-label="概览指标">
        {loading && !stats ? (
          <>
            <KpiSkeleton />
            <KpiSkeleton />
            <KpiSkeleton />
            <KpiSkeleton />
          </>
        ) : (
          <>
            {/* 没有数据时显示「—」而不是 0：首次加载失败时上面已经有错误条，
                再摆四个 0 会让人以为「真的一个 Task 都没有」（刷新失败会保留旧数据，走不到这里） */}
            <KpiLink
              label="进行中 Task"
              value={stats ? formatNumber(stats.active_tasks) : '—'}
              to="/?status=running,queued,submitted,cancelling"
            />
            <KpiLink
              label="排队中的 Runner"
              value={stats ? formatNumber(stats.queued_runners) : '—'}
              to="/clusters"
              dataTestId="queue-summary"
              hint={firstWaiting ? `${firstWaiting.name}${waitingRunners.length > 1 ? ` 等 ${waitingRunners.length} 个` : ''}` : undefined}
              linkLabel="看队列"
              linkTestId="queue-link"
            />
            <KpiLink
              label="终态成功率"
              value={stats?.success_rate == null ? '—' : `${Math.round(stats.success_rate * 100)}%`}
              to="/?status=failed,service_unavailable"
              hint="成功 / 已结束 Task"
            />
            <KpiLink label="已注册 Runner" value={stats ? formatNumber(stats.runner_count) : '—'} to="/runners" dataTestId="go-runners" />
          </>
        )}
      </section>

      {updatedAt ? (
        <p data-testid="overview-updated" className="-mt-2 text-right text-2xs tabular-nums text-fg-3">
          更新于 {formatClock(updatedAt.toISOString())}
        </p>
      ) : null}

      {/* 资源池（观测层）：卡数三口径 / 队列双口径 / 服务 / 阻塞，四路数据 30s 自轮询；
          概览页页头「刷新」也会带它重拉（refreshKey）。 */}
      <PoolPanel refreshKey={tableRefreshKey} />

      {/* 全量 Task 表（真分页 + 列筛选，条件都在 URL 上） */}
      <TasksTable refreshKey={tableRefreshKey} />
    </>
  )
}

/**
 * KPI 卡 = 链接入口：hover 有底色、行尾 ›，一眼知道能点；数字仍是主角。
 * （原来是无边框静态卡，与可交互元素同一套视觉语言，被两位审阅者列为"像可点但不可点"。）
 */
function KpiLink({
  label,
  value,
  hint,
  to,
  dataTestId,
  linkLabel,
  linkTestId,
}: {
  label: string
  value: string
  hint?: string
  to: string
  dataTestId?: string
  /** 卡内右下的动作词（缺省 = hint 本身就是动作提示，如「查看失败的 Task」） */
  linkLabel?: string
  linkTestId?: string
}) {
  return (
    <Link
      to={to}
      data-testid={dataTestId}
      className={cn(
        'group flex min-w-0 flex-col gap-1 rounded-lg border border-line bg-surface px-4 py-3 shadow-xs transition-colors duration-150',
        'hover:border-primary/30 hover:bg-primary-weak/40 focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50',
        'sm:px-5 sm:py-4',
      )}
    >
      <span className="text-xs font-medium text-fg-3">{label}</span>
      <span className="flex flex-wrap items-baseline gap-x-2">
        <span className="text-xl font-semibold leading-none tabular-nums tracking-tight text-fg sm:text-2xl">{value}</span>
        {hint ? <span className="min-w-0 truncate text-2xs text-fg-3">{hint}</span> : null}
      </span>
      <span className="mt-0.5 inline-flex items-center gap-1 text-2xs font-medium text-primary-text" data-testid={linkTestId}>
        {linkLabel ?? '查看'}
        <ArrowRight className="size-3 transition-transform group-hover:translate-x-0.5" aria-hidden />
      </span>
    </Link>
  )
}
