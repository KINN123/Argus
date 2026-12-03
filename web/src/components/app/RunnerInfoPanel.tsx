import { api } from '@/api'
import type { RunnerExecution, TaskDetail } from '@/api/types'
import { InputSnapshot } from '@/components/app/InputSnapshot'
import { DeployStateBadge } from '@/components/app/StatusBadge'
import { KV } from '@/components/ui/input'
import { ErrorState, LoadingBlock } from '@/components/ui/states'
import { Table, TBody, TD, TH, THead, TR, TableWrap } from '@/components/ui/table'
import { useAsync } from '@/hooks/useAsync'
import { formatDuration } from '@/lib/utils'

export function RunnerInfoPanel({ task, runner }: { task: TaskDetail; runner: RunnerExecution }) {
  const deploy = useAsync(() => runner.role === 'deploy' ? api.getTaskDeploy(task.id) : Promise.resolve(null), [task.id, runner.role])
  return (
    <div className="flex flex-col gap-5" data-testid="runner-info">
      <dl className="grid gap-x-8 gap-y-3 sm:grid-cols-2 xl:grid-cols-3">
        <KV label="Runner">{runner.runner_name}@{runner.runner_version}</KV>
        <KV label="角色">{runner.role}</KV>
        <KV label="执行环境">{runner.profile || '默认环境'}</KV>
        <KV label="失败策略">{runner.on_failure}</KV>
        <KV label="超时">{formatDuration(runner.timeout_seconds)}</KV>
        <KV label="退出码">{runner.exit_code ?? '—'}</KV>
        <KV label="镜像"><span className="break-all font-mono text-xs">{runner.image_ref}</span></KV>
        <KV label="镜像 digest"><span className="break-all font-mono text-xs">{runner.image_digest ?? 'unknown'}</span></KV>
        {runner.status_reason ? <KV label="状态原因">{runner.status_reason}</KV> : null}
      </dl>
      {runner.input_file ? (
        <section>
          <h3 className="mb-2 text-sm font-medium">输入原文</h3>
          <InputSnapshot taskId={task.id} path={runner.input_file} attemptNo={1} seq={runner.seq} testIdPrefix="runner-detail" />
        </section>
      ) : null}
      {runner.exports_ref ? <p className="font-mono text-xs text-fg-3">exports：{runner.exports_ref}</p> : null}
      {runner.role === 'deploy' ? (
        <section className="flex flex-col gap-3">
          <div className="flex items-center gap-3">
            <h3 className="text-sm font-medium">部署与 Pods</h3>
            <DeployStateBadge state={task.deploy?.phase} />
          </div>
          {task.deploy?.release_name ? <p className="font-mono text-xs text-fg-3">release：{task.deploy.release_name}</p> : null}
          {task.endpoint?.url ? <p className="break-all font-mono text-xs text-fg-3">Endpoint：{task.endpoint.url}</p> : null}
          {deploy.error ? <ErrorState error={deploy.error} onRetry={deploy.reload} compact /> : null}
          {deploy.loading && !deploy.data ? <LoadingBlock label="加载部署快照…" /> : null}
          <div data-testid="deploy-pods">
            {(deploy.data?.pods.length ?? 0) === 0 ? <p className="text-xs text-fg-3">暂无 Pod</p> : (
              <TableWrap>
                <Table>
                  <THead><TR className="hover:bg-transparent"><TH>Pod</TH><TH>角色</TH><TH>状态</TH><TH>重启</TH><TH>节点</TH></TR></THead>
                  <TBody>{deploy.data?.pods.map((pod) => (
                    <TR key={pod.name}>
                      <TD className="break-all font-mono text-xs">{pod.name}</TD><TD>{pod.role ?? '—'}</TD>
                      <TD>{pod.ready ? '已就绪' : '未就绪'}</TD>
                      <TD><span data-tone={(pod.restarts ?? 0) > 0 ? 'warn' : undefined}>{pod.restarts ?? 0}{(pod.restarts ?? 0) > 0 ? ' 次' : ''}</span></TD>
                      <TD>{pod.node ?? '—'}</TD>
                    </TR>
                  ))}</TBody>
                </Table>
              </TableWrap>
            )}
          </div>
        </section>
      ) : null}
    </div>
  )
}
