import { useCallback, useEffect, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { ArrowLeft } from 'lucide-react'
import { api, writeBlockedReason } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, RunnerExecution } from '@/api/types'
import { connectionStateOf } from '@/components/app/EventTimeline'
import { TaskStatusBadge } from '@/components/app/StatusBadge'
import { TaskWorkspace, type WorkspaceView } from '@/components/app/TaskWorkspace'
import { Button } from '@/components/ui/button'
import { Card, CardBody, CardHeader } from '@/components/ui/card'
import { CopyButton } from '@/components/ui/copy-button'
import { Dialog } from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'
import { Banner, ErrorState } from '@/components/ui/states'
import { useToast } from '@/components/ui/toast'
import { useIdentity } from '@/hooks/useIdentity'
import { useAsync } from '@/hooks/useAsync'
import { useTaskEvents } from '@/hooks/useTaskEvents'
import { NotFoundPage } from '@/pages/NotFoundPage'
import { isTerminalTask } from '@/lib/status'
import { cn, formatDateTime, formatDuration, runDuration } from '@/lib/utils'

const VIEWS: WorkspaceView[] = ['result', 'logs', 'files', 'info']

function runnerDefaultView(runner: RunnerExecution | null): WorkspaceView {
  return runner && ['running', 'preparing', 'failed'].includes(runner.status) ? 'logs' : 'result'
}

/**
 * Task 只有一个执行事实：重新提交会生成新 Task，不在 UI 暴露 Attempt / 重试切换。
 * 结果工作区以 Runner 为唯一上下文；旧 tab/node 深链只作兼容迁移。
 */
