import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { ArrowLeft, ArrowUpRight, ChevronRight, Eye } from 'lucide-react'
import { api, writeBlockedReason } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, Deploy, RunnerExecution, TaskDetail } from '@/api/types'
import { EventTimeline, connectionStateOf } from '@/components/app/EventTimeline'
import { LogViewer, isLogNotReady } from '@/components/app/LogViewer'
import { TaskResultView } from '@/components/app/TaskResultView'
import { InputSnapshot } from '@/components/app/InputSnapshot'
import { DeployStateBadge, RunnerStatusBadge, TaskStatusBadge } from '@/components/app/StatusBadge'
import { Button } from '@/components/ui/button'
import { Card, CardBody, CardHeader } from '@/components/ui/card'
import { CopyButton } from '@/components/ui/copy-button'
import { Dialog } from '@/components/ui/dialog'
import { KV } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Banner, ErrorState } from '@/components/ui/states'
import { stripErrorCodePrefix } from '@/lib/error-format'
import { fileViewerUrl } from '@/lib/file-viewer'
import { podPendingEvents, podPendingLines } from '@/lib/runner-pod'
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
  isTerminalTask,
  progressHeadline,
  resultSegments,
  runnerStatusMeta,
  waitingReasonLabel,
} from '@/lib/status'
import { cn, formatDateTime, formatDuration, runDuration } from '@/lib/utils'

/*
 * Task 详情（v3，2026-12-01 识图审计后重排）：
 *
 *   页头（吸顶一行）：← 概览 · 名称 · 状态 · ID ⧉ · …… · 取消 Task
 *   页签：结果 ｜ 执行细节
 *   执行细节 = 执行概览（进度主视觉 + 结论 + attempt + 步骤条）→ 选中 runner 的详情与日志（卡头吸顶）
 *            → 部署（Pods + Pod 日志）→ 执行事件
 *
 * 三条纪律：
 *  - 每项事实只出现一次：提交人 / 时间 / 耗时在页头，Attempt 在概览的切换器，进度在概览的主视觉；
 *  - 能点的看起来就能点（行尾 › / 描边按钮 / ↗ 链接），不能点的不装（ID 是等宽文本不是芯片，统计不画格子）；
 *  - 页面打开时停在最上面（事件列表只滚自己，不再 scrollIntoView 整页）。
 */

type View = 'result' | 'detail'

/** 状态色点（与 Badge 的普通态同一套色） */
const TONE_DOT: Record<string, string> = {
  ok: 'bg-success',
  info: 'bg-primary',
  warn: 'bg-warn',
  err: 'bg-danger',
  muted: 'bg-fg-3',
  primary: 'bg-primary',
}

const RUNNER_ROLE_LABEL: Record<RunnerExecution['role'], string> = {
  deploy: '部署',
  pre_check: 'pre_check',
  test: 'test',
  clean: 'clean',
}

function isRunnerActive(runner: RunnerExecution): boolean {
  return runner.status === 'running' || runner.status === 'preparing'
}

function runnerDuration(runner: RunnerExecution): string {
  if (!runner.started_at) return '—'
  const start = new Date(runner.started_at).getTime()
  const end = runner.finished_at ? new Date(runner.finished_at).getTime() : Date.now()
  return formatDuration(Math.max(0, Math.round((end - start) / 1000)))
}

function runnerMeta(runner: RunnerExecution): string {
  // 终态不再看 waiting_reason（后端落终态时清掉；防御性：mock / 旧数据可能残留）
  if (['skipped', 'succeeded', 'failed', 'canceled'].includes(runner.status)) {
    if (runner.status === 'skipped' && runner.status_reason) {
      switch (runner.status_reason) {
        case 'manual_skip':
          return '手动跳过' // D-84
        case 'upstream_abort':
          return '前序失败，未执行'
        default:
          return '取消，未执行'
      }
    }
    return runnerDuration(runner)
  }
  if (runner.waiting_reason) return waitingReasonLabel(runner.waiting_reason)
  if (runner.status === 'pending') return '等待前序 runner'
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

/* ---------------------------------------------------------------- 步骤条 */

/**
 * 管道时间线的单个节点（纯展示：节点是按钮，不是拖拽画布；严格串行单链，web-and-delivery §4.2）。
 * 无卡片边框：圆点 + 名称 / 状态 · 耗时两行；选中 = 名称主色加粗，失败 = 红点红名，正在跑 = 呼吸点。
 */
function StepNode({
  name,
  status,
  meta,
  active,
  onClick,
}: {
  name: string
  status: string
  meta: string
  active?: boolean
  onClick: () => void
}) {
  const statusMeta = runnerStatusMeta(status)
  const running = status === 'running' || status === 'preparing'
  const failed = status === 'failed'
  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={`${name}（${statusMeta.label}）`}
      aria-current={active ? 'true' : undefined}
      data-status={status}
      className={cn(
        'flex w-[11rem] shrink-0 flex-col gap-0.5 rounded-sm py-1 text-left outline-none',
        'focus-visible:ring-[3px] focus-visible:ring-ring/50',
      )}
    >
      <span className="flex items-center gap-1.5">
        {running ? (
          <span className="live-dot" aria-hidden />
        ) : (
          <span className={cn('size-1.5 shrink-0 rounded-full', TONE_DOT[statusMeta.tone] ?? TONE_DOT.muted)} aria-hidden />
        )}
        <span
          className={cn(
            'truncate text-sm',
            active ? 'font-semibold text-primary-text' : failed ? 'font-medium text-danger-text' : 'font-medium text-fg',
          )}
        >
          {name}
        </span>
      </span>
      <span className="truncate pl-3 text-xs text-fg-3">
        {statusMeta.label}
        {meta ? ` · ${meta}` : ''}
      </span>
    </button>
  )
}

