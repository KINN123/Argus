import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { ArrowUpRight, Check, Copy, X } from 'lucide-react'
import { api } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody } from '@/api/types'
import { ARTIFACT_PREVIEW_LIMIT, formatPreviewLimit } from '@/components/app/ArtifactViewer'
import { formatBytes } from '@/lib/download'
import { fileViewerUrl } from '@/lib/file-viewer'
import { cn, copyText } from '@/lib/utils'

/**
 * 输入快照块（§5.7 冻结快照）：runner 详情里可看**当时真正提交的输入原文**——
 * 内容来自落档输入文件（`attempts/<n>/input/<seq>/params.<ext>`，带鉴权拉取），
 * 不是 Runner 目录里的示例 placeholder（那是 InputExample 的职责）。
 *
 * - 默认折叠（一行 summary，不占首屏），点开才拉取；
 * - 超过预览上限（2MB）→ 只给「查看完整文件」；拉取失败（目录被清理/Task 刚提交）→ 降级为链接；
 * - 守 §1.3：等宽只读展示，不做按 runner 的解析/渲染，格式化交给整页查看器。
 */
export function InputSnapshot({
  taskId,
  path,
  attemptNo,
  seq,
  testIdPrefix,
  className,
}: {
  taskId: string
  /** 输入文件路径（RunnerExecution.input_file；调用方保证非空才渲染本块） */
  path: string
  attemptNo: number
  seq?: number
  /** data-testid 前缀（`{prefix}-input-snapshot` / `{prefix}-copy-input`） */
  testIdPrefix?: string
  className?: string
}) {
  const [open, setOpen] = useState(false)
  const [text, setText] = useState<string | null>(null)
  const [size, setSize] = useState<number | null>(null)
  const [overLimit, setOverLimit] = useState(false)
  const [error, setError] = useState<ApiErrorBody | null>(null)
  const [copied, setCopied] = useState<'ok' | 'fail' | null>(null)

  const viewerUrl = fileViewerUrl(taskId, { path, attempt: attemptNo, seq }, window.location.search)

  // 折叠态不拉取；点开且尚无内容时取一次。失败允许再点开重试（text 仍为 null）。
  useEffect(() => {
    if (!open || text != null || error != null) return
    let alive = true
    api
      .downloadFile(taskId, path)
      .then((blob) => {
        if (!alive) return
        setSize(blob.size)
        if (blob.size > ARTIFACT_PREVIEW_LIMIT) {
          setOverLimit(true)
          return
        }
        return blob.text().then((t) => {
          if (!alive) return
          setText(t)
        })
      })
      .catch((e: unknown) => {
        if (!alive) return
        setError(toApiError(e))
      })
    return () => {
      alive = false
    }
  }, [open, taskId, path, text, error])

  // 走共享 copyText（async clipboard → execCommand 兜底）：http 站点 / 权限被拒时
  // 不再像裸 navigator.clipboard 那样静默失败还照样亮「已复制」——结果是什么就报什么。
  const copy = async () => {
    if (text == null) return
    const ok = await copyText(text)
    setCopied(ok ? 'ok' : 'fail')
    window.setTimeout(() => setCopied(null), 1500)
  }

  const fileName = path.split('/').pop() ?? path

  return (
    <details
      data-testid={testIdPrefix ? `${testIdPrefix}-input-snapshot` : undefined}
      className={cn('group rounded-md border border-line-soft bg-surface-2', className)}
      onToggle={(e) => {
        const nowOpen = (e.target as HTMLDetailsElement).open
        setOpen(nowOpen)
        // 重新展开时清掉上次失败，允许再试一次（已加载过的 text 不重拉）
        if (nowOpen) setError(null)
      }}
    >
      <summary className="flex cursor-pointer list-none items-center gap-1.5 px-2.5 py-1.5 text-2xs text-fg-2 [&::-webkit-details-marker]:hidden">
        <span className="text-fg-3 transition-transform group-open:rotate-90" aria-hidden>
          ▸
        </span>
        输入快照
        <span className="break-all font-mono text-fg-3">{fileName}</span>
        {size != null && size > 0 ? <span className="text-fg-3">· {formatBytes(size)}</span> : null}
      </summary>
      <div className="border-t border-line-soft px-2.5 py-2">
        <div className="flex flex-wrap items-center gap-2">
          <p className="text-2xs text-fg-3">提交时冻结的输入原文（等宽只读，§5.7）</p>
          <div className="ml-auto flex items-center gap-1.5">
            {text != null ? (
              <button
                type="button"
                data-testid={testIdPrefix ? `${testIdPrefix}-copy-input` : undefined}
                aria-label="复制输入原文"
                onClick={() => void copy()}
                className={cn(
                  'inline-flex h-6 items-center gap-1 rounded-sm px-2 text-2xs transition-colors hover:bg-line-soft',
                  copied === 'fail' ? 'text-danger-text hover:text-danger-text' : 'text-fg-3 hover:text-fg',
                )}
              >
                {copied === 'ok' ? (
                  <Check className="size-3 text-success" aria-hidden />
                ) : copied === 'fail' ? (
                  <X className="size-3" aria-hidden />
                ) : (
                  <Copy className="size-3" aria-hidden />
                )}
                {copied === 'ok' ? '已复制' : copied === 'fail' ? '复制失败' : '复制'}
              </button>
            ) : null}
            <Link
              to={viewerUrl}
              className="inline-flex h-6 items-center gap-1 rounded-sm px-2 text-2xs text-fg-3 transition-colors hover:bg-line-soft hover:text-fg"
            >
              查看完整文件 <ArrowUpRight className="size-3" aria-hidden />
            </Link>
          </div>
        </div>
        {overLimit ? (
          <p className="mt-1 text-2xs text-fg-3">
            输入超过预览上限 {formatPreviewLimit()}，请用「查看完整文件」。
          </p>
        ) : text != null ? (
          <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap break-all rounded-md border border-line-soft bg-surface px-2 py-1.5 font-mono text-2xs leading-[16px] text-fg-2">
            {text}
          </pre>
        ) : error != null ? (
          <p className="mt-1 text-2xs text-danger-text" role="status">
            输入原文读取失败（{error.code}）：收起后再展开可重试，或用「查看完整文件」直接下载。
          </p>
        ) : (
          <p className="mt-1 text-2xs text-fg-3">读取输入原文…</p>
        )}
      </div>
    </details>
  )
}