export function TaskDetailPage() {
  const { taskId = '' } = useParams<{ taskId: string }>()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const [live, setLive] = useState(true)
  const { events, status, version, resyncToken, reconnect } = useTaskEvents(taskId, { live })
  const connection = connectionStateOf(status)
  const toast = useToast()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [cancelling, setCancelling] = useState(false)
  const [skipTarget, setSkipTarget] = useState<RunnerExecution | null>(null)
  const [skipping, setSkipping] = useState(false)
  const [actionError, setActionError] = useState<ApiErrorBody | null>(null)
  const { auth } = useIdentity()
  const blocked = writeBlockedReason(auth)
  const task = useAsync(() => api.getTask(taskId), [taskId, version, resyncToken])
  const detail = task.data

  const patchParams = useCallback((patch: Record<string, string | null>, replace = true) => {
    setSearchParams((previous) => {
      const next = new URLSearchParams(previous)
      for (const [key, value] of Object.entries(patch)) {
        if (value == null || value === '') next.delete(key)
        else next.set(key, value)
      }
      return next
    }, { replace })
  }, [setSearchParams])

  useEffect(() => {
    if (!task.data) return
    setLive(!isTerminalTask(task.data.status))
  }, [task.data])

  const runners = detail?.runners ?? []
  const legacySeq = /^runner:(\d+)$/.exec(searchParams.get('node') ?? '')?.[1]
  const requestedRunner = searchParams.get('runner') ?? legacySeq ?? null
  const requestedSeq = requestedRunner == null ? null : runners.find((runner) => runner.name === requestedRunner)?.seq
    ?? (/^\d+$/.test(requestedRunner) ? Number(requestedRunner) : null)
  const active = runners.find((runner) => runner.status === 'running' || runner.status === 'preparing') ?? null
  const failed = runners.find((runner) => runner.status === 'failed') ?? null
  const withResult = runners.find((runner) => runner.role === 'test' && runner.result_ref)
    ?? runners.find((runner) => runner.role === 'pre_check' && runner.result_ref)
    ?? runners.find((runner) => runner.role === 'test')
    ?? null
  const defaultSeq = active?.seq ?? failed?.seq ?? withResult?.seq ?? runners[0]?.seq ?? null
  const selectedSeq = runners.some((runner) => runner.seq === requestedSeq) ? requestedSeq : defaultSeq
  const selectedRunner = runners.find((runner) => runner.seq === selectedSeq) ?? null
  const legacyView = searchParams.get('tab') === 'detail' ? 'logs' : searchParams.get('tab') === 'result' ? 'result' : null
  const rawView = searchParams.get('view') ?? legacyView
  const requestedView = VIEWS.includes(rawView as WorkspaceView) ? rawView as WorkspaceView : null
  const view = requestedView ?? runnerDefaultView(selectedRunner)
  const terminal = detail ? isTerminalTask(detail.status) : false

  // 一次性清理旧深链与 Attempt 参数；API 内部字段不影响存储兼容。
  useEffect(() => {
    if (!detail) return
    const hasLegacy = searchParams.has('attempt') || searchParams.has('tab') || searchParams.has('node')
    const invalidRunner = searchParams.has('runner') && selectedSeq !== requestedSeq
    const invalidView = searchParams.has('view') && !requestedView
    if (!hasLegacy && !invalidRunner && !invalidView) return
    patchParams({
      attempt: null, tab: null, node: null,
      runner: legacySeq ? selectedRunner?.name ?? null : invalidRunner ? null : searchParams.get('runner'),
      view: hasLegacy && legacyView ? legacyView : invalidView ? null : searchParams.get('view'),
    })
  }, [detail, searchParams, selectedSeq, requestedSeq, requestedView, legacySeq, legacyView, patchParams])

  const selectRunner = (seq: number) => {
    const next = runners.find((runner) => runner.seq === seq) ?? null
    patchParams({ runner: seq === defaultSeq ? null : next?.name ?? String(seq), view: runnerDefaultView(next) === runnerDefaultView(selectedRunner) ? searchParams.get('view') : null })
  }
  const selectView = (next: WorkspaceView) => patchParams({ view: next === runnerDefaultView(selectedRunner) ? null : next })
  const resubmit = () => void navigate(`/submit?retry=${encodeURIComponent(taskId)}`)

  const cancel = async () => {
    setCancelling(true)
    setActionError(null)
    try {
      await api.cancelTask(taskId)
      setConfirmOpen(false)
      toast({ title: '已提交取消请求', description: '先终止当前 Runner，再执行清理，最后落 canceled', tone: 'warn' })
      task.reload()
    } catch (error) {
      setActionError(toApiError(error))
      setConfirmOpen(false)
    } finally {
      setCancelling(false)
    }
  }

  const skipRunner = async () => {
    if (!skipTarget) return
    setSkipping(true)
    setActionError(null)
    try {
      const result = await api.skipRunner(taskId, skipTarget.seq, { attempt: skipTarget.attempt_no })
      setSkipTarget(null)
      toast({ title: result.applied ? `已跳过 ${skipTarget.name}` : `${skipTarget.name} 已是跳过状态`, tone: 'ok' })
      task.reload()
    } catch (error) {
      setActionError(toApiError(error))
      setSkipTarget(null)
    } finally {
      setSkipping(false)
    }
  }

  /* 首次加载失败（没有任何数据可显示）才整块换成错误卡；刷新失败时保留页面，只加一条错误条 */
  if (task.error && !detail) {
    if (task.error.code === 'NOT_FOUND') return <NotFoundPage title="Task 不存在或已被清理" description="Task 可能已过保留期被清理，或 ID 不存在。" />
    return <Card><CardHeader title="加载 Task 失败" /><CardBody><ErrorState error={task.error} onRetry={task.reload} /><Link to="/"><Button icon={<ArrowLeft className="size-3.5" aria-hidden />}>返回概览</Button></Link></CardBody></Card>
  }
  /* 200 但响应体为空（`request<T>` 对空体返回 undefined）：以前这里只剩一个页头，没有错误也没有重试 */
  if (!detail && !task.loading) {
    return (
      <Card>
        <CardHeader title="没有取到 Task 内容" />
        <CardBody>
          <ErrorState error={{ code: 'RESULT_INVALID', message: '接口没有返回 Task 内容（响应体为空）', retryable: true }} onRetry={task.reload} />
          <Link to="/"><Button icon={<ArrowLeft className="size-3.5" aria-hidden />}>返回概览</Button></Link>
        </CardBody>
      </Card>
    )
  }

  const displayName = detail?.name?.trim() || taskId
  const unnamed = displayName === taskId
  const headerStatus = detail?.status === 'running' && detail.deploy?.phase === 'queued' ? 'queued' : detail?.status

  return (
    <>
      <div className="sticky top-0 z-20 -mx-7 -mt-7 flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-line-soft bg-background px-7 py-3 max-[768px]:-mx-4 max-[768px]:-mt-4 max-[768px]:px-4">
        <Link to="/" className="inline-flex h-8 shrink-0 items-center gap-1 text-xs text-fg-3 hover:text-fg"><ArrowLeft className="size-3.5" aria-hidden />概览</Link>
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-3">
          {/* h2：全页唯一的 h1 是面包屑的当前页名（这里是 Task 名，语义上更具体） */}
          <h2 className={cn('min-w-0 truncate font-semibold leading-tight tracking-[-0.02em] text-fg', unnamed ? 'font-mono text-lg' : 'text-lg')} data-testid="task-title">{displayName}</h2>
          {detail ? <TaskStatusBadge status={headerStatus ?? detail.status} /> : null}
          <span className="flex min-w-0 items-center gap-0.5"><span data-testid="task-id" className="truncate font-mono text-xs text-fg-3">{taskId}</span><CopyButton value={taskId} label="复制 Task ID" copiedLabel="已复制 Task ID" testId="copy-task-id" /></span>
        </div>
        {detail && !terminal ? <Button variant="dangerOutline" size="sm" data-testid="cancel-task" disabled={Boolean(blocked)} title={blocked ?? undefined} onClick={() => setConfirmOpen(true)}>取消 Task</Button> : null}
      </div>
      {detail ? <p className="-mt-3 text-xs text-fg-3">{detail.submitted_by} 提交于 {formatDateTime(detail.submitted_at)} · {terminal ? '耗时' : '已运行'} {formatDuration(runDuration(detail))}</p> : null}
      {!terminal && connection === 'reconnecting' ? <Banner tone="warn" title="连接断开，正在重连…" actions={<Button size="sm" variant="secondary" data-testid="reconnect-events" onClick={reconnect}>立即重试</Button>}>恢复后这条提示会自动消失。</Banner> : null}
      {actionError ? <ErrorState error={actionError} compact /> : null}
      {/* 刷新失败：页面与事件流继续可用，只提示这次没拉到最新（`useAsync` 出错保留旧数据） */}
      {task.error && detail ? <ErrorState error={task.error} onRetry={task.reload} compact /> : null}
      {task.loading && !detail ? <Card><CardBody className="flex flex-col gap-3"><Skeleton className="h-3 w-1/3" /><Skeleton className="h-3 w-2/3" /><Skeleton className="h-3 w-1/2" /></CardBody></Card> : null}
      {detail ? (
        <TaskWorkspace
          task={detail} selectedSeq={selectedSeq} view={view}
          onSelectRunner={selectRunner} onSelectView={selectView}
          onResubmit={resubmit} resubmitBlocked={blocked}
          onSkip={setSkipTarget} skipBlocked={blocked}
          events={events} eventConnection={connection} version={version}
        />
      ) : null}

      <Dialog open={confirmOpen} onClose={() => setConfirmOpen(false)} title="取消这个 Task？" description="取消后不可逆；已部署的资源会先清理，Task 才会变成「已取消」。" footer={<><Button onClick={() => setConfirmOpen(false)}>不取消</Button><Button variant="danger" loading={cancelling} onClick={() => void cancel()}>确认取消</Button></>}>
        <ul className="list-disc pl-5 text-xs text-fg-2"><li>还没开始的 Runner 会标记为 SKIPPED</li><li>正在运行的 Runner 会被终止</li>{detail?.deploy ? <li>已部署的服务会被拆除</li> : null}</ul>
      </Dialog>
      <Dialog open={skipTarget !== null} onClose={() => setSkipTarget(null)} title={skipTarget ? `跳过 ${skipTarget.name}？` : ''} description="当前 Runner 会标记为「已跳过」，后面的 Runner 照常执行。" footer={<><Button onClick={() => setSkipTarget(null)}>不跳过</Button><Button variant="primary" loading={skipping} onClick={() => void skipRunner()}>确认跳过</Button></>} data-testid="skip-runner-dialog">
        <p className="text-xs text-fg-2">需要重跑时，请修改配置并提交一个新 Task；当前 Task 的记录保持不变。</p>
      </Dialog>
    </>
  )
}
