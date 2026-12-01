import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { ArrowLeft, ArrowUpRight } from 'lucide-react'
import { api, writeBlockedReason } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, Deploy, RunnerExecution, TaskDetail } from '@/api/types'
import { EventTimeline, CONNECTION_LABEL, connectionStateOf } from '@/components/app/EventTimeline'
import { LogViewer } from '@/components/app/LogViewer'
import { TaskResultView } from '@/components/app/TaskResultView'
import { InputExample } from '@/components/app/InputExample'
import { DeployStateBadge, RunnerStatusBadge, TaskStatusBadge, WaitingReasonTag } from '@/components/app/StatusBadge'
import { Badge, Tag } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardBody, CardHeader } from '@/components/ui/card'
import { CopyButton } from '@/components/ui/copy-button'
import { Dialog } from '@/components/ui/dialog'
import { KV } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { StatItem, StatStrip } from '@/components/ui/stat-strip'
import { Banner, ErrorState } from '@/components/ui/states'
import { stripErrorCodePrefix } from '@/lib/error-format'
import { Table, TBody, TD, TH, THead, TR, TableWrap } from '@/components/ui/table'
import { Tabs, tabPanelProps } from '@/components/ui/tabs'
import { useToast } from '@/components/ui/toast'
import { useAsync } from '@/hooks/useAsync'
import { DeployLogsPanel } from '@/components/app/DeployLogsPanel'
import { NotFoundPage } from '@/pages/NotFoundPage'
import { useIdentity } from '@/hooks/useIdentity'
import { useLogTail } from '@/hooks/useLogTail'
import { useTaskEvents } from '@/hooks/useTaskEvents'
import {
  attemptStatusMeta,
  deployStateMeta,
  isTerminalTask,
  progressHeadline,
  resultSegments,
  runnerStatusMeta,
  waitingReasonLabel,
} from '@/lib/status'
import { cn, formatDateTime, formatDuration, runDuration } from '@/lib/utils'

/* ---------------------------------------------------------------- 小件 */

type View = 'result' | 'detail'

const DOT_TONE: Record<string, string> = {
  ok: 'bg-success',
  info: 'bg-primary',
  warn: 'bg-warn',
  err: 'bg-danger',
  muted: 'bg-line-strong',
  primary: 'bg-primary',
}

/** runner 状态是否仍在推进（管道里"正在跑"的节点） */
function isRunnerActive(runner: RunnerExecution): boolean {
  return runner.status === 'running' || runner.status === 'preparing'
}

/** 管道节点的角色标签（deploy / pre_check / test / clean 用小标签区分，不用图标库专属图标）。 */
const ROLE_LABEL: Record<RunnerExecution['role'], string> = {
  deploy: '部署',
  pre_check: 'pre_check',
  test: 'test',
  clean: 'clean',
}

function runnerDuration(runner: RunnerExecution): string {
  if (!runner.started_at) return '—'
  const start = new Date(runner.started_at).getTime()
  const end = runner.finished_at ? new Date(runner.finished_at).getTime() : Date.now()
  return formatDuration(Math.max(0, Math.round((end - start) / 1000)))
}

function runnerMeta(runner: RunnerExecution): string {
  if (runner.waiting_reason) return waitingReasonLabel(runner.waiting_reason)
  if (runner.status === 'pending') return '等待前序 runner'
  if (runner.status === 'skipped' && runner.status_reason) {
    return runner.status_reason === 'upstream_abort' ? '前序失败，未执行' : '取消，未执行'
  }
  return runnerDuration(runner)
}

/* ---------------------------------------------------------------- 深链参数（design/impl/web-and-delivery §2） */

/**
 * `?tab=result|detail` / `?attempt=N` / `?node=runner:N`。
 * 三个参数都**只记录用户显式的选择**：等于缺省值时不出现在 URL 里，
 * 这样"刚打开的详情"永远是干净的 `/tasks/:id`（分享、书签、重试回跳都依赖这一点）。
 */
function parseAttemptParam(raw: string | null): number | null {
  if (raw == null || raw === '') return null
  const value = Number(raw)
  return Number.isInteger(value) && value > 0 ? value : null
}

function parseNodeParam(raw: string | null): number | null {
  if (raw == null) return null
  const match = /^runner:(\d+)$/.exec(raw)
  return match ? Number(match[1]) : null
}

/* ---------------------------------------------------------------- 管道时间线节点 */

/**
 * 管道时间线的单个节点（纯展示：节点是按钮，不是拖拽画布；严格串行单链，web-and-delivery §4.2）。
 * 角色标签 + 状态点 + 名称 + 「状态 · 耗时」；正在跑的节点用呼吸点，失败节点描边偏红。
 */
