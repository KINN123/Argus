import { useMemo, useState } from 'react'
import { Download } from 'lucide-react'
import { api } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, RunnerExecution, TaskDetail, TaskEvent } from '@/api/types'
import { EventTimeline, type ConnectionState } from '@/components/app/EventTimeline'
import { RunnerFilesPanel, uniqueRunnerArtifacts } from '@/components/app/RunnerFilesPanel'
import { RunnerInfoPanel } from '@/components/app/RunnerInfoPanel'
import { RunnerLogPanel } from '@/components/app/RunnerLogPanel'
import { RunnerResultPanel } from '@/components/app/RunnerResultPanel'
import { RunnerStatusBadge } from '@/components/app/StatusBadge'
import { Button } from '@/components/ui/button'
import { Card, CardBody } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { EmptyState, ErrorState, LoadingBlock } from '@/components/ui/states'
import { Tabs, tabPanelProps } from '@/components/ui/tabs'
import { useAsync } from '@/hooks/useAsync'
import { isTerminalTask } from '@/lib/status'
import { errorCopy } from '@/lib/error-copy'
import { cn, formatDuration } from '@/lib/utils'

export type WorkspaceView = 'result' | 'logs' | 'files' | 'info'

const ROLE_LABEL: Record<RunnerExecution['role'], string> = { test: '测试', pre_check: '检查', deploy: '系统步骤', clean: '系统步骤' }

function runnerDuration(runner: RunnerExecution): string {
  if (!runner.started_at) return '—'
  const start = new Date(runner.started_at).getTime()
  const end = runner.finished_at ? new Date(runner.finished_at).getTime() : Date.now()
  return formatDuration(Math.max(0, Math.round((end - start) / 1000)))
}

function summaryOf(task: TaskDetail, failed: RunnerExecution | null, active: RunnerExecution | null) {
  const counts = task.runner_counts
  if (!isTerminalTask(task.status)) {
    return {
      tone: 'info' as const,
      title: active ? `正在执行 ${active.name}` : 'Task 等待调度',
      description: active ? '已自动定位活动 Runner，并跟随它的最新日志。' : '执行项开始后会自动跟随日志。',
    }
  }
  if (task.status === 'succeeded') {
    const resultCount = task.runners.filter((runner) => runner.result_ref).length
    return { tone: 'ok' as const, title: `${counts?.total ?? task.runners.length} 项执行完成`, description: resultCount > 0 ? `${resultCount} 个执行项生成了结构化结果，已为你打开主结果。` : '所有执行项均已完成。' }
  }
  if (task.status === 'canceled') return { tone: 'muted' as const, title: 'Task 已取消，结果不完整', description: '已生成的结果和日志仍然保留，可修改配置后提交新 Task。' }
  const failure = task.error ?? failed?.error ?? null
  const copy = errorCopy(failure?.code ?? 'RUNNER_NONZERO_EXIT', { detail: (failure?.detail as Record<string, unknown> | undefined) ?? null })
  return {
    tone: 'err' as const,
    title: failed ? `${failed.role === 'pre_check' ? '就绪探测 precheck' : failed.role === 'deploy' ? '服务部署' : failed.role === 'test' ? `测试 Runner「${failed.name}」` : failed.name}失败` : copy.stage,
    description: [copy.explain, counts?.skipped ? `后续 ${counts.skipped} 个执行项未运行` : null, copy.next, '修改配置后提交新 Task，原 Task 保留。'].filter(Boolean).join('；'),
  }
}