/* ---------------------------------------------------------------- 部署区块 */

/** deploy-state.json 的 phase 一句话（D-47 / D-70；queued / accepted 是平台推断的阶段，以 Genet 实际进度为准）。 */
function deployPhaseText(deploy: Deploy): string {
  switch (deploy.phase) {
    case 'queued':
      return '排队中，等部署方资源'
    case 'accepted':
      return '已受理'
    case 'deploying':
      return '部署中'
    case 'ready':
      return '就绪'
    case 'blocked':
      return '被阻塞，Task 将以 service_unavailable 结束'
    case null:
    case undefined:
      return '尚未启动'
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
  // 部署描述原文 = deploy runner（注入恒为 seq=1）的输入原文，落档在
  // attempts/<n>/input/1/params.yaml；点击走整页文件查看器（与 runner 的「输入原文」一致）。
  const attemptNo = Math.max(1, task.current_attempt)
  const deployInputPath = `attempts/${attemptNo}/input/1/params.yaml`
  const deployInputHref = fileViewerUrl(
    task.id,
    { path: deployInputPath, attempt: attemptNo, seq: 1 },
    window.location.search,
  )

  return (
    <Card id="deploy-section">
      <CardHeader
        title="部署"
        sub={`service-deploy${deploy.release_name ? ` · release ${deploy.release_name}` : ''}`}
        actions={
          <span className="flex flex-wrap items-center gap-3">
            <DeployStateBadge state={phase} />
            {waited != null ? <span className="text-xs text-fg-3">已等待 {formatDuration(waited)}</span> : null}
            {!isTerminalTask(task.status) ? (
              <span className="inline-flex items-center gap-1.5 text-xs text-success-text">
                <span className="live-dot" aria-hidden />
                实时
              </span>
            ) : null}
          </span>
        }
      />

      <CardBody className="flex flex-col gap-4">
        {phase === 'queued' ? (
          // D-46：部署方只给水位计数，排队发生在 Volcano 层，没有位次。
          <Banner tone="warn" title="部署排队中">
            {queue ? (
              <span className="font-mono text-xs">
                队列水位 pending {queue.pending ?? '—'} · inqueue {queue.inqueue ?? '—'} · running {queue.running ?? '—'}
              </span>
            ) : (
              '排队计入部署总窗口，期间可以取消。'
            )}
          </Banner>
        ) : null}
        {phase === 'blocked' && deploy.reason ? (
          <Banner tone="err" title={`被阻塞：${deploy.reason}`}>
            service-deploy 以 DEPLOY_BLOCKED 结束，Task 收口为 service_unavailable。
          </Banner>
        ) : null}

        <dl className="grid gap-x-8 gap-y-1.5 sm:grid-cols-2 xl:grid-cols-3">
          <KV label="阶段">{deployPhaseText(deploy)}</KV>
          <KV label="Pod">
            {pods.length === 0 ? (phase === 'ready' ? '已回收' : '尚未产生') : `${pods.length} 个（${pods.map((p) => p.role ?? '—').join(' / ')}）`}
          </KV>
          <KV label="Endpoint">
            {task.endpoint?.url ? <span className="break-all font-mono text-xs text-fg-2">{task.endpoint.url}</span> : '—'}
          </KV>
          {deploy.input ? (
            <KV label="部署描述原文">
              <RefLink
                href={deployInputHref}
                fallback="—"
                label={`${deployInputPath.split('/').pop()} · attempt #${attemptNo}`}
                testId="deploy-spec-link"
              />
            </KV>
          ) : null}
        </dl>

        {snapshot.error ? <ErrorState error={snapshot.error} onRetry={snapshot.reload} compact /> : null}

        {pods.length > 0 ? (
          <div data-testid="deploy-pods">
            <TableWrap>
              <Table>
                <THead>
                  <TR className="hover:bg-transparent">
                    <TH>Pod</TH>
                    <TH>角色</TH>
                    <TH>状态</TH>
                    <TH>重启</TH>
                    <TH>节点</TH>
                  </TR>
                </THead>
                <TBody>
                  {pods.map((pod) => (
                    <TR key={pod.name} className="hover:bg-transparent">
                      <TD>
                        <button
                          type="button"
                          data-testid="deploy-pod-name"
                          onClick={() => {
                            setSelectedPod(pod.name)
                            document.getElementById('deploy-logs')?.scrollIntoView({ behavior: 'smooth', block: 'start' })
                          }}
                          className="inline-flex h-8 max-w-full items-center break-all text-left font-mono text-xs text-primary-text hover:underline"
                          title={`查看 ${pod.name} 的日志`}
                        >
                          <span className="truncate">{pod.name}</span>
                          <ArrowUpRight className="ml-1 size-3 shrink-0" aria-hidden />
                        </button>
                      </TD>
                      <TD className="font-mono text-xs text-fg-3">{pod.role ?? '—'}</TD>
                      <TD>
                        <BadgeLike ok={pod.ready ?? false}>{pod.ready ? '已就绪' : '未就绪'}</BadgeLike>
                      </TD>
                      <TD className="tabular-nums">
                        {(pod.restarts ?? 0) > 0 ? (
                          <span className="font-medium text-warn-text" data-tone="warn">
                            {pod.restarts} 次
                          </span>
                        ) : 0}
                      </TD>
                      <TD className="text-xs text-fg-3">{pod.node ?? '—'}</TD>
                    </TR>
                  ))}
                </TBody>
              </Table>
            </TableWrap>
          </div>
        ) : (
          /* Pod 拓扑为空（排队中 / 已回收 / 外接模式） */
          <div data-testid="deploy-pods">
            <p className="text-xs text-fg-3">暂无 Pod</p>
          </div>
        )}

        <div id="deploy-logs" className="border-t border-line-soft pt-4">
          <h4 className="mb-1 text-xs font-medium text-fg-3">部署 Pod 日志</h4>
          <DeployLogsPanel
            taskId={task.id}
            deployState={phase ?? null}
            pods={pods}
            live={!isTerminalTask(task.status)}
            pod={selectedPod}
            onPodChange={setSelectedPod}
          />
        </div>
      </CardBody>
    </Card>
  )
}

/** 「就绪 / 未就绪」：色点 + 文字（不是胶囊） */
function BadgeLike({ ok, children }: { ok: boolean; children: ReactNode }) {
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-xs text-fg">
      <span className={cn('size-1.5 shrink-0 rounded-full', ok ? 'bg-success' : 'bg-warn')} aria-hidden />
      {children}
    </span>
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
      className="inline-flex h-8 max-w-full items-center gap-1 break-all font-mono text-xs text-primary-text hover:underline"
    >
      <span className="min-w-0 break-all">{label}</span>
      <ArrowUpRight className="size-3 shrink-0" aria-hidden />
      <span className="sr-only">查看</span>
    </Link>
  )
}