function PipelineNode({
  name,
  role,
  status,
  meta,
  active,
  onClick,
}: {
  name: string
  role: RunnerExecution['role']
  status: string
  meta: string
  active?: boolean
  onClick: () => void
}) {
  const statusMeta = runnerStatusMeta(status)
  const running = status === 'running' || status === 'preparing'
  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={`${name}（${statusMeta.label}）`}
      aria-current={active ? 'true' : undefined}
      data-status={status}
      className={cn(
        'flex w-[176px] shrink-0 flex-col gap-1.5 rounded-lg border px-3 py-2 text-left transition-colors duration-150',
        'outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50',
        active ? 'border-primary bg-primary-weak' : 'border-line bg-surface hover:border-line-strong hover:bg-surface-2',
        !active && status === 'failed' && 'border-danger/40',
        !active && status === 'succeeded' && 'border-success/30',
      )}
    >
      <span className="flex items-center justify-between gap-2">
        <Tag>{ROLE_LABEL[role]}</Tag>
        {running ? (
          <span className="live-dot" aria-hidden />
        ) : (
          <span className={cn('size-1.5 rounded-full', DOT_TONE[statusMeta.tone] ?? DOT_TONE.muted)} aria-hidden />
        )}
      </span>
      <span className="truncate text-sm font-medium leading-5 text-fg">{name}</span>
      <span className="truncate text-2xs leading-4 text-fg-3">
        {statusMeta.label} · {meta}
      </span>
    </button>
  )
}

/* ---------------------------------------------------------------- Deploy 节点区块 */

/** deploy-state.json 的 phase 说明（D-47 / D-70；queued / accepted 是平台推断的阶段，以 Genet 实际进度为准）。 */
function deployPhaseText(deploy: Deploy): string {
  switch (deploy.phase) {
    case 'queued':
      return '排队中，等部署方资源。'
    case 'accepted':
      return '已受理。'
    case 'deploying':
      return '部署中。'
    case 'ready':
      return '就绪，可用性由 pre_check 判定。'
    case 'blocked':
      return '被阻塞，Task 将以 service_unavailable 结束。'
    case null:
    case undefined:
      return '尚未启动。'
    default:
      return deploy.phase
  }
}

