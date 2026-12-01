import { useCallback, useEffect, useMemo, useRef, useState, type MouseEvent } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { Search, X } from 'lucide-react'
import type { ColumnDef } from '@tanstack/react-table'
import { api } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, Task, TaskFacets } from '@/api/types'
import { TaskStatusDot } from '@/components/app/StatusBadge'
import { Button } from '@/components/ui/button'
import { Card, CardHeader } from '@/components/ui/card'
import { DataTable } from '@/components/ui/data-table'
import { FacetFilter } from '@/components/ui/facet-filter'
import { Input } from '@/components/ui/input'
import { PAGE_SIZES, Pagination } from '@/components/ui/pagination'
import { TableSkeleton } from '@/components/ui/skeleton'
import { EmptyState, ErrorState } from '@/components/ui/states'
import { taskStatusMeta } from '@/lib/status'
import { cn, formatDateTime, formatDuration, formatRelative, runDuration } from '@/lib/utils'

/**
 * 全量 Task 表（D-62：从运行列表搬到概览，与 KPI 同页共存）。
 *
 * v2（D-73）：数据来自 `GET /tasks`（Task 投影，计数取 `runner_counts`）；
 * facets 只有 status / submitter / runner 三个维度（`kind` 随占位 Run 概念取消）。
 *
 * D-61：真分页 + Excel 式表头列筛选。
 *  - `GET /tasks?page=&page_size=&status=a,b&submitter=dev,qa&runner=` → 一页 items + `total`
 *  - `GET /tasks/facets?同样过滤` → 表头下拉的候选值与计数（**每次筛选变化都重拉**）
 *
 * 状态全进 URL：`page` / `page_size` / `status` / `submitter` / `runner` / `q`。
 * 改筛选一律**重置到第 1 页**，否则会停在空页上。
 *
 * 搜索语义（#113）：`GET /tasks` 契约只有 status/runner/submitter 过滤，**没有名称/ID 查询**；
 * 在不改契约的前提下，`q` 是**页内查找**——输入框、结果计数与空态都必须把范围写在明面上，
 * 不伪装成全库搜索，也不能让"另一个页里存在的 ID"被读成"Task 不存在"。
 *
 * 交互：
 *  - `refreshKey`（页头「刷新」）变化 → 列表与列筛选候选值一起重拉；表格本身不自动刷新（§2.4）；
 *  - 行可点：点在非交互元素上就进详情（鼠标用户的整行热区）；键盘走名称链接，
 *    刻意不给 `tr` 加 tabIndex——否则每行两个 Tab 站，密集表格里反而更慢；
 *  - `/` 聚焦页内查找框（焦点不在输入控件时），Esc 清空。
 */

const DEFAULT_PAGE_SIZE = 20

type FacetKey = 'status' | 'submitter' | 'runner'

const FACET_LABEL: Record<FacetKey, string> = {
  status: '状态',
  submitter: '提交人',
  runner: 'Runner',
}

/** URL 里逗号分隔的多值 */
function parseList(raw: string | null): string[] {
  return (raw ?? '')
    .split(',')
    .map((item) => item.trim())
    .filter(Boolean)
}

function pickPageSize(raw: string | null): number {
  const value = Number(raw)
  return (PAGE_SIZES as readonly number[]).includes(value) ? value : DEFAULT_PAGE_SIZE
}

/**
 * 进度与结论分列：这里只回答"runner 跑到哪了"——`已结束/总数` 的等宽数字 + 细条，
 * 单行、无修饰；生命周期语义（执行中/成功/失败）归状态列，不在这里重复。
 * 部署排队是例外：runner 还没开始跑，该阶段唯一有意义的信息是已等待时长。
 */
