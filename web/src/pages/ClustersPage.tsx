import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { RefreshCw } from 'lucide-react'
import { api } from '@/api'
import type { Cluster, QueueStatus } from '@/api/types'
import { WaitingReasonTag } from '@/components/app/StatusBadge'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardBody, CardHeader } from '@/components/ui/card'
import { TableSkeleton } from '@/components/ui/skeleton'
import { EmptyState, ErrorState } from '@/components/ui/states'
import { Table, TBody, TD, TH, THead, TR, TableWrap } from '@/components/ui/table'
import { useAsync } from '@/hooks/useAsync'
import { useInterval } from '@/hooks/useInterval'
import { cn, formatClock, formatDuration, formatRelative } from '@/lib/utils'

/**
 * 集群与队列：只回答「卡在队列还是卡在平台槽位」（design/impl/web-and-delivery §2.2，viewer 可读）。
 *
 * 页顶先给一行**结论**（由 queue 数据推导：有排队 → 排队原因 + 槽位余量；无排队 → 水位正常），
 * 再按"从集群到单个 runner"给四段证据：集群连通性 → 平台槽位 → Volcano 队列 → 排队中的 runner。
 * 整页是水位快照，每 30 秒自动重拉（页面不可见时不打），页头能手动刷新。
 * 只读 / 只读快照这类模式声明不说——viewer 本来就只能看，说了也指不了哪里。
 */

const POLL_MS = 30_000

function volcanoUnavailableText(detail: string | null | undefined): string {
  switch (detail) {
    case 'crd_missing': return '当前集群未安装或未启用 Volcano，无法读取调度队列；平台槽位信息仍然有效。'
    case 'rbac_forbidden': return '当前账号没有读取 Volcano 队列的权限，请联系管理员补充只读权限。'
    case 'scheduler_unavailable': return 'Volcano 调度器暂时不可用，请稍后刷新；平台槽位信息仍然有效。'
    case 'disabled': return '当前环境未启用 Volcano 队列观测。'
    default: return '暂时无法读取 Volcano 队列，请稍后刷新；未知不会按 0 排队处理。'
  }
}

function UsageBar({ used, total }: { used: number; total: number }) {
  const ratio = total > 0 ? Math.min(1, used / total) : 0
  const tone = ratio >= 1 ? 'bg-danger' : ratio >= 0.75 ? 'bg-warn' : 'bg-success'
  return (
    <span className="flex min-w-[7rem] items-center gap-2">
      <span className="relative h-1.5 flex-1 overflow-hidden rounded-full bg-surface-3">
        <span className={`absolute inset-y-0 left-0 rounded-full ${tone}`} style={{ width: `${ratio * 100}%` }} />
      </span>
      <span className="w-14 shrink-0 text-right font-mono text-xs tabular-nums text-fg-2">
        {used}/{total}
      </span>
    </span>
  )
}

/** 水位瓦片：标签 + 数字（不再套灰底块——静态数字的底色让它看起来像可点卡片） */
function StatTile({
  label,
  value,
  hint,
  tone,
}: {
  label: string
  value: number | string
  hint?: string
  tone?: 'warn'
}) {
  return (
    <div className="min-w-0">
      <dt className="text-xs text-fg-3">{label}</dt>
      <dd
        className={
          tone === 'warn'
            ? 'mt-1 text-xl font-semibold leading-none tabular-nums text-warn-text'
            : 'mt-1 text-xl font-semibold leading-none tabular-nums text-fg'
        }
      >
        {value}
      </dd>
      {hint ? <dd className="mt-1 text-2xs text-fg-3">{hint}</dd> : null}
    </div>
  )
}

/** `last_check_result` 是后端原文（`ok` / 错误串），前端只做三态映射，不解析语义。 */
function clusterHealth(cluster: Cluster): 'ok' | 'err' | 'muted' {
  const result = (cluster.last_check_result ?? '').toLowerCase()
  if (!result) return 'muted'
  if (['ok', 'ready', 'healthy', 'true'].includes(result)) return 'ok'
  return 'err'
}

