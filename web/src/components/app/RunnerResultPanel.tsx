import { useEffect, useMemo, useState } from 'react'
import { Download, ExternalLink } from 'lucide-react'
import { Link } from 'react-router-dom'
import { api } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, Artifact, RunnerExecution } from '@/api/types'
import { parseCsv } from '@/components/app/ArtifactViewer'
import { MetricsTable } from '@/components/app/MetricsTable'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Segmented } from '@/components/ui/segmented'
import { EmptyState, ErrorState, LoadingBlock } from '@/components/ui/states'
import { fileViewerUrl } from '@/lib/file-viewer'
import { formatBytes, saveBlob } from '@/lib/download'
import { stripErrorCodePrefix } from '@/lib/error-format'

/** D-74 的三种通用结果形态；平台只按扩展名分发，不按 Runner 名定制。 */
type ResultFormat = 'html' | 'csv' | 'json'
type ResultArtifacts = Partial<Record<ResultFormat, Artifact>>

export function resultArtifactsOf(items: Artifact[]): ResultArtifacts {
  const found: ResultArtifacts = {}
  for (const item of items) {
    const match = /(?:^|\/)result\.(html|csv|json)$/i.exec(item.path)
    const format = match?.[1]?.toLowerCase() as ResultFormat | undefined
    if (format && !found[format]) found[format] = item
  }
  return found
}