function ProgressCell({ task }: { task: Task }) {
  const counts = task.runner_counts
  const total = counts?.total ?? 0
  const ended = (counts?.succeeded ?? 0) + (counts?.failed ?? 0) + (counts?.skipped ?? 0) + (counts?.canceled ?? 0)
  const percent = total > 0 ? Math.round((ended / total) * 100) : 0
  const deployQueued = task.status === 'running' && task.deploy?.phase === 'queued'

  if (deployQueued) {
    const waited = task.deploy?.waited_seconds != null ? formatDuration(task.deploy.waited_seconds) : '—'
    return (
      <span
        className="whitespace-nowrap text-xs text-warn-text"
        data-testid={`task-progress-${task.id}`}
        title="部署排队中：Runner 尚未开始调度"
      >
        排队 · {waited}
      </span>
    )
  }
  if (total === 0) {
    return (
      <span className="text-xs text-fg-3" data-testid={`task-progress-${task.id}`}>
        —
      </span>
    )
  }
  // 细条按状态语义染色：蓝=进行中、绿=成功、红=失败、琥珀=暂不可用、灰=取消
  const tone =
    task.status === 'succeeded'
      ? 'bg-success'
      : task.status === 'failed'
        ? 'bg-danger'
        : task.status === 'service_unavailable'
          ? 'bg-warn'
          : task.status === 'canceled'
            ? 'bg-fg-3'
            : 'bg-primary'
  return (
    <div className="flex items-center gap-2" data-testid={`task-progress-${task.id}`}>
      <span className="font-mono text-xs tabular-nums text-fg">
        {ended}/{total}
      </span>
      <div className="h-1 w-16 overflow-hidden rounded-full bg-surface-3" aria-hidden>
        <div className={cn('h-full rounded-full', tone)} style={{ width: `${percent}%` }} />
      </div>
    </div>
  )
}