function DeploySection({
  task,
  version,
}: {
  task: TaskDetail
  version: number
}) {
  const deploy = task.deploy ?? null
  const snapshot = useAsync(async () => {
    if (!deploy) return null
    return api.getTaskDeploy(task.id)
  }, [task.id, version, Boolean(deploy)])
  /** Pod 拓扑表点某一行 → 日志面板切到对应 Pod 页签（两边共享同一个选中值） */
  const [selectedPod, setSelectedPod] = useState<string | null>(null)

  if (!deploy) return null

  const pods = snapshot.data?.pods ?? []
  const phase = deploy.phase
  // D-46：**没有位次**（queue.position 恒 null）—— 只展示 phase + 水位计数 + 已等待时长。
  const queue = deploy.queue
  const waited = deploy.waited_seconds ?? null

  return (
    <Card id="deploy-section">
      <CardHeader
        title={
          <span className="flex flex-wrap items-center gap-2">
            service-deploy
            <DeployStateBadge state={phase} />
            {deploy.genet_status ? <Tag mono title="Helm status 原值">{deploy.genet_status}</Tag> : null}
          </span>
        }
        sub={`deploy runner: ${deploy.runner ?? '—'}${deploy.release_name ? ` · release: ${deploy.release_name}` : ''}`}
        actions={
          !isTerminalTask(task.status) ? (
            <span className="inline-flex items-center gap-1.5 text-xs text-success-text">
              <span className="live-dot" aria-hidden />
              实时
            </span>
          ) : null
        }
      />

      <CardBody className="flex flex-col gap-3">
        {phase === 'queued' ? (
          // D-46：部署方只给水位计数，排队发生在 Volcano 层，没有位次 —— 只展示「排队中 + 已等待」与水位计数。
          <Banner tone="warn" title={`排队中${waited == null ? '' : ` · 已等待 ${formatDuration(waited)}`}`}>
            {queue ? (
              <span className="break-all">
                水位（计数，无位次）：pending {queue.pending ?? '—'} · inqueue {queue.inqueue ?? '—'} · running{' '}
                {queue.running ?? '—'}
              </span>
            ) : (
              '排队计入部署总窗口（默认 72h），期间可以取消。'
            )}
          </Banner>
        ) : null}
        {phase === 'blocked' && deploy.reason ? (
          <Banner tone="err" title={`被阻塞（${deploy.reason}）`}>
            deploy-state 的 blocked 会把 service-deploy 判失败（DEPLOY_BLOCKED），Task 收口为 service_unavailable。
          </Banner>
        ) : null}

        <dl className="grid gap-x-8 gap-y-2 sm:grid-cols-2">
          <KV label="阶段">{deployPhaseText(deploy)}</KV>
          <KV label="已等待时长">{waited == null ? '—' : formatDuration(waited)}</KV>
          <KV label="release">
            <span className="font-mono text-xs">{deploy.release_name ?? '—'}</span>
          </KV>
          <KV label="Pod">
            {pods.length === 0 ? '尚未产生 Pod' : `${pods.length} 个（${pods.map((p) => p.role ?? '—').join(' / ')}）`}
          </KV>
          <KV label="Endpoint">
            {task.endpoint?.url ? <span className="break-all font-mono text-xs">{task.endpoint.url}</span> : '—'}
          </KV>
          <KV label="部署窗口">
            {snapshot.data?.deploy_timeout_seconds ? formatDuration(snapshot.data.deploy_timeout_seconds) : '—'}
          </KV>
          {deploy.input ? (
            <KV label="部署描述摘要">
              <span className="font-mono text-xs">{deploy.spec_digest ?? '—'}</span>
            </KV>
          ) : null}
        </dl>

        {deploy.input ? (
          <details className="rounded-md border border-line-soft bg-surface-2 px-3 py-2">
            <summary className="flex h-8 cursor-pointer items-center text-xs text-fg-2">部署描述原文</summary>
            <pre className="mt-2 overflow-x-auto font-mono text-xs leading-5 text-fg-2">{deploy.input}</pre>
          </details>
        ) : null}
      </CardBody>

      {snapshot.error ? (
        <CardBody className="pt-0">
          <ErrorState error={snapshot.error} onRetry={snapshot.reload} compact />
        </CardBody>
      ) : null}

      {pods.length > 0 ? (
        <div className="border-t border-line-soft">
          <CardHeader title="Pods" sub="点 Pod 名切换日志" className="border-b-0 px-5 py-3" />
          <div data-testid="deploy-pods">
            <TableWrap>
              <Table>
                <THead>
                  <TR className="hover:bg-transparent">
                    <TH>Pod</TH>
                    <TH>角色</TH>
                    <TH>就绪</TH>
                    <TH>重启</TH>
                    <TH>节点</TH>
                  </TR>
                </THead>
                <TBody>
                  {pods.map((pod) => (
                    <TR key={pod.name}>
                      <TD>
                        <button
                          type="button"
                          data-testid="deploy-pod-name"
                          onClick={() => {
                            setSelectedPod(pod.name)
                            document.getElementById('deploy-logs')?.scrollIntoView({ behavior: 'smooth', block: 'start' })
                          }}
                          className="inline-flex h-8 items-center break-all text-left font-mono text-xs text-primary-text hover:underline"
                          title={`查看 ${pod.name} 的日志`}
                        >
                          {pod.name}
                        </button>
                      </TD>
                      <TD>{pod.role ? <Tag mono>{pod.role}</Tag> : <span className="text-fg-3">—</span>}</TD>
                      <TD>
                        <Badge tone={pod.ready ? 'ok' : 'warn'}>{pod.ready ? '已就绪' : '未就绪'}</Badge>
                      </TD>
                      <TD className="tabular-nums">
                        {(pod.restarts ?? 0) > 0 ? <Badge tone="warn">{pod.restarts} 次</Badge> : 0}
                      </TD>
                      <TD className="text-xs">{pod.node ?? '—'}</TD>
                    </TR>
                  ))}
                </TBody>
              </Table>
            </TableWrap>
          </div>
          <div id="deploy-logs" className="border-t border-line-soft">
            <div className="flex flex-wrap items-center gap-2 px-5 pb-1 pt-4">
              <span className="text-sm font-semibold text-fg">部署 Pod 日志</span>
              <span className="text-xs text-fg-3">按 Pod 分页签；落盘文件可下载 .log</span>
            </div>
            <DeployLogsPanel
              taskId={task.id}
              deployState={phase ?? null}
              pods={pods}
              live={!isTerminalTask(task.status)}
              pod={selectedPod}
              onPodChange={setSelectedPod}
            />
          </div>
        </div>
      ) : (
        /* Pod 拓扑为空（排队中 / 已回收 / 外接模式）：日志端点返回 200 + 空列表 + message，
           面板按 deploy.phase 给"排队中 / 已回收 / 外接模式"的文案。 */
        <div className="border-t border-line-soft">
          <CardHeader title="Pods" className="border-b-0 px-5 py-3" />
          <div data-testid="deploy-pods">
            <p className="px-5 pb-3 text-xs text-fg-3">暂无 Pod</p>
          </div>
          <div id="deploy-logs" className="border-t border-line-soft">
            <div className="flex flex-wrap items-center gap-2 px-5 pb-1 pt-4">
              <span className="text-sm font-semibold text-fg">部署 Pod 日志</span>
            </div>
            <DeployLogsPanel taskId={task.id} deployState={phase ?? null} pods={pods} pod={selectedPod} onPodChange={setSelectedPod} />
          </div>
        </div>
      )}
    </Card>
  )
}

/* ---------------------------------------------------------------- runner 详情面板 */

/** 产物引用：有落档路径就可点进整页查看器；没有就只是灰字说明。 */
function RefLink({
  href,
  fallback,
  label,
  testId,
}: {
  href: string | null
  fallback: string
  label: string
  testId?: string
}) {
  if (!href) return <span className="text-fg-3">{fallback}</span>
  return (
    <Link
      to={href}
      data-testid={testId}
      className="inline-flex max-w-full items-baseline gap-1 break-all font-mono text-xs text-primary-text hover:underline"
    >
      <span className="min-w-0 break-all">{label}</span>
      <ArrowUpRight className="size-3 shrink-0 translate-y-px" aria-hidden />
      <span className="sr-only">查看</span>
    </Link>
  )
}