export function ClustersPage() {
  const data = useAsync(async () => {
    const [clusters, queue] = await Promise.all([api.listClusters(), api.getQueueStatus()])
    return { clusters, queue }
  }, [])
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null)

  useEffect(() => {
    if (data.data) setUpdatedAt(new Date())
  }, [data.data])

  // 水位快照 30s 轮询；出错时停掉，等用户手动刷新
  useInterval(data.reload, data.error ? null : POLL_MS)

  const clusters: Cluster[] = data.data?.clusters ?? []
  const queue: QueueStatus | null = data.data?.queue ?? null
  const slots = queue?.slots
  const waiting = queue?.waiting
  const volcano = queue?.volcano

  /* 页顶结论：一句话回答"卡在哪"——这是这一页存在的目的（§2.2） */
  const waitingTotal = waiting?.total ?? 0
  const slotsFull = slots != null && slots.available === 0
  const verdictLine =
    waitingTotal > 0
      ? `${waitingTotal} 个 runner 在排队${slotsFull ? '（平台槽位已满）' : slots ? `（槽位剩余 ${slots.available}/${slots.concurrency_max}）` : ''}`
      : slots
        ? `没有排队 · 当前使用 ${slots.active}/${slots.concurrency_max} 个平台槽位`
        : null
  const verdictTone: 'warn' | 'ok' | null = waitingTotal > 0 ? 'warn' : slots ? 'ok' : null

  return (
    <>
      {data.error ? <ErrorState error={data.error} onRetry={data.reload} /> : null}

      {/* 结论行：色点 + 一句话 + 去排队列表的链接；不染底不描边 */}
      {verdictLine && verdictTone ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-l-[3px] py-0.5 pl-3" data-testid="queue-verdict">
          <span
            className={cn(
              'inline-flex items-center gap-1.5 text-sm font-medium',
              verdictTone === 'warn' ? 'text-warn-text' : 'text-success-text',
            )}
          >
            <span className={cn('size-1.5 rounded-full', verdictTone === 'warn' ? 'bg-warn' : 'bg-success')} aria-hidden />
            {verdictLine}
          </span>
        </div>
      ) : null}
      {updatedAt ? (
        <p className="-mt-2 text-right text-2xs tabular-nums text-fg-3">更新于 {formatClock(updatedAt.toISOString())}</p>
      ) : null}

      <Card>
        <CardHeader title="集群" sub={`${clusters.length} 个`} />
        {data.loading && clusters.length === 0 ? (
          <TableSkeleton rows={2} cols={5} />
        ) : clusters.length === 0 ? (
          /* 首次加载就失败（完全没有数据）时上面已经有 ErrorState：别再谎报「还没有登记集群」。
             已有数据（哪怕是空的）时刷新失败仍要显示空态——否则一次轮询失败会让空态凭空消失。 */
          data.error && !data.data ? null : <EmptyState title="还没有登记集群" description="由 admin 登记后显示。" />
        ) : (
          <TableWrap>
            <Table>
              <THead>
                <TR className="hover:bg-transparent">
                  <TH>名称</TH>
                  <TH>API Server</TH>
                  <TH>说明</TH>
                  <TH>连通性</TH>
                  <TH>最近检查</TH>
                </TR>
              </THead>
              <TBody>
                {clusters.map((cluster) => {
                  const health = clusterHealth(cluster)
                  return (
                    <TR key={cluster.name}>
                      <TD className="font-mono text-xs text-fg">{cluster.name}</TD>
                      <TD className="break-all font-mono text-xs">{cluster.api_server}</TD>
                      <TD className="text-xs text-fg-3">{cluster.description ?? '—'}</TD>
                      <TD>
                        <Badge tone={health === 'ok' ? 'ok' : health === 'err' ? 'err' : 'muted'}>
                          {cluster.last_check_result ?? '未检查'}
                        </Badge>
                      </TD>
                      <TD className="whitespace-nowrap text-xs text-fg-3">
                        {cluster.last_check_at ? formatRelative(cluster.last_check_at) : '—'}
                      </TD>
                    </TR>
                  )
                })}
              </TBody>
            </Table>
          </TableWrap>
        )}
      </Card>

      <Card>
        <CardHeader
          title="平台槽位"
          actions={
            <Button
              variant="secondary"
              size="sm"
              icon={<RefreshCw className="size-3.5" aria-hidden />}
              aria-label="刷新集群与队列"
              data-testid="clusters-refresh"
              onClick={data.reload}
            >
              刷新
            </Button>
          }
        />
        <CardBody className="flex flex-col gap-4">
          {data.loading && !slots ? (
            <TableSkeleton rows={1} cols={4} />
          ) : slots ? (
            <>
              <dl className="grid grid-cols-2 gap-3 xl:grid-cols-4">
                <StatTile label="活跃" value={slots.active} />
                <StatTile label="并发上限" value={slots.concurrency_max} />
                <StatTile
                  label="剩余名额"
                  value={slots.available}
                  tone={slots.available === 0 ? 'warn' : undefined}
                  hint={slots.available === 0 ? '已满，新 runner 会排队' : undefined}
                />
                <StatTile label="端点互斥租约" value={(slots.endpoints ?? []).length} />
              </dl>
              <div className="flex flex-wrap items-center gap-3">
                <span className="text-xs text-fg-3">活跃 / 上限</span>
                <UsageBar used={slots.active} total={slots.concurrency_max} />
              </div>
            </>
          ) : (
            <p className="text-xs text-fg-3">没有槽位数据。</p>
          )}

          {(slots?.endpoints ?? []).length > 0 ? (
            <TableWrap>
              <Table>
                <THead>
                  <TR className="hover:bg-transparent">
                    <TH>Endpoint 互斥键</TH>
                    <TH>独占</TH>
                    <TH>持有 Task</TH>
                  </TR>
                </THead>
                <TBody>
                  {(slots?.endpoints ?? []).map((slot) => (
                    <TR key={slot.endpoint_key}>
                      <TD className="break-all font-mono text-xs">{slot.endpoint_key}</TD>
                      <TD>{slot.exclusive ? <Badge tone="warn">独占</Badge> : <Badge tone="muted">共享</Badge>}</TD>
                      <TD className="font-mono text-xs text-fg-3">
                        {(slot.holders ?? [])
                          .map((holder) => holder.task_id)
                          .join(', ') || '—'}
                      </TD>
                    </TR>
                  ))}
                </TBody>
              </Table>
            </TableWrap>
          ) : null}
        </CardBody>
      </Card>

      <Card>
        <CardHeader
          title="Volcano 队列"
          sub={volcano?.available ? undefined : '队列观测不可用'}
          actions={volcano?.stale ? <Badge tone="warn">曾采到过快照</Badge> : null}
        />
        {!volcano ? null : !volcano.available ? (
          // 契约：available=false 时 queues 恒为 []，平台不回放历史数字 ——
          // 所以这里**不能**渲染成「0 排队 / 无排队」，只给降级说明。
          <CardBody className="flex flex-col gap-2">
            <p className="text-xs leading-5 text-fg-2">{volcanoUnavailableText(volcano.detail)}</p>
            {volcano.detail ? <p className="font-mono text-2xs text-fg-3">诊断代码：{volcano.detail}</p> : null}
          </CardBody>
        ) : (volcano.queues ?? []).length === 0 ? (
          <EmptyState title="采样成功，但没有登记任何队列" description="集群里还没有登记 Volcano Queue。" />
        ) : (
          <TableWrap>
            <Table>
              <THead>
                <TR className="hover:bg-transparent">
                  <TH>队列</TH>
                  <TH>状态</TH>
                  <TH>排队 Job</TH>
                  <TH>最长等待</TH>
                  <TH>主要原因</TH>
                </TR>
              </THead>
              <TBody>
                {(volcano.queues ?? []).map((item) => (
                  <TR key={item.name}>
                    <TD className="font-mono text-xs text-fg">{item.name}</TD>
                    <TD>
                      <Badge tone={item.state === 'Open' ? 'ok' : 'muted'}>{item.state ?? '—'}</Badge>
                    </TD>
                    <TD className="tabular-nums">{item.pending_jobs ?? 0}</TD>
                    <TD className="whitespace-nowrap tabular-nums">{formatDuration(item.longest_wait_seconds)}</TD>
                    <TD className="max-w-[26rem]">
                      {/* 契约：reason 是 PodGroup conditions[-1].message 原文，不是枚举 —— 原样渲染，不翻译 */}
                      {item.reason ? (
                        <span className="block break-all font-mono text-xs leading-5 text-fg-2" title={item.reason}>
                          {item.reason}
                        </span>
                      ) : (
                        <span className="text-fg-3">—</span>
                      )}
                    </TD>
                  </TR>
                ))}
              </TBody>
            </Table>
          </TableWrap>
        )}
      </Card>

      <Card>
        <CardHeader title="排队中的 runner" sub={waiting ? `共 ${waiting.total} 个` : undefined} />
        <CardBody className="flex flex-col gap-3">
          {(waiting?.runners ?? []).length === 0 ? (
            <p className="text-xs text-fg-3">暂无排队。</p>
          ) : (
            <TableWrap>
              <Table>
                <THead>
                  <TR className="hover:bg-transparent">
                    <TH>runner</TH>
                    <TH>Task</TH>
                    <TH>状态</TH>
                    <TH>排队原因</TH>
                  </TR>
                </THead>
                <TBody>
                  {(waiting?.runners ?? []).map((runner) => (
                    <TR key={`${runner.task_id}:${runner.attempt_no}:${runner.seq}`}>
                      <TD className="text-fg">{runner.name}</TD>
                      <TD className="font-mono text-xs">
                        <Link to={`/tasks/${runner.task_id}?runner=${encodeURIComponent(runner.name)}`} className="text-primary-text hover:underline">
                          {runner.task_id}
                        </Link>
                      </TD>
                      <TD className="text-xs">{runner.status}</TD>
                      <TD>
                        <WaitingReasonTag reason={runner.waiting_reason} />
                      </TD>
                    </TR>
                  ))}
                </TBody>
              </Table>
            </TableWrap>
          )}
        </CardBody>
      </Card>
    </>
  )
}