function useAsyncResult<T>(fn: () => Promise<T>, deps: React.DependencyList) {
  const [data, setData] = useState<T | null>(null)
  const [error, setError] = useState<ApiErrorBody | null>(null)
  const [loading, setLoading] = useState(true)
  useEffect(() => {
    let alive = true
    setLoading(true)
    setError(null)
    fn().then(
      (value) => { if (alive) setData(value) },
      (reason: unknown) => { if (alive) setError(toApiError(reason)) },
    ).finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps)
  return { data, error, loading }
}

function JsonResult({ taskId, seq }: { taskId: string; seq: number }) {
  const result = useAsyncResult(() => api.getRunnerResult(taskId, seq), [taskId, seq])
  const [query, setQuery] = useState('')
  const filtered = useMemo(() => {
    if (!result.data) return null
    const needle = query.trim().toLowerCase()
    if (!needle) return result.data
    return {
      ...result.data,
      metrics: result.data.metrics.filter((metric) =>
        `${metric.name} ${metric.statistic} ${JSON.stringify(metric.labels ?? {})}`.toLowerCase().includes(needle),
      ),
    }
  }, [result.data, query])

  if (result.loading && !result.data) return <LoadingBlock label="读取 JSON 结果…" />
  if (result.error) return <ErrorState error={result.error} compact />
  if (!filtered) return null
  return (
    <div className="flex flex-col gap-3">
      {result.data?.error ? (
        <p className="border-l-[3px] border-danger pl-3 text-xs text-danger-text">
          {result.data.error.code} · {result.data.error.message}
        </p>
      ) : null}
      <Input
        aria-label="搜索指标"
        value={query}
        onChange={(event) => setQuery(event.target.value)}
        placeholder="搜索指标名、统计口径或 labels…"
        className="max-w-lg"
      />
      {filtered.metrics.length > 0 ? (
        <>
          <div className="max-h-[36rem] overflow-auto">
            <MetricsTable result={filtered} />
          </div>
          <p className="text-xs text-fg-3">
            显示 {filtered.metrics.length} / {result.data?.metrics.length ?? 0} 条指标；平台不聚合、不判定达标。
          </p>
        </>
      ) : (
        <EmptyState title={query ? '没有匹配的指标' : '该 Runner 没有上报指标'} />
      )}
      {result.data?.notes ? (
        <details className="group">
          <summary className="cursor-pointer text-xs text-fg-3 hover:text-fg">Runner 备注</summary>
          <pre className="mt-2 max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-md bg-surface-2 p-3 font-mono text-xs text-fg-2">
            {result.data.notes}
          </pre>
        </details>
      ) : null}
    </div>
  )
}

function TextResult({ taskId, artifact, format }: { taskId: string; artifact: Artifact; format: 'html' | 'csv' }) {
  const loaded = useAsyncResult(async () => (await api.downloadFile(taskId, artifact.path)).text(), [taskId, artifact.path])
  if (loaded.loading && loaded.data == null) return <LoadingBlock label={`读取 ${format.toUpperCase()} 结果…`} />
  if (loaded.error) return <ErrorState error={loaded.error} compact />
  if (loaded.data == null) return null

  if (format === 'html') {
    return (
      <iframe
        data-testid="result-html-frame"
        sandbox=""
        srcDoc={loaded.data}
        title={artifact.path}
        className="h-[42rem] w-full rounded-md border border-line bg-white"
      />
    )
  }
  const parsed = parseCsv(loaded.data, 100)
  return (
    <div className="flex flex-col gap-2">
      <div className="max-h-[36rem] overflow-auto rounded-md border border-line-soft">
        <table className="w-full border-collapse text-left text-xs">
          <thead className="sticky top-0 bg-surface-2">
            <tr>
              <th className="w-10 px-3 py-2 font-medium text-fg-3">#</th>
              {parsed.headers.map((header, index) => (
                <th key={`${header}-${index}`} className="whitespace-nowrap px-3 py-2 font-medium text-fg-2">{header || '—'}</th>
              ))}
            </tr>
          </thead>
          <tbody>
            {parsed.rows.map((row, rowIndex) => (
              <tr key={rowIndex} className="border-t border-line-soft">
                <td className="px-3 py-2 tabular-nums text-fg-3">{rowIndex + 1}</td>
                {parsed.headers.map((_, colIndex) => {
                  const value = row[colIndex] ?? ''
                  return (
                    <td key={colIndex} className="max-w-72 px-3 py-2 text-fg-2">
                      {/* 单行不折行：数字 / 时间戳按字符折断会把整行撑高（#210） */}
                      <span className="block max-w-72 truncate" title={value || undefined}>
                        {value}
                      </span>
                    </td>
                  )
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p data-testid="result-csv-summary" className="text-xs text-fg-3">
        共 {parsed.headers.length} 列 × {parsed.rows.length} 行
        {parsed.headers.length > 8 ? ' · 表格可横向滚动查看右侧列' : ''}
      </p>
      <p className="text-xs text-fg-3">通用 CSV 预览最多渲染前 100 行；完整数据请下载。</p>
    </div>
  )
}

export function RunnerResultPanel({
  taskId,
  runner,
  artifacts,
}: {
  taskId: string
  runner: RunnerExecution
  artifacts: Artifact[]
}) {
  const found = useMemo(() => resultArtifactsOf(artifacts), [artifacts])
  const available = (['html', 'csv', 'json'] as const).filter((format) => found[format])
  const [format, setFormat] = useState<ResultFormat>('html')
  const [downloading, setDownloading] = useState(false)

  useEffect(() => {
    setFormat(found.html ? 'html' : found.csv ? 'csv' : 'json')
  }, [runner.seq, found.html?.path, found.csv?.path, found.json?.path])

  if (runner.status === 'skipped') {
    return <EmptyState title="该执行项未运行" description="前序失败、取消或手动跳过时，没有结果是正常状态。" />
  }
  if (runner.status === 'canceled') return <EmptyState title="执行被终止" description="已生成的文件仍可在「文件」中查看。" />
  if (available.length === 0) {
    const system = runner.role === 'deploy' || runner.role === 'clean'
    return (
      <EmptyState
        title={system ? '系统步骤没有测试结果' : runner.status === 'running' ? '结果尚未生成' : '没有结果文件'}
        description={system ? '部署与清理信息见「日志」和「执行信息」。' : '已产出的其它文件仍可在「文件」中查看。'}
      />
    )
  }

  const active = found[format] ? format : available[0]!
  const artifact = found[active]!
  const download = async () => {
    setDownloading(true)
    try {
      saveBlob(await api.downloadFile(taskId, artifact.path), `${runner.name}-result.${active}`)
    } finally {
      setDownloading(false)
    }
  }

  return (
    <div data-testid="task-result-render" className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-3">
        <Segmented
          ariaLabel="结果格式"
          testId="result-format"
          value={active}
          onChange={setFormat}
          options={available.map((value) => ({ value, label: value.toUpperCase() }))}
        />
        <span className="font-mono text-xs text-fg-3">result.{active} · {formatBytes(artifact.size_bytes)}</span>
        <div className="ml-auto flex gap-2">
          <Link to={fileViewerUrl(taskId, { path: artifact.path, seq: runner.seq }, window.location.search)}>
            <Button size="sm" variant="secondary" icon={<ExternalLink className="size-3.5" aria-hidden />}>打开文件</Button>
          </Link>
          <Button size="sm" variant="secondary" loading={downloading} icon={<Download className="size-3.5" aria-hidden />} onClick={() => void download()}>
            下载
          </Button>
        </div>
      </div>
      {active === 'json' ? <JsonResult taskId={taskId} seq={runner.seq} /> : <TextResult taskId={taskId} artifact={artifact} format={active} />}
      {runner.error ? (
        <p className="border-l-[3px] border-danger pl-3 text-xs text-danger-text">
          {runner.error.code} · {stripErrorCodePrefix(runner.error.code, runner.error.message)}
        </p>
      ) : null}
    </div>
  )
}