function RunnerDetailPanel({
  task,
  runner,
  attemptNo,
  live,
}: {
  task: TaskDetail
  runner: RunnerExecution
  attemptNo: number
  live: boolean
}) {
  const logs = useLogTail({
    streamKey: `${task.id}:${attemptNo}:${runner.seq}`,
    live: live && runner.status === 'running',
    load: (offset) => api.getRunnerLogs(task.id, runner.seq, { attempt: attemptNo, offset }),
  })
  /** Runner 目录里的输入示例（placeholder）：详情页也能「看示例 / 复制」（用户 2026-11-11） */
  const catalogRunner = useAsync(() => api.getRunner(runner.runner_name), [runner.runner_name])

  const fileHref = (path: string | null | undefined): string | null =>
    path
      ? `/tasks/${encodeURIComponent(task.id)}/file?path=${encodeURIComponent(path)}&attempt=${attemptNo}&seq=${runner.seq}`
      : null
  const logPath = runner.log_ref ?? `attempts/${attemptNo}/runners/${runner.seq}/logs/stdout.log`

  return (
    <div className="flex flex-col gap-5 border-t border-line-soft px-5 py-4">
      {runner.error ? (
        <div className="flex flex-wrap items-center gap-2 rounded-md border border-danger/25 bg-danger-weak px-3 py-2 text-xs">
          <Badge tone="err" className="font-mono">
            {runner.error.code}
          </Badge>
          <span className="text-fg">{stripErrorCodePrefix(runner.error.code, runner.error.message)}</span>
          {runner.error.retryable ? <Badge tone="warn">可重试</Badge> : null}
        </div>
      ) : null}

      <div className="grid gap-6 lg:grid-cols-2">
        <section aria-label="执行信息">
          <h4 className="mb-2 text-xs font-medium text-fg-3">执行信息</h4>
          <dl className="flex flex-col gap-1.5">
            <KV label="Runner">
              <span className="font-mono text-xs">{runner.runner_name}@{runner.runner_version}</span>
            </KV>
            <KV label="执行环境">{runner.profile}</KV>
            <KV label="镜像">
              <span className="break-all font-mono text-xs">{runner.image_ref}</span>
            </KV>
            <KV label="镜像 digest">
              <span className="break-all font-mono text-xs text-fg-3">{runner.image_digest ?? 'unknown'}</span>
            </KV>
            <KV label="失败策略">{runner.on_failure}</KV>
            <KV label="超时">{formatDuration(runner.timeout_seconds)}</KV>
            <KV label="退出码">
              <span className="font-mono">{runner.exit_code ?? '—'}</span>
            </KV>
            {runner.status_reason ? <KV label="跳过原因">{runner.status_reason}</KV> : null}
          </dl>
        </section>

        <section aria-label="产物">
          <h4 className="mb-2 text-xs font-medium text-fg-3">产物</h4>
          <dl className="flex flex-col gap-1.5">
            <KV label="输入原文">
              <RefLink
                href={fileHref(runner.input_ref)}
                fallback="（空文件）"
                label={runner.input_ref || '（空文件）'}
                testId="runner-input-link"
              />
            </KV>
            <KV label="exports">
              <RefLink href={fileHref(runner.exports_ref)} fallback="—" label={runner.exports_ref ?? '—'} />
            </KV>
            <KV label="result.json">
              <RefLink
                href={fileHref(runner.result_ref)}
                fallback="—（见结果视图）"
                label={runner.result_ref ?? '—'}
              />
            </KV>
            <KV label="日志">
              <RefLink href={fileHref(logPath)} fallback="—" label={logPath} testId="runner-log-link" />
            </KV>
          </dl>
        </section>
      </div>

      {catalogRunner.data?.placeholder ? (
        <InputExample
          example={catalogRunner.data.placeholder}
          testIdPrefix="runner-detail"
          title={`${runner.runner_name} 的输入示例`}
        />
      ) : null}

      <LogViewer
        text={logs.text}
        loading={logs.loading}
        error={logs.error}
        coverage={logs.coverage}
        live={live && runner.status === 'running'}
        ended={!live}
        lastUpdatedAt={logs.lastUpdatedAt}
        appended={logs.appended}
        onRetry={logs.reload}
        hint={`tasks/${task.id}/attempts/${attemptNo}/runners/${runner.seq}/logs/stdout.log`}
        testIdPrefix="runner-log"
      />
    </div>
  )
}

/* ---------------------------------------------------------------- 页面 */

/**
 * 重试 = 带参重新提交（D-76，用户 2026-11-11 裁决）：跳到提交页把提交原文回填，可改后
 * 生成**新 Task（新 ID）**——这才符合「重试」的直觉；attempt 级重放（§7.8）仍保留在 API/CLI。
 *
 * 页面状态进 URL（design/impl/web-and-delivery §2 路由表）：`tab` / `attempt` / `node` 三个参数
 * 只记录用户**显式**的选择，缺省值不写——所以刷新、分享、前进后退都能回到同一处，
 * 而"刚打开"的详情永远是干净的 `/tasks/:id`。
 */
