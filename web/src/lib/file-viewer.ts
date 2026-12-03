import { useLocation } from 'react-router-dom'
import { useCallback } from 'react'

/**
 * 文件查看弹窗的 URL（`/tasks/:taskId/file?path=&attempt=&seq=`，#B）。
 *
 * 弹窗由独立路由承载，但 TaskDetailPage 在两条路由间**复用同一实例**（同 key），所以页内状态
 * （折叠的产物分组、滚动位置、选中节点）在打开/关闭文件前后都不丢。唯一会丢的是**URL 里的
 * 页签/节点参数**（`tab` / `node`）——TaskDetailPage 从 URL 读它们决定显示什么，打开文件时若
 * 不带上，关闭后就会回到默认页签。这里把当前页的这两个参数原样合并进弹窗 URL。
 *
 * `attempt` 两边同义（看哪个 attempt 的文件 = 页内选中的 attempt），沿用既有键名，老书签不失效。
 */
export function fileViewerUrl(
  taskId: string,
  file: { path: string; attempt?: number | null; seq?: number | null },
  currentSearch: string,
): string {
  const current = new URLSearchParams(currentSearch)
  const next = new URLSearchParams()
  for (const key of ['runner', 'view', 'tab', 'node']) {
    const v = current.get(key)
    if (v) next.set(key, v)
  }
  next.set('path', file.path)
  if (file.attempt != null) next.set('attempt', String(file.attempt))
  if (file.seq != null) next.set('seq', String(file.seq))
  return `/tasks/${encodeURIComponent(taskId)}/file?${next.toString()}`
}

/** hook 版：自动取当前 location.search。 */
export function useFileViewerUrl() {
  const { search } = useLocation()
  return useCallback(
    (taskId: string, file: { path: string; attempt?: number | null; seq?: number | null }) =>
      fileViewerUrl(taskId, file, search),
    [search],
  )
}
