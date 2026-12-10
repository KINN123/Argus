import { useCallback, useEffect, useState } from 'react'
import { ChevronRight, Loader2, RefreshCw } from 'lucide-react'
import { api } from '@/api'
import type { ImageTags, ImageTree, ImageTreeNode } from '@/api/types'
import { Button } from '@/components/ui/button'
import { Drawer } from '@/components/ui/drawer'
import { Input } from '@/components/ui/input'
import { LoadingBlock } from '@/components/ui/states'

/**
 * 镜像仓选择器（D-90）：仓库树 + 标签懒加载。
 *
 * 数据源是只读的 `GET /images` 与 `GET /images/tags`；`available:false` **不是错误**——
 * 未配置 / 凭据无效 / 不可达时显示原因并提示手填，绝不阻断提交（选择器是增强不是依赖）。
 * 选中的值拼成 `host/project/repo:tag`（host 取配置里的 registry，去掉 scheme）。
 */

function hostOf(registry: string | undefined): string {
  if (!registry) return ''
  return registry.replace(/^[a-z][a-z0-9+.-]*:\/\//i, '').replace(/\/+$/, '')
}

function flatten(nodes: ImageTreeNode[], depth = 0): Array<{ node: ImageTreeNode; depth: number }> {
  const out: Array<{ node: ImageTreeNode; depth: number }> = []
  for (const node of nodes) {
    out.push({ node, depth })
    if (node.children?.length) out.push(...flatten(node.children, depth + 1))
  }
  return out
}

export function StackImagePicker({
  open,
  onClose,
  onSelect,
}: {
  open: boolean
  onClose: () => void
  onSelect: (imageRef: string) => void
}) {
  const [keyword, setKeyword] = useState('')
  const [tree, setTree] = useState<ImageTree | null>(null)
  const [loading, setLoading] = useState(false)
  const [selected, setSelected] = useState<string | null>(null)
  const [tags, setTags] = useState<ImageTags | null>(null)
  const [tagsLoading, setTagsLoading] = useState(false)

  const loadTree = useCallback(async (kw: string) => {
    setLoading(true)
    try {
      setTree(await api.listImages(kw, 200))
    } catch {
      // 端点本身不可用（网络 / 5xx）也按"降级为手填"处理，不抛给用户。
      setTree({ available: false, reason: 'unreachable', message: '镜像目录请求失败，可手填镜像引用' })
    } finally {
      setLoading(false)
    }
  }, [])

  const loadTags = useCallback(async (image: string, page = 1) => {
    setTagsLoading(true)
    try {
      setTags(await api.listImageTags(image, page))
    } catch {
      setTags({ available: false, reason: 'unreachable', message: '标签请求失败，可手填标签' })
    } finally {
      setTagsLoading(false)
    }
  }, [])

  useEffect(() => {
    if (!open) return
    setSelected(null)
    setTags(null)
    void loadTree('')
  }, [open, loadTree])

  const registryHost = hostOf(tree?.registry)
  const rows = tree?.available ? flatten(tree.nodes ?? []) : []

  return (
    <Drawer
      open={open}
      onClose={onClose}
      size="lg"
      title="从镜像仓选择"
      description="只读列举 Harbor 的仓库与标签；不可用时回退手填，不影响提交"
    >
      <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-hidden">
        <div className="flex items-center gap-2">
          <Input
            aria-label="按仓库名或描述过滤"
            value={keyword}
            placeholder="输入关键字过滤（如 vllm）"
            onChange={(event) => setKeyword(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'Enter') void loadTree(keyword)
            }}
          />
          <Button
            size="sm"
            variant="ghost"
            icon={<RefreshCw className="size-3" aria-hidden />}
            data-testid="stack-image-search"
            onClick={() => void loadTree(keyword)}
          >
            查询
          </Button>
        </div>

        {loading ? <LoadingBlock label="正在列举仓库…" /> : null}

        {!loading && tree && !tree.available ? (
          <div
            role="status"
            data-testid="stack-image-unavailable"
            className="rounded-md border border-line bg-surface-2 px-3 py-2 text-xs text-fg-2"
          >
            <p className="font-medium text-fg">镜像仓不可用（{tree.reason ?? 'unknown'}）</p>
            <p className="mt-1 text-fg-3">{tree.message ?? '请直接手填镜像引用。'}</p>
          </div>
        ) : null}

        {!loading && tree?.available ? (
          <>
            <p className="text-2xs text-fg-3">
              {tree.registry ? `来源：${tree.registry} · ` : ''}共 {tree.total ?? rows.length} 个仓库
              {tree.excluded_count ? ` · 已隐藏 ${tree.excluded_count} 个构建缓存仓库` : ''}
              {tree.truncated ? ' · 结果已截断，请用关键字收窄' : ''}
            </p>
            <div className="flex min-h-0 flex-1 gap-3 overflow-hidden">
              <ul
                data-testid="stack-image-tree"
                className="flex w-1/2 min-w-0 flex-col gap-0.5 overflow-auto rounded-md border border-line p-1"
              >
                {rows.length === 0 ? (
                  <li className="px-2 py-3 text-xs text-fg-3">没有匹配的仓库</li>
                ) : null}
                {rows.map(({ node, depth }) => (
                  <li key={node.key}>
                    <button
                      type="button"
                      className="flex w-full items-center gap-1 rounded-sm px-1.5 py-1 text-left text-xs text-fg-2 hover:bg-line-soft"
                      style={{ paddingLeft: 6 + depth * 12 }}
                      aria-label={node.type === 'image' ? `选择镜像 ${node.image ?? node.key}` : `目录 ${node.title}`}
                      data-testid={`stack-image-node-${node.key}`}
                      disabled={node.type !== 'image'}
                      onClick={() => {
                        const image = node.image ?? node.key
                        setSelected(image)
                        void loadTags(image, 1)
                      }}
                    >
                      {node.type === 'image' ? (
                        <ChevronRight className="size-3 shrink-0 text-fg-3" aria-hidden />
                      ) : null}
                      <span className="truncate font-mono">{node.title}</span>
                    </button>
                  </li>
                ))}
              </ul>

              <div className="flex w-1/2 min-w-0 flex-col gap-1 overflow-auto rounded-md border border-line p-2">
                {!selected ? (
                  <p className="px-1 py-2 text-xs text-fg-3">先在左边选一个镜像，再选标签</p>
                ) : null}
                {selected && tagsLoading ? (
                  <p className="flex items-center gap-1.5 px-1 py-2 text-xs text-fg-3">
                    <Loader2 className="size-3 animate-spin" aria-hidden /> 正在列举标签…
                  </p>
                ) : null}
                {selected && !tagsLoading && tags && !tags.available ? (
                  <p className="px-1 py-2 text-xs text-fg-3">{tags.message ?? '标签不可用，可手填标签'}</p>
                ) : null}
                {selected && !tagsLoading && tags?.available
                  ? (tags.tags ?? []).map((tag) => (
                      <button
                        key={tag}
                        type="button"
                        className="rounded-sm px-1.5 py-1 text-left font-mono text-xs text-fg-2 hover:bg-line-soft"
                        data-testid={`stack-image-tag-${tag}`}
                        onClick={() => {
                          onSelect(registryHost ? `${registryHost}/${selected}:${tag}` : `${selected}:${tag}`)
                          onClose()
                        }}
                      >
                        {tag}
                      </button>
                    ))
                  : null}
                {selected && tags?.available && tags.next_page ? (
                  <Button
                    size="sm"
                    variant="ghost"
                    data-testid="stack-image-tags-more"
                    onClick={() => void loadTags(selected, tags.next_page ?? 1)}
                  >
                    展示更多标签
                  </Button>
                ) : null}
              </div>
            </div>
          </>
        ) : null}
      </div>
    </Drawer>
  )
}