function RunnerDetailPanel({
  task,
  runner,
  attemptNo,
  live,
  onSkip,
  skipBlocked = null,
}: {
  task: TaskDetail
  runner: RunnerExecution
  attemptNo: number
  live: boolean
  /** D-84：点「跳过」交给父组件弹确认框 */
  onSkip?: (runner: RunnerExecution) => void
  /** D-84：viewer 只读等原因 → 按钮置灰并说明 */
  skipBlocked?: string | null
}) {
  // 非终态 + 非 clean 才能跳（clean 是收口动作，D-84 ④）
  const canSkip =
    !['succeeded', 'failed', 'skipped', 'canceled'].includes(runner.status) && runner.role !== 'clean'
  // 轮询在 preparing 也要开（#178）：Pod 起来 → 写第一行日志，轮询自动拿到；否则 pending 期间的
  // 404（log_not_ready）会一直停在那，用户切走再回来才刷新
  const logs = useLogTail({
    streamKey: `${task.id}:${attemptNo}:${runner.seq}`,
    live: live && (runner.status === 'running' || runner.status === 'preparing'),
    load: (offset) => api.getRunnerLogs(task.id, runner.seq, { attempt: attemptNo, offset }),
  })
  // 日志还没就绪 → 拉 Pod 快照，告诉用户「在等什么」（Pod 名 / ns / 阶段 / 卡在哪 / 事件）
  const notReady = isLogNotReady(logs.error)
  const pod = useAsync(
    () => (notReady ? api.getRunnerPod(task.id, runner.seq, { attempt: attemptNo }) : Promise.resolve(null)),
    [task.id, runner.seq, attemptNo, notReady],
  )
  const pendingInfo = useMemo(() => podPendingLines(pod.data), [pod.data])

  const fileHref = (path: string | null | undefined): string | null =>
    path
      ? fileViewerUrl(task.id, { path, attempt: attemptNo, seq: runner.seq }, window.location.search)
      : null
  const logPath = runner.log_ref ?? `attempts/${attemptNo}/runners/${runner.seq}/logs/stdout.log`
  const failed = runner.status === 'failed'
  const isTestRole = runner.role === 'test' || runner.role === 'pre_check'

  return (
    // 卡头吸顶：往下滚日志时始终知道在看哪个 runner。overflow-visible 才能让 sticky 生效（Card 默认 overflow-hidden）。
    <Card id="runner-detail" className="overflow-visible" data-testid="runner-detail">
      <CardHeader
        className="sticky top-14 z-10 rounded-t-[10px] bg-surface px-5 py-3"
        title={
          <span className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs font-normal text-fg-3">#{runner.seq}</span>
            {runner.name}
          </span>
        }
        sub={`${runner.runner_name}@${runner.runner_version} · ${RUNNER_ROLE_LABEL[runner.role]} · attempt #${attemptNo}`}
        actions={
          <span className="flex flex-wrap items-center gap-3">
            {runner.endpoint_exclusive ? <span className="text-xs text-fg-3">独占 Endpoint</span> : null}
            {runner.waiting_reason ? <span className="text-xs text-warn-text">{waitingReasonLabel(runner.waiting_reason)}</span> : null}
            <RunnerStatusBadge status={runner.status} />
            {/* D-84 手动跳过：非终态 + 非 clean 才显示；viewer 置灰并说明原因 */}
            {canSkip ? (
              <Button
                size="sm"
                variant="ghost"
                data-testid="skip-runner"
                disabled={Boolean(skipBlocked)}
                title={skipBlocked ?? '跳过这个 runner，Task 继续执行后面的 runner'}
                onClick={() => onSkip?.(runner)}
              >
                跳过
              </Button>
            ) : null}
          </span>
        }
      />
      <div className="flex flex-col gap-4 px-5 py-4">
        {runner.error ? (
          <div className="flex flex-wrap items-center gap-2 border-l-[3px] border-danger py-0.5 pl-3 text-xs">
            <span className="font-mono text-danger-text">{runner.error.code}</span>
            <span className="min-w-0 flex-1 text-fg">{stripErrorCodePrefix(runner.error.code, runner.error.message)}</span>
          </div>
        ) : null}

        <dl className="grid gap-x-8 gap-y-1.5 sm:grid-cols-2 xl:grid-cols-3">
          <KV label="执行环境">{runner.profile}</KV>
          <KV label="镜像">
            <span className="break-all font-mono text-xs text-fg-2">{runner.image_ref}</span>
          </KV>
          {runner.exit_code != null ? (
            <KV label="退出码">
              <span className={cn('font-mono', failed && 'font-medium text-danger-text')}>{runner.exit_code}</span>
            </KV>
          ) : null}
          {/* input_ref 是目录（E-Q8）；有派生文件路径时链接到 params.<ext>（查看器可预览，#167） */}
          <KV label="输入原文">
            <RefLink
              href={fileHref(runner.input_file || runner.input_ref)}
              fallback="（空文件）"
              label={runner.input_file || runner.input_ref || '（空文件）'}
              testId="runner-input-link"
            />
          </KV>
          {runner.exports_ref ? (
            <KV label="exports">
              <RefLink href={fileHref(runner.exports_ref)} fallback="—" label={runner.exports_ref} />
            </KV>
          ) : null}
          {runner.result_ref ? (
            <KV label="result.json">
              <RefLink href={fileHref(runner.result_ref)} fallback="—" label={runner.result_ref} />
            </KV>
          ) : isTestRole ? (
            <KV label="result.json">
              <span className="text-fg-3">{live ? '结束后生成' : '无结果文件'}</span>
            </KV>
          ) : null}
        </dl>

        {/* 输入快照（§5.7 冻结快照，#167）：提交时真正落档的输入原文，等宽只读 + 复制；
            折叠懒拉取，超 2MB / 读取失败降级为上面的 RefLink */}
        {runner.input_file ? (
          <InputSnapshot
            taskId={task.id}
            path={runner.input_file}
            attemptNo={attemptNo}
            seq={runner.seq}
            testIdPrefix="runner-detail"
          />
        ) : null}

        {/* 低频配置收进「更多信息」：排障时用得上，但不该占首屏 */}
        <details className="group -mb-1">
          <summary className="flex h-8 cursor-pointer list-none items-center gap-1 text-xs text-fg-3 hover:text-fg-2 [&::-webkit-details-marker]:hidden">
            <ChevronRight className="size-3.5 transition-transform group-open:rotate-90" aria-hidden />
            更多信息
          </summary>
          <dl className="mt-2 grid gap-x-8 gap-y-1.5 sm:grid-cols-2 xl:grid-cols-3">
            <KV label="失败策略">{runner.on_failure}</KV>
            <KV label="超时">{formatDuration(runner.timeout_seconds)}</KV>
            <KV label="镜像 digest">
              <span className="break-all font-mono text-xs text-fg-3">{runner.image_digest ?? 'unknown'}</span>
            </KV>
            {runner.status_reason ? <KV label="跳过原因">{runner.status_reason}</KV> : null}
          </dl>
        </details>

        <LogViewer
          text={logs.text}
          loading={logs.loading}
          error={logs.error}
          coverage={logs.coverage}
          live={live && (runner.status === 'running' || runner.status === 'preparing')}
          ended={!live}
          lastUpdatedAt={logs.lastUpdatedAt}
          appended={logs.appended}
          onRetry={logs.reload}
          source={{ label: 'stdout.log', href: fileHref(logPath), testId: 'runner-log-link' }}
          pending={notReady ? { ...(pendingInfo ?? { title: '等待 Pod 就绪，暂无日志' }), events: podPendingEvents(pod.data) } : null}
          testIdPrefix="runner-log"
        />
      </div>
    </Card>
  )
}