export function TaskWorkspace({
  task,
  selectedSeq,
  view,
  onSelectRunner,
  onSelectView,
  onResubmit,
  resubmitBlocked,
  onSkip,
  skipBlocked,
  events,
  eventConnection,
  version,
}: {
  task: TaskDetail
  selectedSeq: number | null
  view: WorkspaceView
  onSelectRunner: (seq: number) => void
  onSelectView: (view: WorkspaceView) => void
  onResubmit: () => void
  resubmitBlocked: string | null
  onSkip: (runner: RunnerExecution) => void
  skipBlocked: string | null
  events: TaskEvent[]
  eventConnection: ConnectionState
  version: number
}) {
  const [query, setQuery] = useState('')
  const [downloadError, setDownloadError] = useState<ApiErrorBody | null>(null)
  const [downloadNotice, setDownloadNotice] = useState<string | null>(null)
  const runner = task.runners.find((item) => item.seq === selectedSeq) ?? null
  const failed = task.runners.find((item) => item.status === 'failed') ?? null
  const active = task.runners.find((item) => item.status === 'running' || item.status === 'preparing') ?? null
  const summary = summaryOf(task, failed, active)
  const artifacts = useAsync(
    () => runner ? api.listRunnerArtifacts(task.id, runner.seq) : Promise.resolve({ items: [] }),
    [task.id, runner?.seq, version],
  )
  const files = useMemo(() => uniqueRunnerArtifacts(artifacts.data?.items ?? [], runner?.seq ?? 0), [artifacts.data, runner?.seq])
  const terminal = isTerminalTask(task.status)

  const downloadBundle = async () => {
    setDownloadError(null)
    setDownloadNotice(null)
    try {
      const blob = await api.downloadBundle(task.id)
      const href = URL.createObjectURL(blob)
      const anchor = document.createElement('a')
      anchor.href = href
      anchor.download = `${task.id}.zip`
      anchor.click()
      URL.revokeObjectURL(href)
      setDownloadNotice(`${task.id}.zip 已开始下载`)
    } catch (error) {
      setDownloadError(toApiError(error))
    }
  }

  const groups = [
    { label: '测试与检查', items: task.runners.filter((item) => item.role === 'test' || item.role === 'pre_check') },
    { label: '系统步骤', items: task.runners.filter((item) => item.role === 'deploy' || item.role === 'clean') },
  ]
  const canSkip = runner && !terminal && runner.role !== 'clean' && !['succeeded', 'failed', 'skipped', 'canceled'].includes(runner.status)

  return (
    <>
      <Card data-testid="task-result-verdict" className={cn('border-l-[3px]', summary.tone === 'err' ? 'border-l-danger' : summary.tone === 'ok' ? 'border-l-success' : summary.tone === 'info' ? 'border-l-primary' : 'border-l-fg-3')}>
        <CardBody className="flex flex-wrap items-center gap-4">
          <div className="min-w-0 flex-1 basis-80">
            <h2 className="text-base font-semibold">{summary.title}</h2>
            <p className="mt-1 text-xs text-fg-2">{summary.description}</p>
            <p className="mt-2 text-xs text-fg-3">
              已结束 {(task.runner_counts?.succeeded ?? 0) + (task.runner_counts?.failed ?? 0) + (task.runner_counts?.skipped ?? 0) + (task.runner_counts?.canceled ?? 0)} / {task.runner_counts?.total ?? task.runners.length}
              {' · '}成功 {task.runner_counts?.succeeded ?? 0}
              {(task.runner_counts?.failed ?? 0) > 0 ? ` · 失败 ${task.runner_counts?.failed}` : ''}
              {(task.runner_counts?.skipped ?? 0) > 0 ? ` · 跳过 ${task.runner_counts?.skipped}` : ''}
              {(task.runner_counts?.canceled ?? 0) > 0 ? ` · 取消 ${task.runner_counts?.canceled}` : ''}
            </p>
            {(task.error ?? failed?.error) ? (
              <details className="mt-2">
                <summary className="cursor-pointer text-xs text-fg-3">原始诊断信息</summary>
                <p className="mt-1 break-all font-mono text-xs text-fg-3">{(task.error ?? failed?.error)?.code} · {(task.error ?? failed?.error)?.message}</p>
              </details>
            ) : null}
          </div>
          <div className="flex flex-wrap gap-2">
            <Button variant="secondary" data-testid="download-bundle" icon={<Download className="size-3.5" aria-hidden />} onClick={() => void downloadBundle()}>打包下载</Button>
            {terminal ? <Button variant="secondary" data-testid="retry-task" disabled={Boolean(resubmitBlocked)} title={resubmitBlocked ?? '回填参数，修改后生成新 Task'} onClick={onResubmit}>修改并重新提交</Button> : null}
          </div>
        </CardBody>
      </Card>
      {downloadError ? <ErrorState error={downloadError} compact /> : null}
      {downloadNotice ? <p role="status" className="text-xs text-fg-3">{downloadNotice}</p> : null}

      <section className="grid min-w-0 overflow-hidden rounded-lg border border-line bg-surface shadow-xs lg:grid-cols-[240px_minmax(0,1fr)]" data-testid="task-result-panel">
        <aside className="min-w-0 border-b border-line-soft bg-surface-2/40 p-3 lg:border-b-0 lg:border-r">
          <div className="flex items-center justify-between px-2 pb-3"><h2 className="text-sm font-semibold">执行项</h2><span className="text-xs text-fg-3">{task.runners.length} 项</span></div>
          <Input aria-label="筛选执行项" value={query} onChange={(event) => setQuery(event.target.value)} placeholder="筛选名称或状态" className="mb-3 bg-surface" />
          <div className="flex gap-2 overflow-x-auto lg:flex-col lg:gap-4 lg:overflow-visible">
            {groups.map((group) => {
              const visible = group.items.filter((item) => `${item.name} ${item.status}`.toLowerCase().includes(query.trim().toLowerCase()))
              if (visible.length === 0) return null
              return (
                <div key={group.label} className="flex gap-2 lg:flex-col lg:gap-1">
                  <h3 className="hidden px-2 pb-1 text-xs font-medium text-fg-3 lg:block">{group.label}</h3>
                  {visible.map((item) => (
                    <button
                      key={item.seq} type="button" data-chain-node data-testid={`runner-nav-${item.seq}`}
                      aria-current={item.seq === selectedSeq ? 'true' : undefined}
                      onClick={() => onSelectRunner(item.seq)}
                      className={cn(
                        'w-52 shrink-0 rounded-md border-l-2 px-3 py-2.5 text-left transition-colors lg:w-full',
                        item.seq === selectedSeq ? 'border-primary bg-primary-weak' : 'border-transparent hover:bg-surface-2',
                      )}
                    >
                      <span className="flex items-center gap-2"><RunnerStatusBadge status={item.status} /><span className="truncate text-xs font-medium">{item.name}</span></span>
                      <span className="mt-1 block truncate pl-1 text-2xs text-fg-3">{ROLE_LABEL[item.role]} · {runnerDuration(item)}{item.result_ref ? ' · 有结果' : ''}</span>
                    </button>
                  ))}
                </div>
              )
            })}
          </div>
        </aside>

        <div className="min-w-0">
          {runner ? (
            <>
              <div className="px-5 pt-4">
                <div className="flex flex-wrap items-center gap-2">
                  <RunnerStatusBadge status={runner.status} />
                  <h2 className="text-base font-semibold">{runner.name}</h2>
                  {canSkip ? <Button size="sm" variant="ghost" data-testid="skip-runner" disabled={Boolean(skipBlocked)} title={skipBlocked ?? '跳过当前 Runner'} onClick={() => onSkip(runner)}>跳过</Button> : null}
                </div>
                <p className="mt-1 text-xs text-fg-3">{ROLE_LABEL[runner.role]} · <span className="font-mono">{runner.runner_name}@{runner.runner_version}</span> · {runnerDuration(runner)}</p>
              </div>
              <Tabs<WorkspaceView>
                ariaLabel="当前执行项工作视图" idBase="runner-workspace" value={view} onChange={onSelectView}
                items={[
                  { value: 'result', label: '结果' }, { value: 'logs', label: '日志' },
                  { value: 'files', label: '文件', count: files.length }, { value: 'info', label: '执行信息' },
                ]}
                className="mt-3 gap-3 px-3"
              />
              <section {...tabPanelProps('runner-workspace', view)} className="min-w-0 p-5" data-testid="runner-workspace-panel">
                {artifacts.error ? <ErrorState error={artifacts.error} onRetry={artifacts.reload} compact /> : null}
                {artifacts.loading && !artifacts.data && view !== 'logs' && view !== 'info' ? <LoadingBlock label="加载当前 Runner…" /> : null}
                {(!artifacts.loading || artifacts.data) && view === 'result' ? <RunnerResultPanel taskId={task.id} runner={runner} artifacts={artifacts.data?.items ?? []} /> : null}
                {view === 'logs' ? <RunnerLogPanel task={task} runner={runner} live={!terminal} /> : null}
                {(!artifacts.loading || artifacts.data) && view === 'files' ? <RunnerFilesPanel taskId={task.id} runner={runner} artifacts={artifacts.data?.items ?? []} /> : null}
                {view === 'info' ? <RunnerInfoPanel task={task} runner={runner} /> : null}
              </section>
            </>
          ) : <EmptyState title="没有可显示的执行项" />}
        </div>
      </section>

      <details className="rounded-lg border border-line bg-surface px-5 py-4" data-testid="task-events-panel">
        <summary className="cursor-pointer text-sm font-medium">执行事件 <span className="ml-1 text-xs font-normal text-fg-3">{events.length} 条</span></summary>
        <div className="mt-4"><EventTimeline events={events} connection={eventConnection} ended={terminal} runnerName={(seq) => task.runners.find((item) => item.seq === seq)?.name} /></div>
      </details>
    </>
  )
}
