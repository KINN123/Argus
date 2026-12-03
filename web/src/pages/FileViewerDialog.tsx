import { useMemo } from 'react'
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { api } from '@/api'
import type { Artifact } from '@/api/types'
import { ArtifactViewerDialog, artifactViewKindOf } from '@/components/app/ArtifactViewer'
import { Button } from '@/components/ui/button'
import { Dialog } from '@/components/ui/dialog'
import { EmptyState } from '@/components/ui/states'
import { useAsync } from '@/hooks/useAsync'
import { relativeArtifactPath } from '@/lib/artifact-groups'

/**
 * Task 上下文的文件弹窗（`/tasks/:taskId/file?path=&attempt=&seq=`）。
 *
 * 由 `TaskDetailRoute` 在 pathname 带-file 时**叠加**渲染；背景（TaskDetailPage）是同一个实例，
 * 不卸载——产物分组的展开态 / 滚动位置 / 选中节点全部保留（#176）。URL 保留，刷新、收藏、
 * 分享链接仍可用；所有现有 `/file` 链接自动获得相同的弹窗行为。
 *
 * 关闭分两种（2026-11-30）：
 *  - 站内打开（从详情页点「查看 / 看日志」过来）→ `navigate(-1)`：**原样回到打开前的 URL**，
 *    用户停在哪个页签、选中哪个 runner 节点都还在；
 *  - 直接加载的文件链接（刷新 / 书签 / 别人分享）没有上一页 → 回到干净的详情地址，
 *    只带上 `tab` / `node` 这两个描述"看哪儿"的参数（文件自己的 `path` / `attempt` / `seq` 丢掉）。
 *
 * 目录引用兜底（#167）：旧链接/书签可能指向**目录**引用（如 input_ref `attempts/1/input/3/`）。
 * 目录没有扩展名 → 按二进制处理只会得到「仅下载」，下载还会 404（后端拒绝目录）。
 * 这里从产物清单按目录前缀解析出目录下的第一个文件（输入目录里恒为 params.<ext>），
 * 解析成功则直接预览该文件，弹窗里提示来源。
 */
export function FileViewerDialog({ taskId }: { taskId: string }) {
  const [searchParams] = useSearchParams()
  const location = useLocation()
  const navigate = useNavigate()
  const path = searchParams.get('path') ?? ''
  const attempt = searchParams.get('attempt')
  const seq = searchParams.get('seq')

  const close = () => {
    const historyIndex = (window.history.state as { idx?: number } | null)?.idx ?? 0
    if (location.key !== 'default' && historyIndex > 0) {
      navigate(-1)
      return
    }
    const next = new URLSearchParams()
    for (const key of ['runner', 'view', 'tab', 'node']) {
      const value = searchParams.get(key)
      if (value) next.set(key, value)
    }
    const query = next.toString()
    navigate(`/tasks/${encodeURIComponent(taskId)}${query ? `?${query}` : ''}`, { replace: true })
  }

  // 元信息尽力补齐：产物清单里能按 path 命中就用真实的 kind / 大小；
  // 命中不了（清单接口失败 / 路径刚落盘）也不阻塞预览 —— 拉取与渲染只依赖 path。
  const artifacts = useAsync(() => api.listTaskArtifacts(taskId), [taskId])
  const resolved = useMemo(() => {
    const items = artifacts.data?.items ?? []
    const exact = items.find((item) => relativeArtifactPath(item.path) === relativeArtifactPath(path))
    if (exact) return { artifact: exact, fromDir: '' }
    const dir = relativeArtifactPath(path).replace(/\/+$/, '')
    const looksLikeDir = dir !== relativeArtifactPath(path) || artifactViewKindOf(path) === 'binary'
    if (!looksLikeDir || dir === '') return null
    const hit = items
      .filter((item) => relativeArtifactPath(item.path).startsWith(`${dir}/`))
      .sort((a, b) => a.path.localeCompare(b.path))[0]
    if (!hit) return null
    return { artifact: hit, fromDir: relativeArtifactPath(path) }
  }, [artifacts.data, path])
  const artifact: Artifact = useMemo(() => {
    if (resolved) return resolved.artifact
    return {
      path,
      kind: artifactViewKindOf(path) === 'binary' ? 'other' : 'raw',
      size_bytes: 0,
      attempt_no: attempt != null && attempt !== '' ? Number(attempt) : null,
      runner_seq: seq != null && seq !== '' ? Number(seq) : null,
    }
  }, [resolved, path, attempt, seq])

  if (!path.trim()) {
    return (
      <Dialog open onClose={close} title="无法查看文件" description="链接中缺少 path 参数。">
        <EmptyState
          title="没有指定文件"
          action={<Button variant="primary" onClick={close}>返回 Task 详情</Button>}
        />
      </Dialog>
    )
  }
  return (
    <ArtifactViewerDialog
      taskId={taskId}
      artifact={artifact}
      onClose={close}
      resolvedFrom={resolved?.fromDir || undefined}
    />
  )
}