export function TaskDetailPage() {
  const { taskId = '' } = useParams<{ taskId: string }>()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  // 终态 Task 不再订阅事件（只补历史）：live 在拿到详情后翻转
  const [live, setLive] = useState(true)
  const { events, status, version, resyncToken, reconnect } = useTaskEvents(taskId, { live })
  // 连接态唯一来源：事件区小字、页内横幅都从这一个值派生（B5）
  const connection = connectionStateOf(status)
  const toast = useToast()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [cancelling, setCancelling] = useState(false)
  const [actionError, setActionError] = useState<ApiErrorBody | null>(null)

  const { auth } = useIdentity()
  /** viewer 只读：写按钮置灰 + title 提示（不靠后端 403 兜底） */
  const blocked = writeBlockedReason(auth)

  const task = useAsync(() => api.getTask(taskId), [taskId, version, resyncToken])
  const detail = task.data

  /** 改 URL 参数：`null` / 空串 = 删除。页签切换 push（后退能回上一页签），节点 / attempt 用 replace。 */
  const patchParams = useCallback(
    (patch: Record<string, string | null>, options?: { replace?: boolean }) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          for (const [key, value] of Object.entries(patch)) {
            if (value == null || value === '') next.delete(key)
            else next.set(key, value)
          }
          return next
        },
        { replace: options?.replace ?? true },
      )
    },
    [setSearchParams],
  )

  /* -------- 深链参数解析（非法值静默回退，不报错） -------- */
  const tabParam = searchParams.get('tab')
  const attemptParam = parseAttemptParam(searchParams.get('attempt'))
  const nodeParam = parseNodeParam(searchParams.get('node'))

  const terminal = detail ? isTerminalTask(detail.status) : false
  // 缺省视图按状态推导：终态先看结果，运行中只有执行细节
  const defaultView: View = terminal ? 'result' : 'detail'
  const requestedView: View | null = tabParam === 'result' || tabParam === 'detail' ? tabParam : null
  const view: View = terminal ? (requestedView ?? defaultView) : 'detail'

  useEffect(() => {
    if (!task.data) return
    setLive(!isTerminalTask(task.data.status))
  }, [task.data])

  // attempt 展示列表：默认最后一个（重试是追加不是覆盖，§7.2）
  const attempts = detail?.attempts ?? []
  const latestAttemptNo = attempts.length > 0 ? attempts[attempts.length - 1]!.attempt_no : 0
  const attemptValid = attemptParam != null && attempts.some((attempt) => attempt.attempt_no === attemptParam)
  const activeAttemptNo = attemptValid && attemptParam != null ? attemptParam : latestAttemptNo
  // 当前展示的 runner 列表：最新 attempt 用详情自带的 runners[]，历史 attempt 显式拉取
  const isLatestAttempt = detail != null && activeAttemptNo === detail.current_attempt
  const attemptRunners = useAsync(async () => {
    if (!detail) return []
    if (isLatestAttempt) return detail.runners
    const data = await api.listTaskRunners(taskId, { attempt: activeAttemptNo })
    return data
  }, [detail?.id, version, activeAttemptNo, isLatestAttempt])
  const runners = useMemo(() => {
    if (isLatestAttempt && detail) return detail.runners
    return attemptRunners.data ?? []
  }, [isLatestAttempt, detail, attemptRunners.data])
  // 历史 attempt 的 runner 列表是异步拉回来的：拉回来之前不校验 node（否则会把合法的深链当非法删掉）
  const runnersReady = isLatestAttempt || !attemptRunners.loading

  // 清掉 URL 里的非法 / 已失效参数（replace，不产生历史记录）
  useEffect(() => {
    if (!detail) return
    const patch: Record<string, string | null> = {}
    if (tabParam != null && requestedView !== view) patch.tab = null
    if (attemptParam != null && !attemptValid) patch.attempt = null
    if (nodeParam != null && runnersReady && !runners.some((runner) => runner.seq === nodeParam)) patch.node = null
    if (Object.keys(patch).length === 0) return
    patchParams(patch, { replace: true })
  }, [detail, tabParam, requestedView, view, attemptParam, attemptValid, nodeParam, runnersReady, runners, patchParams])

  /* -------- 选中节点（runner seq）：URL 里的 node 优先；否则"正在跑的那个"；终态失败任务默认落在失败的 runner 上 -------- */
  const nodeValid = nodeParam != null && runners.some((runner) => runner.seq === nodeParam)
  const selectedSeq =
    nodeValid && nodeParam != null
      ? nodeParam
      : (runners.find(isRunnerActive)?.seq ?? (terminal ? (runners.find((runner) => runner.status === 'failed')?.seq ?? null) : null))
  const selectedRunner = selectedSeq == null ? null : (runners.find((runner) => runner.seq === selectedSeq) ?? null)
  // 管道游标：第一个尚未落终态的节点；它之前的连接线视为"已走过"
  const cursorIndex = runners.findIndex((runner) => !['succeeded', 'failed', 'skipped', 'canceled'].includes(runner.status))

  const selectView = (next: View) => {
    // 点回缺省页签 → 参数删掉（URL 保持干净）
    patchParams({ tab: next === defaultView ? null : next }, { replace: false })
  }
  const selectAttempt = (attemptNo: number) => {
    // attempt 是节点的作用域：换 attempt 就把 node 一起清掉
    patchParams(
      { attempt: attemptNo === latestAttemptNo ? null : String(attemptNo), node: null },
      { replace: true },
    )
  }
  const selectNode = (seq: number) => patchParams({ node: `runner:${seq}` }, { replace: true })

  const cancel = async () => {
    setCancelling(true)
    setActionError(null)
    try {
      await api.cancelTask(taskId)
      setConfirmOpen(false)
      toast({
        title: '已提交取消请求',
        description: '先终止当前 runner → 执行 service-clean（若含部署）→ 落 canceled；状态由服务端推送',
        tone: 'warn',
      })
      task.reload()
    } catch (e) {
      setActionError(toApiError(e))
      setConfirmOpen(false)
    } finally {
      setCancelling(false)
    }
  }

  const confirmRetry = () => {
    // D-76：重试 = 带参重新提交。跳到提交页（提交原文回填、可改、提交后生成新 Task）
    void navigate(`/submit?retry=${encodeURIComponent(taskId)}`)
  }

  if (task.error) {
    /**
     * 取到 404（对象不存在 / 已被清理）不是「加载失败」—— 它是**页面不存在**，
     * 走全站统一的 404 组件（同一个组件、按上下文换文案），不摆红色错误条让人重试。
     */
    if (task.error.code === 'NOT_FOUND') {
      return (
        <NotFoundPage
          title="Task 不存在或已被清理"
          description="Task 可能已过保留期被清理，或 ID 不存在。"
        />
      )
    }
    return (
      <Card>
        <CardHeader tone="err" title="加载 Task 失败" />
        <CardBody>
          <ErrorState error={task.error} onRetry={task.reload} />
          <div className="mt-4">
            <Link to="/">
              <Button icon={<ArrowLeft className="size-3.5" aria-hidden />}>返回概览</Button>
            </Link>
          </div>
        </CardBody>
      </Card>
    )
  }

  const counts = detail?.runner_counts
  const retryBlocked = blocked
  // 标题 = Task 名（与列表"名称主行 + ID 副行"同一口径）；没起名时平台用 ID 当名字，这时只显示一次
  const displayName = detail?.name?.trim() || taskId
  const unnamed = displayName === taskId

  return (
    <>
      <div className="flex flex-wrap items-start gap-5 pb-1">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-3">
            <h1
              className={cn(
                'min-w-0 font-semibold leading-tight tracking-[-0.02em] text-fg',
                unnamed ? 'font-mono text-xl' : 'text-xl',
              )}
              data-testid="task-title"
            >
              {displayName}
            </h1>
            {detail ? <TaskStatusBadge status={detail.status} /> : null}
            <span className="flex min-w-0 items-center gap-1">
              <Tag mono data-testid="task-id" className="max-w-full">
                <span className="truncate">{taskId}</span>
              </Tag>
              <CopyButton value={taskId} label="复制 Task ID" copiedLabel="已复制 Task ID" testId="copy-task-id" />
            </span>
          </div>
          {detail ? (
            <p className="mt-1.5 text-sm text-fg-3">
              Attempt #{detail.current_attempt || '—'} · {detail.submitted_by} 提交于{' '}
              {formatDateTime(detail.submitted_at)} · 耗时 {formatDuration(runDuration(detail))}
            </p>
          ) : null}
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">
          <Link to="/"><Button variant="ghost" icon={<ArrowLeft className="size-4" aria-hidden />}>返回概览</Button></Link>
          {detail && !terminal ? <Button variant="dangerGhost" data-testid="cancel-task" disabled={Boolean(blocked)} title={blocked ?? undefined} onClick={() => setConfirmOpen(true)}>取消 Task</Button> : null}
          {detail && terminal ? <Button variant="secondary" data-testid="retry-task" disabled={Boolean(retryBlocked)} title={retryBlocked ?? '把参数带回提交页，修改后生成新 Task'} onClick={confirmRetry}>修改并重新提交</Button> : null}
        </div>
      </div>

      {/* 断线横幅（主内容顶部）：连接态与事件区同源，恢复后自动消失 */}
      {!terminal && connection === 'reconnecting' ? (
        <Banner
          tone="warn"
          title="连接断开，正在重连…"
          actions={
            <Button size="sm" variant="secondary" data-testid="reconnect-events" onClick={reconnect}>
              立即重试
            </Button>
          }
        >
          恢复后这条提示会自动消失。
        </Banner>
      ) : null}

      {actionError ? <ErrorState error={actionError} compact /> : null}

      {task.loading && !detail ? (
        <Card>
          <CardHeader title="加载 Task 详情" />
          <CardBody className="flex flex-col gap-3">
            <Skeleton className="h-3 w-1/3" />
            <Skeleton className="h-3 w-2/3" />
            <Skeleton className="h-3 w-1/2" />
          </CardBody>
        </Card>
      ) : null}

      {detail ? (
        <Tabs<string>
          ariaLabel="Task 详情视图"
          idBase="task-view"
          value={view}
          onChange={(next: string) => selectView(next as View)}
          items={
            terminal
              ? [
                  { value: 'result', label: '结果' },
                  { value: 'detail', label: '执行细节' },
                ]
              : [{ value: 'detail', label: '执行细节' }]
          }
          className="gap-6 border-b border-line bg-transparent px-0 shadow-none"
        />
      ) : null}

      {/* 结果页签（终态默认）：结论 + 三选一渲染 + 产物下载（D-74；「报告」页签已取消） */}
      {detail && terminal && view === 'result' ? (
        <section {...tabPanelProps('task-view', 'result')} data-testid="task-result-panel" className="flex flex-col gap-4">
          <TaskResultView task={detail} />
        </section>
      ) : null}

      {detail && view === 'detail' ? (
        <section {...tabPanelProps('task-view', 'detail')} className="flex flex-col gap-4">
          {/* 执行概览 = 原来的"概要卡" + "管道时间线卡"（§2.1：主内容不超过 4 个块） */}
          <Card data-testid="detail-overview">
            <CardHeader
              title="执行概览"
              sub={!terminal ? CONNECTION_LABEL[connection] : undefined}
              actions={
                attempts.length > 1 ? (
                  <div role="group" aria-label="切换 attempt" className="flex flex-wrap items-center gap-1.5">
                    {attempts.map((attempt) => {
                      const active = attempt.attempt_no === activeAttemptNo
                      return (
                        <button
                          key={attempt.attempt_no}
                          type="button"
                          aria-pressed={active}
                          onClick={() => selectAttempt(attempt.attempt_no)}
                          className={cn(
                            'inline-flex h-8 items-center whitespace-nowrap rounded-full border px-3 text-xs transition-colors duration-150',
                            'outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50',
                            active
                              ? 'border-primary bg-primary-weak font-medium text-primary-text'
                              : 'border-line bg-surface text-fg-2 hover:border-line-strong hover:text-fg',
                          )}
                        >
                          attempt #{attempt.attempt_no} · {attemptStatusMeta(attempt.status).label}
                          {attempt.trigger === 'retry' ? ' · 重试' : ''}
                        </button>
                      )
                    })}
                    {!isLatestAttempt ? <span className="text-xs text-fg-3">历史 attempt（只读）</span> : null}
                  </div>
                ) : (
                  <span className="text-xs text-fg-3">attempt #{latestAttemptNo || '—'}</span>
                )
              }
            />

            <StatStrip>
              <StatItem
                data-testid="detail-progress"
                label="执行进度"
                sub={
                  resultSegments(counts)
                    .filter((segment) => ['failed', 'succeeded', 'skipped', 'canceled'].includes(segment.key))
                    .map((segment) => `${segment.label} ${segment.count}`)
                    .join(' · ') || '尚无结论'
                }
              >
                {counts
                  ? progressHeadline({
                      status: detail.status,
                      counts,
                      deployPhase: detail.deploy?.phase ?? null,
                      deployWaitedSeconds: detail.deploy?.waited_seconds ?? null,
                    })
                  : '—'}
              </StatItem>
              <StatItem label="耗时" size="lg">
                {formatDuration(runDuration(detail))}
              </StatItem>
              <StatItem label="提交人" sub={formatDateTime(detail.submitted_at)}>
                {detail.submitted_by}
              </StatItem>
              <StatItem label="Endpoint" mono sub={detail.endpoint?.model_name ? `模型 ${detail.endpoint.model_name}` : undefined}>
                {detail.endpoint?.url ?? '—'}
              </StatItem>
            </StatStrip>

            <CardBody className="flex flex-col gap-5">
              {detail.error ? (
                <div className="flex flex-wrap items-center gap-2 rounded-md border border-danger/25 bg-danger-weak px-3 py-2 text-xs">
                  <Badge tone="err" className="font-mono">
                    {detail.error.code}
                  </Badge>
                  <span className="text-fg">{stripErrorCodePrefix(detail.error.code, detail.error.message)}</span>
                  {detail.error.retryable ? <Badge tone="warn">可重试</Badge> : null}
                </div>
              ) : null}

              <dl className="grid gap-x-10 gap-y-2 sm:grid-cols-2 xl:grid-cols-3">
                <KV label="开始时间">{formatDateTime(detail.started_at)}</KV>
                <KV label="结束时间">{formatDateTime(detail.finished_at)}</KV>
                <KV label="当前 attempt">{detail.current_attempt === 0 ? '—（尚未开始）' : `#${detail.current_attempt}`}</KV>
                <KV label="模型">{detail.endpoint?.model_name ?? '—'}</KV>
                {detail.secret_env && detail.secret_env.length > 0 ? (
                  <KV label="凭据引用">
                    {detail.secret_env.map((s) => (
                      <Tag key={s.name} mono className="mr-1">
                        {s.name} → {s.secret_ref}
                      </Tag>
                    ))}
                  </KV>
                ) : null}
                <KV label="revision">{detail.revision ?? '—'}</KV>
                {detail.retry_of ? (
                  <KV label="retry_of">
                    <Link to={`/tasks/${encodeURIComponent(detail.retry_of)}`} className="font-mono text-xs text-primary-text hover:underline">
                      {detail.retry_of}
                    </Link>
                  </KV>
                ) : null}
              </dl>

              <section aria-labelledby="pipeline-title">
                <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                  <h3 id="pipeline-title" className="text-sm font-semibold text-fg">
                    runner 管道时间线
                  </h3>
                  <span className="text-xs text-fg-3">
                    attempt #{activeAttemptNo || '—'} · {runners.length} 个节点
                  </span>
                </div>
                {runners.length === 0 ? (
                  <p className="text-xs text-fg-3">该 attempt 还没有 runner 执行记录。</p>
                ) : (
                  <ol className="flex items-center gap-2 overflow-x-auto pb-1" aria-label="runner 管道时间线">
                    {runners.map((runner, index) => (
                      <li key={runner.seq} className="flex shrink-0 items-center gap-2" data-chain-node>
                        <PipelineNode
                          name={runner.name}
                          role={runner.role}
                          status={runner.status}
                          meta={runnerMeta(runner)}
                          active={selectedRunner?.seq === runner.seq}
                          onClick={() => selectNode(runner.seq)}
                        />
                        {index === runners.length - 1 ? null : (
                          /* 连接线：游标之前（已走过）淡主色，之后浅灰 */
                          <span
                            data-testid="task-chain-arrow"
                            aria-hidden
                            className={cn(
                              'h-px w-5 shrink-0',
                              cursorIndex === -1 || index < cursorIndex ? 'bg-primary/40' : 'bg-line-strong',
                            )}
                          />
                        )}
                      </li>
                    ))}
                  </ol>
                )}
                {deployStateMeta(detail.deploy?.phase).label !== '未启动' ? (
                  <p className="mt-2 text-xs text-fg-3">
                    当前部署阶段：{deployStateMeta(detail.deploy?.phase).label}
                  </p>
                ) : null}
              </section>
            </CardBody>
          </Card>

          {/* deploy 节点：deploy-state.json 的 phase / 水位 / 已等待时长（无位次，D-46）+ Pod 分页签日志 */}
          {detail.deploy ? <DeploySection task={detail} version={version} /> : null}

          {/* 选中 runner 的详情（含日志）；deploy / clean 的日志也在各自节点下读 */}
          {selectedRunner ? (
            <Card>
              <CardHeader
                title={
                  <span className="flex flex-wrap items-center gap-2">
                    <span className="mr-1.5 font-mono text-xs font-normal text-fg-3">#{selectedRunner.seq}</span>
                    {selectedRunner.name}
                  </span>
                }
                sub={`${selectedRunner.runner_name}@${selectedRunner.runner_version} · ${ROLE_LABEL[selectedRunner.role]} · attempt #${activeAttemptNo || '—'}`}
                actions={
                  <span className="flex flex-wrap items-center gap-2">
                    {selectedRunner.endpoint_exclusive ? <Tag>独占</Tag> : null}
                    {selectedRunner.waiting_reason ? <WaitingReasonTag reason={selectedRunner.waiting_reason} /> : null}
                    <RunnerStatusBadge status={selectedRunner.status} />
                  </span>
                }
              />
              <RunnerDetailPanel
                task={detail}
                runner={selectedRunner}
                attemptNo={activeAttemptNo || 1}
                live={!terminal && isLatestAttempt}
              />
            </Card>
          ) : null}

          {/* 事件（用户 2026-11-11：事件是执行细节的一部分，不再单独页签） */}
          <Card data-testid="task-events-panel">
            <CardHeader
              title="执行事件"
              sub={
                terminal
                  ? `Task 已结束 · 历史事件共 ${events.length} 条`
                  : `${connection === 'live' ? '实时更新中 · 断开后会自动重连' : CONNECTION_LABEL[connection]} · 共 ${events.length} 条`
              }
            />
            <CardBody>
              <EventTimeline events={events} connection={connection} ended={terminal} />
            </CardBody>
          </Card>
        </section>
      ) : null}

      <Dialog
        open={confirmOpen}
        onClose={() => setConfirmOpen(false)}
        title="取消这个 Task？"
        description="取消后不可逆，等 clean 结束后 Task 变为已取消。"
        footer={
          <>
            <Button onClick={() => setConfirmOpen(false)}>不取消</Button>
            <Button variant="danger" loading={cancelling} onClick={() => void cancel()}>
              确认取消
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3 text-xs text-fg-2">
          <div className="rounded-md border border-line-soft bg-surface-2 p-3">
            <p className="font-medium text-fg">将标记 SKIPPED（未执行）</p>
            <p className="mt-1 text-2xs text-fg-3">还没开始的 runner（pending / queued），reason=canceled。</p>
          </div>
          <div className="rounded-md border border-line-soft bg-surface-2 p-3">
            <p className="font-medium text-fg">将终止并标记 CANCELED</p>
            <p className="mt-1 text-2xs text-fg-3">正在跑的 runner（preparing / running）。</p>
          </div>
          {detail?.deploy && ['queued', 'accepted', 'deploying'].includes(detail.deploy.phase ?? '') ? (
            <Banner tone="warn" title="当前部署未就绪">
              取消后会执行 service-clean（拆除已部署资源，finally 语义）；clean 完成才落终态，可能不是即时生效。
            </Banner>
          ) : detail?.deploy ? (
            <Banner tone="warn" title="取消会执行 service-clean">
              拆除已部署资源（finally 语义）；clean 完成才落终态，可能不是即时生效。
            </Banner>
          ) : null}
        </div>
      </Dialog>
    </>
  )
}
