import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { ArrowUpRight, Plus, RefreshCw, Server } from 'lucide-react'
import { api } from '@/api'
import type { QueueStatus } from '@/api/types'
import { KpiCard } from '@/components/app/KpiCard'
import { PageHeader } from '@/components/app/PageHeader'
import { TasksTable } from '@/components/app/TasksTable'
import { Button } from '@/components/ui/button'
import { KpiSkeleton } from '@/components/ui/skeleton'
import { ErrorState } from '@/components/ui/states'
import { useAsync } from '@/hooks/useAsync'
import { useInterval } from '@/hooks/useInterval'
import { formatClock, formatNumber } from '@/lib/utils'

/**
 * 概览（D-62：与 Task 列表合并）。
 *
 * 一页两段，**都是主内容**：
 *  1. KPI 四卡 + 一行「排队中的 runner」摘要；
 *  2. 全量 Task 表（真分页 + Excel 式列筛选，条件全在 URL 上）。
 *
 * 数据分三路拉、互不阻塞：`getDashboardStats`（KPI）、`getQueueStatus`（排队摘要）、
 * `TasksTable` 自己的 `listTasks` + `listTaskFacets`（表与列筛选候选值）。
 * KPI 先出来、表后出来（或反过来）都是正常现象，两边各有 skeleton。
 *
 * 刷新口径（design/impl/web-and-delivery §2 路由表「GET /queue-status 30s 轮询」+ §2.4「列表不会自动刷新」）：
 *  - 排队摘要 = 一次 `queue-status`，便宜，**每 30 秒**自动重拉；
 *  - KPI = `getDashboardStats()`（真实接口下是 tasks ×200 + runners + queue-status 三次请求），**每 60 秒**；
 *    两者都在页面不可见时不打（见 `useInterval`），出错时停掉等用户手动刷新；
 *  - Task 表 = 用户正在筛、在翻的东西，**不自动刷新**，点「刷新」或改筛选才更新；
 *  - 页头的「刷新」一键把三路都重拉，KPI 下方标出更新时间。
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

  return (
    <>
      <PageHeader
        title="概览"
        actions={
          <>
            <Button
              variant="ghost"
              icon={<RefreshCw className="size-4" aria-hidden />}
              data-testid="overview-refresh"
              aria-label="刷新概览"
              title="刷新 KPI 与 Task 列表"
              onClick={refreshAll}
            />
            <Link to="/runners">
              <Button variant="ghost" icon={<Server className="size-4" aria-hidden />} data-testid="go-runners">
                Runner 目录
              </Button>
            </Link>
            <Link to="/submit">
              <Button variant="primary" data-testid="new-task" icon={<Plus className="size-4" aria-hidden />}>
                新建 Task
              </Button>
            </Link>
          </>
        }
      />

      {error ? <ErrorState error={error} onRetry={refreshAll} /> : null}

      <section className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4" aria-label="概览指标">
        {loading && !stats ? (
          <>
            <KpiSkeleton />
            <KpiSkeleton />
            <KpiSkeleton />
            <KpiSkeleton />
          </>
        ) : (
          <>
            <KpiCard label="进行中 Task" value={formatNumber(stats?.active_tasks ?? 0)} />
            <KpiCard label="待调度 Runner" value={formatNumber(stats?.queued_runners ?? 0)} />
            <KpiCard
              label="成功率（终态 Task）"
              value={stats?.success_rate == null ? '—' : `${Math.round(stats.success_rate * 100)}%`}
              hint={`24h 失败 ${formatNumber(stats?.failed_24h ?? 0)}`}
            />
            <KpiCard label="已注册 Runner" value={formatNumber(stats?.runner_count ?? 0)} />
          </>
        )}
      </section>

      {updatedAt ? (
        <p data-testid="overview-updated" className="-mt-1 text-2xs text-fg-3">
          KPI 更新于 {formatClock(updatedAt.toISOString())} · 每 30–60 秒自动刷新；Task 列表不自动刷新，点「刷新」更新
        </p>
      ) : null}

      {/* 有 runner 真的在排队才显示这一行（0 个的横条是噪音） */}
      {waitingRunners.length > 0 ? (
        <div
          data-testid="queue-summary"
          className="flex flex-wrap items-center gap-2 rounded-lg bg-surface-2 px-4 py-2 text-2xs text-fg-3"
        >
          <span className="text-fg-2">排队中的 runner：{waitingRunners.length} 个</span>
          <span aria-hidden>·</span>
          <span className="min-w-0 truncate" title={waitingRunners.map((runner) => runner.name).join('、')}>
            {waitingRunners
              .slice(0, 3)
              .map((runner) => runner.name)
              .join('、')}
            {waitingRunners.length > 3 ? ` 等 ${waitingRunners.length} 个` : ''}
          </span>
          <Link
            to="/clusters"
            className="ml-auto inline-flex h-8 items-center gap-1 text-primary-text hover:underline"
            data-testid="queue-link"
          >
            看队列
            <ArrowUpRight className="size-3" aria-hidden />
          </Link>
        </div>
      ) : null}

      {/* 全量 Task 表（真分页 + 列筛选，条件都在 URL 上） */}
      <TasksTable refreshKey={tableRefreshKey} />
    </>
  )
}
