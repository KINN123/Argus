import { useMemo, useState } from 'react'
import { api } from '@/api'
import type { DeployPod, RunnerExecution, TaskDetail } from '@/api/types'
import { DeployLogsPanel } from '@/components/app/DeployLogsPanel'
import { LogViewer, isLogNotReady } from '@/components/app/LogViewer'
import { Segmented } from '@/components/ui/segmented'
import { useLogTail } from '@/hooks/useLogTail'
import { useAsync } from '@/hooks/useAsync'
import { podPendingEvents, podPendingLines } from '@/lib/runner-pod'
import { fileViewerUrl } from '@/lib/file-viewer'

export function RunnerLogPanel({ task, runner, live }: { task: TaskDetail; runner: RunnerExecution; live: boolean }) {
  const [source, setSource] = useState<'runner' | 'pods'>('runner')
  const isDeploy = runner.role === 'deploy'
  const runnerLive = live && (runner.status === 'running' || runner.status === 'preparing')
  const logs = useLogTail({
    streamKey: `${task.id}:${runner.seq}`,
    live: runnerLive && (!isDeploy || source === 'runner'),
    load: (offset) => api.getRunnerLogs(task.id, runner.seq, { offset }),
  })
  const notReady = isLogNotReady(logs.error)
  const pod = useAsync(
    () => notReady ? api.getRunnerPod(task.id, runner.seq) : Promise.resolve(null),
    [task.id, runner.seq, notReady],
  )
  const pendingInfo = useMemo(() => podPendingLines(pod.data), [pod.data])
  const deploy = useAsync(
    () => isDeploy && source === 'pods' ? api.getTaskDeploy(task.id) : Promise.resolve(null),
    [task.id, runner.seq, source, isDeploy],
  )
  const logPath = runner.log_ref ?? ''

  return (
    <div className="flex flex-col gap-3">
      {isDeploy ? (
        <Segmented
          ariaLabel="部署日志来源"
          testId="deploy-log-source"
          value={source}
          onChange={setSource}
          options={[{ value: 'runner', label: 'Runner 日志' }, { value: 'pods', label: '服务 Pod 日志' }]}
        />
      ) : null}
      {!isDeploy || source === 'runner' ? (
        <LogViewer
          text={logs.text}
          loading={logs.loading}
          error={logs.error}
          coverage={logs.coverage}
          live={runnerLive}
          ended={!runnerLive}
          lastUpdatedAt={logs.lastUpdatedAt}
          appended={logs.appended}
          truncated={logs.truncated}
          onRetry={logs.reload}
          source={{ label: 'stdout.log', href: logPath ? fileViewerUrl(task.id, { path: logPath, seq: runner.seq }, window.location.search) : undefined, testId: 'runner-log-link' }}
          expandTitle={`${runner.name} · 日志`}
          pending={notReady ? { ...(pendingInfo ?? { title: '等待 Pod 就绪，暂无日志' }), events: podPendingEvents(pod.data) } : null}
          testIdPrefix="runner-log"
        />
      ) : deploy.error ? (
        <p role="alert" className="text-xs text-danger-text">{deploy.error.code}：{deploy.error.message}</p>
      ) : (
        <DeployLogsPanel
          taskId={task.id}
          deployState={task.deploy?.phase ?? null}
          pods={(deploy.data?.pods ?? []) as DeployPod[]}
          live={live}
        />
      )}
    </div>
  )
}