/* ---------------------------------------------------------------- 页面 */

/**
 * 重试 = 带参重新提交（D-76）：跳到提交页把提交原文回填，可改后生成**新 Task（新 ID）**。
 * 页面状态进 URL（design/impl/web-and-delivery §2 路由表）：`tab` / `attempt` / `node` 三个参数
 * 只记录用户**显式**的选择，缺省值不写。
 */
export function TaskDetailPage() {
  const { taskId = '' } = useParams<{ taskId: string }>()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  // 终态 Task 不再订阅事件（只补历史）：live 在拿到详情后翻转
  const [live, setLive] = useState(true)
  const { events, status, version, resyncToken, reconnect } = useTaskEvents(taskId, { live })
  const connection = connectionStateOf(status)
  const toast = useToast()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [cancelling, setCancelling] = useState(false)
  // D-84 手动跳过：待确认的 runner / 提交中
  const [skipTarget, setSkipTarget] = useState<RunnerExecution | null>(null)
  const [skipping, setSkipping] = useState(false)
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

  /* -------- 选中节点：URL 的 node 优先；否则正在跑的；终态失败任务默认落在失败的 runner 上 -------- */
  const nodeValid = nodeParam != null && runners.some((runner) => runner.seq === nodeParam)
  const activeRunner = runners.find(isRunnerActive) ?? null
  const failedRunner = runners.find((runner) => runner.status === 'failed') ?? null
  const selectedSeq =
    nodeValid && nodeParam != null
      ? nodeParam
      : (activeRunner?.seq ?? (terminal ? (failedRunner?.seq ?? null) : null))
  const selectedRunner = selectedSeq == null ? null : (runners.find((runner) => runner.seq === selectedSeq) ?? null)
  // 步骤条游标：第一个尚未落终态的节点；它之前的连接线视为"已走过"
  const cursorIndex = runners.findIndex((runner) => !['succeeded', 'failed', 'skipped', 'canceled'].includes(runner.status))
  const runnerNameOf = useCallback((seq: number | null | undefined) => runners.find((runner) => runner.seq === seq)?.name, [runners])

  const selectView = (next: View) => patchParams({ tab: next === defaultView ? null : next }, { replace: false })
  const selectAttempt = (attemptNo: number) =>
    patchParams({ attempt: attemptNo === latestAttemptNo ? null : String(attemptNo), node: null }, { replace: true })
  const selectNode = (seq: number, scroll = false) => {
    patchParams({ node: `runner:${seq}` }, { replace: true })
    if (scroll) requestAnimationFrame(() => document.getElementById('runner-detail')?.scrollIntoView({ behavior: 'smooth', block: 'start' }))
  }

  const cancel = async () => {
    setCancelling(true)
    setActionError(null)
    try {
      await api.cancelTask(taskId)
      setConfirmOpen(false)
      toast({
        title: '已提交取消请求',
        description: '先终止当前 runner，再执行 service-clean（若含部署），最后落 canceled',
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
    void navigate(`/submit?retry=${encodeURIComponent(taskId)}`)
  }

  // D-84：确认跳过——只动这一个 runner，后面的照常跑
  const skipRunner = async () => {
    if (!skipTarget) return
    setSkipping(true)
    setActionError(null)
    try {
      const res = await api.skipRunner(taskId, skipTarget.seq, { attempt: skipTarget.attempt_no })
      setSkipTarget(null)
      toast({
        title: res.applied ? `已跳过 #${skipTarget.seq} ${skipTarget.name}` : `#${skipTarget.seq} 已是跳过状态`,
        description: res.applied ? '后面的 runner 照常执行' : undefined,
        tone: 'ok',
      })
      task.reload()
    } catch (e) {
      setActionError(toApiError(e))
      setSkipTarget(null)
    } finally {
      setSkipping(false)
    }
  }

  if (task.error) {
    if (task.error.code === 'NOT_FOUND') {
      return <NotFoundPage title="Task 不存在或已被清理" description="Task 可能已过保留期被清理，或 ID 不存在。" />
    }
    return (
      <Card>
        <CardHeader title="加载 Task 失败" />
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
  // 页头状态：运行中但部署在排队时，用户关心的事实是"排队中"
  const headerStatus =
    detail && detail.status === 'running' && detail.deploy?.phase === 'queued' ? 'queued' : detail?.status
  // 标题 = Task 名（与列表"名称主行 + ID 副行"同口径）；没起名时平台用 ID 当名字，这时只显示一次
  const displayName = detail?.name?.trim() || taskId
  const unnamed = displayName === taskId
  const running = detail ? !isTerminalTask(detail.status) : false

  /* 进度主视觉的文案（detail-progress 内同时要含 `已结束 E / T` 与分段计数） */
  const headline = detail
    ? progressHeadline({
        status: detail.status,
        counts,
        deployPhase: detail.deploy?.phase ?? null,
        deployWaitedSeconds: detail.deploy?.waited_seconds ?? null,
      })
    : ''
  const endedCount = counts ? counts.succeeded + counts.failed + (counts.skipped ?? 0) + (counts.canceled ?? 0) : 0
  const total = counts?.total ?? 0
  const bigText = /^已结束/.test(headline) ? headline : total > 0 ? `${endedCount} / ${total}` : '—'
  const stateText = /^已结束/.test(headline)
    ? detail?.status === 'succeeded'
      ? '全部通过'
      : detail?.status === 'canceled'
        ? '已取消'
        : failedRunner
          ? `${failedRunner.name} 失败`
          : '失败'
    : activeRunner
      ? `${activeRunner.name} ${runnerStatusMeta(activeRunner.status).label} · 已运行 ${detail ? formatDuration(runDuration(detail)) : '—'}`
      : headline
  const segments = resultSegments(counts)
  const failedSegments = segments.filter((segment) => ['failed', 'succeeded', 'skipped', 'canceled'].includes(segment.key))

  return (
    <>
      {/* 吸顶页头：一行放得下"这是哪个 Task、什么状态、能做什么" */}
      <div className="sticky top-0 z-20 -mx-7 -mt-7 flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-line-soft bg-background px-7 py-3 max-[768px]:-mx-4 max-[768px]:-mt-4 max-[768px]:px-4">
        <Link
          to="/"
          className="inline-flex h-8 shrink-0 items-center gap-1 text-xs text-fg-3 transition-colors hover:text-fg focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50"
        >
          <ArrowLeft className="size-3.5" aria-hidden />
          概览
        </Link>
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-3">
          <h1
            className={cn('min-w-0 truncate font-semibold leading-tight tracking-[-0.02em] text-fg', unnamed ? 'font-mono text-lg' : 'text-lg')}
            data-testid="task-title"
          >
            {displayName}
          </h1>
          {detail ? <TaskStatusBadge status={headerStatus ?? detail.status} /> : null}
          <span className="flex min-w-0 items-center gap-0.5">
            <span data-testid="task-id" className="truncate font-mono text-xs text-fg-3">
              {taskId}
            </span>
            <CopyButton value={taskId} label="复制 Task ID" copiedLabel="已复制 Task ID" testId="copy-task-id" />
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {detail && !terminal ? (
            <Button
              variant="dangerOutline"
              size="sm"
              data-testid="cancel-task"
              disabled={Boolean(blocked)}
              title={blocked ?? undefined}
              onClick={() => setConfirmOpen(true)}
            >
              取消 Task
            </Button>
          ) : null}
        </div>
      </div>

      {detail ? (
        <p className="-mt-3 text-xs text-fg-3">
          {detail.submitted_by} 提交于 {formatDateTime(detail.submitted_at)} · {running ? '已运行' : '耗时'}{' '}
          {formatDuration(runDuration(detail))}
        </p>
      ) : null}

      {/* 断线横幅：连接态与事件区同源，恢复后自动消失 */}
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

      {/* 结果页签（终态默认）：结论 + 主动作 + runner 结果 + 产物下载 */}
      {detail && terminal && view === 'result' ? (
        <section {...tabPanelProps('task-view', 'result')} data-testid="task-result-panel" className="flex flex-col gap-4">
          <TaskResultView task={detail} retryBlocked={blocked} onRetry={confirmRetry} />
        </section>
      ) : null}

      {detail && view === 'detail' ? (
        <section {...tabPanelProps('task-view', 'detail')} className="flex flex-col gap-4">
          {/* 执行概览：进度主视觉 + 结论 + attempt + 步骤条（§2.1：主内容不超过 4 个块） */}
          <Card data-testid="detail-overview">
            <CardBody className="flex flex-col gap-5">
              <div className="flex flex-wrap items-start gap-x-6 gap-y-4">
                <div className="min-w-0 flex-1 basis-64">
                  <div data-testid="detail-progress" className="flex flex-col gap-2">
                    <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
                      <span className="text-2xl font-semibold leading-none tabular-nums tracking-tight text-fg">{bigText}</span>
                      <span className={cn('text-sm', failedRunner ? 'font-medium text-danger-text' : 'text-fg-2')}>{stateText}</span>
                    </div>
                    {/* 分段进度条：绿成功 / 红失败 / 蓝执行中 / 灰等待（颜色之外上面还有数字，不只靠颜色） */}
                    {total > 0 ? (
                      <div
                        className="flex h-1.5 overflow-hidden rounded-full bg-surface-3"
                        role="img"
                        aria-label={`共 ${total} 个 runner：成功 ${counts?.succeeded ?? 0}，失败 ${counts?.failed ?? 0}，已结束 ${endedCount}`}
                      >
                        {failedSegments.concat(segments.filter((segment) => ['running', 'pending'].includes(segment.key))).map((segment) => (
                          <span
                            key={segment.key}
                            className={cn(
                              'h-full',
                              segment.key === 'succeeded' && 'bg-success',
                              segment.key === 'failed' && 'bg-danger',
                              segment.key === 'skipped' && 'bg-warn',
                              segment.key === 'canceled' && 'bg-fg-3',
                              segment.key === 'running' && 'animate-[live-pulse_1.6s_ease-in-out_infinite] bg-primary',
                              segment.key === 'pending' && 'bg-line-strong',
                            )}
                            style={{ width: `${(segment.count / total) * 100}%` }}
                          />
                        ))}
                      </div>
                    ) : null}
                    <p className="text-xs tabular-nums text-fg-3">
                      {failedSegments.map((segment) => `${segment.label} ${segment.count}`).join(' · ') || '尚无结果'}
                    </p>
                  </div>
                </div>
                <div className="flex shrink-0 flex-wrap items-center gap-2">
                  {running && activeRunner ? (
                    <Button
                      variant="primary"
                      size="sm"
                      icon={<Eye className="size-3.5" aria-hidden />}
                      onClick={() => selectNode(activeRunner.seq, true)}
                    >
                      看实时日志
                    </Button>
                  ) : null}
                  {terminal ? (
                    <Button
                      variant="primary"
                      size="sm"
                      data-testid="retry-task"
                      disabled={Boolean(blocked)}
                      title={blocked ?? '把参数带回提交页，修改后生成新 Task'}
                      onClick={confirmRetry}
                    >
                      修改并重新提交
                    </Button>
                  ) : null}
                </div>
              </div>

              {/* 结论行：哪个 runner 失败（可点跳到它的日志）/ 排队卡在哪 */}
              {failedRunner ? (
                <p className="flex flex-wrap items-center gap-2 border-l-[3px] border-danger py-0.5 pl-3 text-sm">
                  <button
                    type="button"
                    onClick={() => selectNode(failedRunner.seq, true)}
                    className="font-medium text-danger-text hover:underline"
                  >
                    {failedRunner.name} 失败
                  </button>
                  {failedRunner.error?.code ? <span className="font-mono text-xs text-fg-3">{failedRunner.error.code}</span> : null}
                  {failedRunner.exit_code != null ? <span className="text-xs text-fg-3">退出码 {failedRunner.exit_code}</span> : null}
                  {segments.find((segment) => segment.key === 'skipped') ? (
                    <span className="text-xs text-fg-3">
                      后续 {segments.find((segment) => segment.key === 'skipped')?.count} 个 runner 已跳过（前序失败，未执行）
                    </span>
                  ) : null}
                </p>
              ) : null}

              {/* attempt 切换：列表永远全量展示（重试是追加不是覆盖，§7.2）；历史 attempt 只读 */}
              {attempts.length > 1 ? (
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
                          'inline-flex h-8 items-center whitespace-nowrap rounded-sm border px-2.5 text-xs transition-colors duration-150',
                          'outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50',
                          active
                            ? 'border-primary/40 bg-primary-chip font-medium text-primary-text'
                            : 'border-line bg-surface text-fg-2 hover:border-line-strong hover:text-fg',
                        )}
                      >
                        第 {attempt.attempt_no} 次 · {attemptStatusMeta(attempt.status).label}
                        {attempt.trigger === 'retry' ? '（重试）' : ''}
                      </button>
                    )
                  })}
                  {!isLatestAttempt ? <span className="text-xs text-fg-3">历史 attempt（只读）</span> : null}
                </div>
              ) : null}

              {/* 步骤条：deploy → pre_check → tests → clean，点任一节点看详情 */}
              <div>
                <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
                  <h3 className="text-sm font-semibold text-fg">runner 管道时间线</h3>
                  <span className="text-xs text-fg-3">{runners.length} 个节点</span>
                </div>
                {runners.length === 0 ? (
                  <p className="text-xs text-fg-3">该 attempt 还没有 runner 执行记录</p>
                ) : (
                  <ol className="flex items-start overflow-x-auto pb-1" aria-label="runner 管道时间线">
                    {runners.map((runner, index) => (
                      <li key={runner.seq} className="flex shrink-0 items-start" data-chain-node>
                        <StepNode
                          name={runner.name}
                          status={runner.status}
                          meta={runnerMeta(runner)}
                          active={selectedRunner?.seq === runner.seq}
                          onClick={() => selectNode(runner.seq)}
                        />
                        {index === runners.length - 1 ? null : (
                          /* 连接线：游标之前（已走过）淡主色，之后浅灰；对齐节点圆点那一行 */
                          <span
                            data-testid="task-chain-arrow"
                            aria-hidden
                            className={cn(
                              'mt-3.5 h-px w-6 shrink-0',
                              cursorIndex === -1 || index < cursorIndex ? 'bg-primary/40' : 'bg-line-strong',
                            )}
                          />
                        )}
                      </li>
                    ))}
                  </ol>
                )}
              </div>

              {/* 低频元信息：默认折叠，每项只在页面里出现这一次 */}
              {detail ? (
                <details className="group -mb-1">
                  <summary className="flex h-8 cursor-pointer list-none items-center gap-1 text-xs text-fg-3 hover:text-fg-2 [&::-webkit-details-marker]:hidden">
                    <ChevronRight className="size-3.5 transition-transform group-open:rotate-90" aria-hidden />
                    更多信息
                  </summary>
                  <dl className="mt-2 grid gap-x-10 gap-y-1.5 text-xs sm:grid-cols-2 xl:grid-cols-3">
                    <KV label="开始时间">{formatDateTime(detail.started_at)}</KV>
                    <KV label="结束时间">{detail.finished_at ? formatDateTime(detail.finished_at) : '—'}</KV>
                    <KV label="模型">{detail.endpoint?.model_name ?? '—'}</KV>
                    {detail.secret_env && detail.secret_env.length > 0 ? (
                      <KV label="凭据引用">
                        <span className="flex flex-wrap gap-1">
                          {detail.secret_env.map((s) => (
                            <span key={s.name} className="font-mono text-xs text-fg-2">
                              {s.name} → {s.secret_ref}
                            </span>
                          ))}
                        </span>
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
                </details>
              ) : null}
            </CardBody>
          </Card>

          {/* 选中 runner 的详情（含日志）——失败的 / 正在跑的节点排在部署前面：排障时先看它 */}
          {selectedRunner ? (
            <RunnerDetailPanel
              task={detail}
              runner={selectedRunner}
              attemptNo={activeAttemptNo || 1}
              live={!terminal && isLatestAttempt}
              onSkip={setSkipTarget}
              skipBlocked={!isLatestAttempt ? '历史 attempt 只读' : blocked}
            />
          ) : null}

          {detail.deploy ? <DeploySection task={detail} version={version} /> : null}

          <Card data-testid="task-events-panel">
            <CardHeader title="执行事件" />
            <CardBody>
              <EventTimeline events={events} connection={connection} ended={terminal} runnerName={runnerNameOf} />
            </CardBody>
          </Card>
        </section>
      ) : null}

      <Dialog
        open={confirmOpen}
        onClose={() => setConfirmOpen(false)}
        title="取消这个 Task？"
        description="取消后不可逆；已部署的资源会先清理，Task 才会变成「已取消」。"
        footer={
          <>
            <Button onClick={() => setConfirmOpen(false)}>不取消</Button>
            <Button variant="danger" loading={cancelling} onClick={() => void cancel()}>
              确认取消
            </Button>
          </>
        }
      >
        <ul className="list-disc space-y-1 pl-5 text-xs text-fg-2">
          <li>还没开始的 runner 会标记为 SKIPPED</li>
          <li>正在跑的 runner 会被终止</li>
          {detail?.deploy ? <li>已部署的服务会被拆除（service-clean）</li> : null}
        </ul>
      </Dialog>

      {/* D-84 手动跳过：只动这一个 runner；skipped 是终态，要重跑走整 Task 重试 */}
      <Dialog
        open={skipTarget !== null}
        onClose={() => setSkipTarget(null)}
        title={skipTarget ? `跳过 #${skipTarget.seq} ${skipTarget.name}？` : ''}
        description="这一个 runner 会被标记为「已跳过」（正在跑的会被终止），后面的 runner 照常执行。"
        footer={
          <>
            <Button onClick={() => setSkipTarget(null)}>不跳过</Button>
            <Button variant="primary" loading={skipping} onClick={() => void skipRunner()}>
              确认跳过
            </Button>
          </>
        }
        data-testid="skip-runner-dialog"
      >
        <ul className="list-disc space-y-1 pl-5 text-xs text-fg-2">
          <li>跳过的 runner 不计入 Task 成败</li>
          <li>已跳过是终态；要重跑它，用整 Task 重试（新 attempt）</li>
          {skipTarget?.role === 'pre_check' ? (
            <li className="text-warn-text">这是就绪探测：跳过后测试 runner 会对尚未确认就绪的服务直接执行</li>
          ) : null}
        </ul>
      </Dialog>
    </>
  )
}
