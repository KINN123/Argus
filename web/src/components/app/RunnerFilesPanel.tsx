import { useMemo, useState } from 'react'
import { ChevronRight, Download } from 'lucide-react'
import { Link } from 'react-router-dom'
import { api } from '@/api'
import type { Artifact, RunnerExecution } from '@/api/types'
import { artifactViewKindOf } from '@/components/app/ArtifactViewer'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { EmptyState } from '@/components/ui/states'
import { Table, TableEmpty, TBody, TD, TH, THead, TR, TableWrap } from '@/components/ui/table'
import { fileViewerUrl } from '@/lib/file-viewer'
import { formatBytes, saveBlob } from '@/lib/download'

const PAGE_SIZE = 50
const KIND_LABEL: Record<Artifact['kind'], string> = {
  result: '结果', log: '日志', raw: '原始数据', export: 'exports', report: '报告', other: '其它',
}

/** Runner 目录下的路径去掉存储实现前缀；Attempt 不再暴露在用户文件结构里。 */
export function runnerRelativePath(path: string, seq: number): string {
  const normalized = path.replace(/\\/g, '/').replace(/^\.?\//, '')
  return normalized
    .replace(new RegExp(`^attempts/\\d+/runners/${seq}/`), '')
    .replace(/^runners\/[^/]+\//, '')
}

export function uniqueRunnerArtifacts(items: Artifact[], seq: number): Artifact[] {
  const byPath = new Map<string, Artifact>()
  for (const item of items) {
    if (item.runner_seq != null && item.runner_seq !== seq) continue
    if (!byPath.has(item.path)) byPath.set(item.path, item)
  }
  return [...byPath.values()].sort((a, b) => runnerRelativePath(a.path, seq).localeCompare(runnerRelativePath(b.path, seq)))
}

export function RunnerFilesPanel({ taskId, runner, artifacts }: { taskId: string; runner: RunnerExecution; artifacts: Artifact[] }) {
  const [query, setQuery] = useState('')
  const [kind, setKind] = useState('all')
  const [page, setPage] = useState(1)
  const [downloading, setDownloading] = useState<string | null>(null)
  const files = useMemo(() => uniqueRunnerArtifacts(artifacts, runner.seq), [artifacts, runner.seq])
  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase()
    return files.filter((item) =>
      (kind === 'all' || item.kind === kind) && runnerRelativePath(item.path, runner.seq).toLowerCase().includes(needle),
    )
  }, [files, kind, query, runner.seq])
  const pages = Math.max(1, Math.ceil(filtered.length / PAGE_SIZE))
  const currentPage = Math.min(page, pages)
  const visible = filtered.slice((currentPage - 1) * PAGE_SIZE, currentPage * PAGE_SIZE)

  const download = async (item: Artifact) => {
    setDownloading(item.path)
    try {
      saveBlob(await api.downloadFile(taskId, item.path), item.path.split('/').pop() ?? 'artifact')
    } finally {
      setDownloading(null)
    }
  }

  return (
    <div data-testid="runner-files" className="flex flex-col gap-3">
      <div className="flex flex-wrap gap-2">
        <Input
          aria-label="搜索当前 Runner 文件"
          value={query}
          onChange={(event) => { setQuery(event.target.value); setPage(1) }}
          placeholder={`在当前 Runner 的 ${files.length} 个文件中搜索…`}
          className="min-w-56 flex-1"
        />
        <select
          aria-label="文件类型"
          value={kind}
          onChange={(event) => { setKind(event.target.value); setPage(1) }}
          className="h-9 rounded-md border border-line bg-surface px-3 text-xs text-fg-2"
        >
          <option value="all">全部类型</option>
          <option value="result">结果</option><option value="log">日志</option>
          <option value="raw">原始数据</option><option value="export">exports</option><option value="other">其它</option>
        </select>
      </div>
      <p className="text-xs text-fg-3">仅显示当前 Runner 的文件 · 路径已省略存储前缀</p>
      {filtered.length === 0 ? (
        <EmptyState title={files.length === 0 ? '当前 Runner 没有文件' : '没有匹配的文件'} />
      ) : (
        <TableWrap className="rounded-md border border-line-soft">
          <Table>
            <THead><TR className="hover:bg-transparent"><TH>文件</TH><TH>类型</TH><TH>大小</TH><TH className="text-right">操作</TH></TR></THead>
            {visible.length === 0 ? <TableEmpty colSpan={4}>没有文件</TableEmpty> : (
              <TBody>
                {visible.map((item) => (
                  <TR key={item.path}>
                    <TD className="max-w-xl break-all font-mono text-xs text-fg">{runnerRelativePath(item.path, runner.seq)}</TD>
                    <TD className="whitespace-nowrap text-xs text-fg-3">{KIND_LABEL[item.kind]}</TD>
                    <TD className="whitespace-nowrap text-xs tabular-nums text-fg-3">{formatBytes(item.size_bytes)}</TD>
                    <TD className="whitespace-nowrap text-right">
                      {artifactViewKindOf(item.path) !== 'binary' ? (
                        <Link
                          data-testid="artifact-view"
                          to={fileViewerUrl(taskId, { path: item.path, seq: runner.seq }, window.location.search)}
                          className="mr-3 inline-flex h-8 items-center gap-1 text-xs text-primary-text hover:underline"
                        >查看 <ChevronRight className="size-3" aria-hidden /></Link>
                      ) : null}
                      <Button
                        size="sm" variant="ghost" data-testid="artifact-download"
                        loading={downloading === item.path}
                        icon={<Download className="size-3.5" aria-hidden />}
                        onClick={() => void download(item)}
                      >下载</Button>
                    </TD>
                  </TR>
                ))}
              </TBody>
            )}
          </Table>
        </TableWrap>
      )}
      {pages > 1 ? (
        <div className="flex items-center justify-between text-xs text-fg-3">
          <span>第 {currentPage} / {pages} 页 · 共 {filtered.length} 个文件</span>
          <div className="flex gap-2">
            <Button size="sm" variant="secondary" disabled={currentPage <= 1} onClick={() => setPage(currentPage - 1)}>上一页</Button>
            <Button size="sm" variant="secondary" disabled={currentPage >= pages} onClick={() => setPage(currentPage + 1)}>下一页</Button>
          </div>
        </div>
      ) : null}
    </div>
  )
}