export function TasksTable({ refreshKey = 0 }: { refreshKey?: number } = {}) {
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()
  const searchRef = useRef<HTMLInputElement>(null)

  const page = Math.max(1, Number(params.get('page') ?? 1) || 1)
  const pageSize = pickPageSize(params.get('page_size'))
  const statusRaw = params.get('status')
  const submitterRaw = params.get('submitter')
  const runnerRaw = params.get('runner')
  const search = params.get('q') ?? ''

  /**
   * 查找框的本地草稿：URL 是真源，但 URL 更新走的是 transition（低优先级），
   * 连续快速打字时中间若有渲染拿到的还是旧值，受控输入会把刚敲的字抹掉（实测 0ms 连打只剩最后一个字符）。
   * 草稿同步提交、URL 异步跟上；URL 被外部改掉（后退 / Esc 清空）时再同步回草稿。
   */
  const [searchDraft, setSearchDraft] = useState(search)
  useEffect(() => {
    setSearchDraft(search)
  }, [search])

  const filters = useMemo(
    () => ({
      status: parseList(statusRaw),
      submitter: parseList(submitterRaw),
      runner: parseList(runnerRaw),
    }),
    [statusRaw, submitterRaw, runnerRaw],
  )

  /** 改 URL；`resetPage` 时把 page 清掉（回到第 1 页） */
  const updateQuery = useCallback(
    (patch: Record<string, string | null | undefined>, options?: { resetPage?: boolean }) => {
      const next = new URLSearchParams(params)
      for (const [key, value] of Object.entries(patch)) {
        if (value == null || value === '') next.delete(key)
        else next.set(key, value)
      }
      if (options?.resetPage) next.delete('page')
      setParams(next, { replace: true })
    },
    [params, setParams],
  )

  /** 多值列的「应用」：写回逗号串并回到第 1 页 */
  const applyFacet = (key: FacetKey, values: string[]) =>
    updateQuery({ [key]: values.length > 0 ? values.join(',') : null }, { resetPage: true })

  const [items, setItems] = useState<Task[]>([])
  const [total, setTotal] = useState(0)
  const [facets, setFacets] = useState<TaskFacets | null>(null)
  const [loading, setLoading] = useState(true)
  const [facetsLoading, setFacetsLoading] = useState(true)
  const [error, setError] = useState<ApiErrorBody | null>(null)
  const [reloadToken, setReloadToken] = useState(0)
  const requestId = useRef(0)

  const query = useMemo(
    () => ({
      status: filters.status.join(',') || undefined,
      submitter: filters.submitter.join(',') || undefined,
      runner: filters.runner.join(',') || undefined,
    }),
    [filters],
  )

  // 列表：page / page_size / 过滤条件 / 页头刷新信号任何一个变都重拉
  useEffect(() => {
    const id = ++requestId.current
    setLoading(true)
    setError(null)
    api
      .listTasks({ ...query, page, page_size: pageSize })
      .then((result) => {
        if (id !== requestId.current) return
        setItems(result.items)
        setTotal(result.total ?? result.items.length)
      })
      .catch((e) => {
        if (id !== requestId.current) return
        setError(toApiError(e))
        setItems([])
        setTotal(0)
      })
      .finally(() => {
        if (id === requestId.current) setLoading(false)
      })
  }, [query, page, pageSize, reloadToken, refreshKey])

  // 表头候选值：筛选变化就重拉（计数随其它列变化）
  useEffect(() => {
    let alive = true
    setFacetsLoading(true)
    api
      .listTaskFacets(query)
      .then((result) => {
        if (alive) setFacets(result)
      })
      .catch(() => {
        if (alive) setFacets(null)
      })
      .finally(() => {
        if (alive) setFacetsLoading(false)
      })
    return () => {
      alive = false
    }
  }, [query, reloadToken, refreshKey])

  /* 快捷键：`/` 聚焦页内查找框（焦点已在输入控件里时不插手）；查找框里 Esc 清空 */
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== '/' || event.ctrlKey || event.metaKey || event.altKey) return
      const target = event.target as HTMLElement | null
      if (target && (target.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(target.tagName))) return
      event.preventDefault()
      searchRef.current?.focus()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  /** 本页内的关键字查找（服务端没有全文搜索；文案已写清"在当前页内查找"） */
  const visible = useMemo(() => {
    const keyword = search.trim().toLowerCase()
    if (!keyword) return items
    return items.filter((task) => `${task.id} ${task.name} ${task.submitted_by}`.toLowerCase().includes(keyword))
  }, [items, search])

  const totalPages = Math.max(1, Math.ceil(total / pageSize))
  const outOfRange = total > 0 && page > totalPages
  const activeChips = (Object.keys(filters) as FacetKey[]).flatMap((key) =>
    filters[key].map((value) => ({ key, value })),
  )
  const anyFilter = activeChips.length > 0 || Boolean(search)

  const columns = useMemo<ColumnDef<Task, unknown>[]>(
    () => [
      {
        id: 'id',
        header: 'Task',
        meta: { className: 'min-w-[12rem]' },
        cell: ({ row }) => (
          <Link to={`/tasks/${row.original.id}`} className="group block max-w-[18rem] text-fg hover:text-primary-text">
            <span className="block truncate font-medium leading-5 group-hover:underline" title={row.original.name}>{row.original.name}</span>
            <span className="block font-mono text-2xs font-normal leading-4 text-fg-3">{row.original.id}</span>
          </Link>
        ),
      },
      {
        id: 'status',
        header: FACET_LABEL.status,
        meta: {
          filter: (
            <FacetFilter
              label={FACET_LABEL.status}
              selected={filters.status}
              buckets={facets?.status ?? []}
              renderValue={(value) => taskStatusMeta(value).label}
              onApply={(values) => applyFacet('status', values)}
            />
          ),
        },
        cell: ({ row }) => <TaskStatusDot status={row.original.status} />,
      },
      {
        id: 'runners',
        header: '执行进度',
        meta: { className: 'whitespace-nowrap' },
        cell: ({ row }) => <ProgressCell task={row.original} />,
      },
      {
        id: 'submitter',
        header: FACET_LABEL.submitter,
        meta: {
          className: 'hidden whitespace-nowrap min-[1440px]:table-cell',
          filter: (
            <FacetFilter
              label={FACET_LABEL.submitter}
              selected={filters.submitter}
              buckets={facets?.submitter ?? []}
              onApply={(values) => applyFacet('submitter', values)}
            />
          ),
        },
        cell: ({ row }) => row.original.submitted_by,
      },
      {
        id: 'submitted_at',
        header: '时间',
        meta: { className: 'whitespace-nowrap text-2xs text-fg-3' },
        cell: ({ row }) => (
          <span className="block" title={formatRelative(row.original.submitted_at)}>
            <span className="block text-fg-2">{formatDateTime(row.original.submitted_at)}</span>
            <span className="mt-0.5 block text-fg-3">耗时 {formatDuration(runDuration(row.original))}</span>
          </span>
        ),
      },
    ],
    // facets / filters 变了要重建表头（下拉里的计数与勾选态跟着变）
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [facets, filters],
  )

  return (
    <>
      <Card>
        <CardHeader
          tone="ok"
          title="全部 Task"
          sub={
            loading
              ? '加载中…'
              : search
                ? `共 ${total} 条 · 在当前页 ${items.length} 条内查找「${search}」：命中 ${visible.length} 条`
                : `共 ${total} 条 · 第 ${Math.min(page, totalPages)} / ${totalPages} 页`
          }
          actions={
            <div className="flex flex-wrap items-center gap-2">
              <span className="min-[1440px]:hidden">
                <FacetFilter
                  label={FACET_LABEL.submitter}
                  selected={filters.submitter}
                  buckets={facets?.submitter ?? []}
                  onApply={(values) => applyFacet('submitter', values)}
                />
              </span>
              <FacetFilter
                label={FACET_LABEL.runner}
                selected={filters.runner}
                buckets={facets?.runner ?? []}
                onApply={(values) => applyFacet('runner', values)}
              />
              <div className="relative">
                <Search
                  className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-fg-3"
                  aria-hidden
                />
                <Input
                  ref={searchRef}
                  value={searchDraft}
                  onChange={(event) => {
                    setSearchDraft(event.target.value)
                    updateQuery({ q: event.target.value }, { resetPage: true })
                  }}
                  onKeyDown={(event) => {
                    if (event.key === 'Escape' && search) updateQuery({ q: null }, { resetPage: true })
                  }}
                  placeholder="在当前页查找名称 / ID"
                  aria-label="在当前页查找名称 / ID"
                  title="查找只在当前页内进行，不跨页；按 / 快速聚焦"
                  className="h-9 w-72 pl-9"
                />
              </div>
            </div>
          }
        />

        {anyFilter ? (
          <div className="flex flex-wrap items-center gap-2 border-b border-line-soft bg-surface-2 px-5 py-2 text-2xs text-fg-3">
            <span>已应用的筛选：</span>
            {activeChips.map((chip) => (
              <button
                key={`${chip.key}-${chip.value}`}
                type="button"
                onClick={() => applyFacet(chip.key, filters[chip.key].filter((value) => value !== chip.value))}
                aria-label={`清除 ${FACET_LABEL[chip.key]} 过滤 ${chip.value}`}
                className="inline-flex h-6 items-center gap-1 rounded-full border border-line bg-surface px-2 text-fg-2 transition-colors hover:border-line-strong hover:text-fg"
              >
                <span className="font-mono">
                  {FACET_LABEL[chip.key]}：{chip.value}
                </span>
                <X className="size-3" aria-hidden />
              </button>
            ))}
            {search ? (
              <button
                type="button"
                onClick={() => updateQuery({ q: null })}
                aria-label="清除页内查找"
                className="inline-flex h-6 items-center gap-1 rounded-full border border-line bg-surface px-2 text-fg-2 transition-colors hover:border-line-strong hover:text-fg"
              >
                <span className="font-mono">当前页查找：{search}</span>
                <X className="size-3" aria-hidden />
              </button>
            ) : null}
            <Button
              size="sm"
              variant="ghost"
              className="ml-auto"
              data-testid="clear-all-filters"
              onClick={() =>
                updateQuery({ status: null, submitter: null, runner: null, q: null }, { resetPage: true })
              }
            >
              清除全部
            </Button>
          </div>
        ) : null}

        {error ? (
          <div className="p-4">
            <ErrorState error={error} onRetry={() => setReloadToken((token) => token + 1)} />
          </div>
        ) : null}

        {loading && items.length === 0 ? (
          <TableSkeleton rows={6} cols={8} />
        ) : outOfRange ? (
          <EmptyState
            data-testid="page-out-of-range"
            title={`第 ${page} 页超出范围（共 ${totalPages} 页）`}
            action={
              <Button size="sm" data-testid="back-to-first" onClick={() => updateQuery({ page: null })}>
                回到第 1 页
              </Button>
            }
          />
        ) : (
          <>
            <DataTable
              columns={columns}
              data={visible}
              rowTestId={(task) => `task-row-${task.id}`}
              /* 整行可点（鼠标）：点在链接 / 按钮上不重复处理；正在拖选文字时也不跳 */
              rowProps={(task) => ({
                className: 'cursor-pointer',
                onClick: (event: MouseEvent<HTMLTableRowElement>) => {
                  const target = event.target as HTMLElement | null
                  if (target?.closest('a, button, input, select, textarea, label, summary, [role="button"], [role="option"]')) return
                  if (window.getSelection()?.toString()) return
                  navigate(`/tasks/${encodeURIComponent(task.id)}`)
                },
              })}
              empty={
                /**
                 * 空态按条件组合分文案（#113）：
                 *  - 只有关键字：绝不提示"放宽列筛选"——范围说明讲清"只在当前页找，
                 *    该 Task 可能不在这一页"，并给翻页提示；
                 *  - 有关键字 + 列筛选：两种条件都说；
                 *  - 只有列筛选：保留"放宽列筛选"。
                 */
                <div className="flex flex-col items-center gap-2 py-4" data-testid="tasks-empty">
                  {search ? (
                    <>
                      <span className="text-sm font-medium text-fg-2">
                        当前页没有匹配「{search}」的 Task
                      </span>
                      <span className="max-w-md text-2xs leading-[18px] text-fg-3" data-testid="empty-search-scope">
                        查找只在当前页 {items.length} 条内进行，不跨页。要找的 Task 可能不在这一页：
                        翻页查找，或清除页内查找。
                        {activeChips.length > 0 ? '也可以放宽列筛选后再试。' : ''}
                      </span>
                    </>
                  ) : (
                    <>
                      <span className="text-sm font-medium text-fg-2">
                        {anyFilter ? '当前筛选条件下没有 Task' : '还没有 Task'}
                      </span>
                      <span className="text-2xs text-fg-3">
                        {anyFilter ? '放宽列筛选，或者清除全部条件。' : '去「提交 Task」创建第一个 Task。'}
                      </span>
                    </>
                  )}
                  {anyFilter ? (
                    <Button
                      size="sm"
                      data-testid="empty-clear-filters"
                      onClick={() =>
                        updateQuery(
                          search ? { q: null } : { status: null, submitter: null, runner: null },
                          { resetPage: true },
                        )
                      }
                    >
                      {search ? '清除页内查找' : '清除过滤'}
                    </Button>
                  ) : null}
                </div>
              }
            />
            <Pagination
              total={total}
              page={page}
              pageSize={pageSize}
              disabled={loading}
              onPageChange={(next) => updateQuery({ page: next === 1 ? null : String(next) })}
              onPageSizeChange={(size) =>
                updateQuery({ page_size: size === DEFAULT_PAGE_SIZE ? null : String(size) }, { resetPage: true })
              }
            />
          </>
        )}

        {search && items.length > 0 ? (
          <div className="border-t border-line-soft px-5 py-2 text-2xs text-fg-3" data-testid="search-scope-note">
            本页 {items.length} 条里命中 {visible.length} 条（页内查找，不跨页）
          </div>
        ) : null}

        {facetsLoading ? (
          <span className="sr-only" aria-live="polite">
            正在刷新列筛选候选值…
          </span>
        ) : null}
      </Card>
    </>
  )
}
