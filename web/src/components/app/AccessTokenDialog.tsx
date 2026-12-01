import { useCallback, useEffect, useRef, useState } from 'react'
import { Copy, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { api } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiToken, ApiTokenCreated } from '@/api/types'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog } from '@/components/ui/dialog'
import { Field, Input } from '@/components/ui/input'
import { useToast } from '@/components/ui/toast'
import { cn, copyText, formatDateTime, formatRelative } from '@/lib/utils'

export interface AccessTokenDialogProps {
  open: boolean
  onClose: () => void
}

/**
 * 访问令牌（PAT，D-79）弹层：挂在顶栏用户下拉里，不做独立路由页。
 *
 * 行为口径（07 §2.5）：
 *  - 列表**手动刷新**（按钮重拉，不自动轮询——与平台"列表不自动刷新"的行为约定一致）；
 *  - 生成新令牌：明文只在 201 应答出现一次，弹层里一次性展示 + 一键复制，关闭后无法找回；
 *  - 吊销：两段确认（先点「吊销」再点「确认吊销」，3s 不动自动复原），立即生效、幂等。
 */
export function AccessTokenDialog({ open, onClose }: AccessTokenDialogProps) {
  const toast = useToast()
  const [tokens, setTokens] = useState<ApiToken[] | null>(null)
  const [loading, setLoading] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [name, setName] = useState('')
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<ApiTokenCreated | null>(null)
  const [confirmingId, setConfirmingId] = useState<string | null>(null)
  const [revokingId, setRevokingId] = useState<string | null>(null)
  const confirmTimer = useRef<number | undefined>(undefined)

  const reload = useCallback(async () => {
    setLoading(true)
    setLoadError(null)
    try {
      setTokens(await api.listTokens())
    } catch (e) {
      setLoadError(toApiError(e).message)
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    if (open) void reload()
    else {
      // 关闭即清一次性状态：明文面板绝不跨会话残留
      setCreated(null)
      setConfirmingId(null)
      setName('')
    }
  }, [open, reload])

  useEffect(() => () => window.clearTimeout(confirmTimer.current), [])

  const create = async () => {
    const trimmed = name.trim() || 'agent'
    setCreating(true)
    try {
      const result = await api.createToken(trimmed)
      setCreated(result)
      setName('')
      await reload()
    } catch (e) {
      toast({ title: '生成失败', description: toApiError(e).message, tone: 'err' })
    } finally {
      setCreating(false)
    }
  }

  const revoke = async (id: string) => {
    setRevokingId(id)
    try {
      await api.revokeToken(id)
      toast({ title: '令牌已吊销', description: '使用它的 Agent / CLI 会立即收到 401', tone: 'ok' })
      await reload()
    } catch (e) {
      toast({ title: '吊销失败', description: toApiError(e).message, tone: 'err' })
    } finally {
      setRevokingId(null)
      setConfirmingId(null)
    }
  }

  const askRevoke = (id: string) => {
    setConfirmingId(id)
    window.clearTimeout(confirmTimer.current)
    confirmTimer.current = window.setTimeout(() => setConfirmingId(null), 3000)
  }

  const copyCreated = async () => {
    if (!created) return
    const ok = await copyText(created.token)
    toast({
      title: ok ? '已复制明文' : '复制失败',
      description: ok ? '请立即粘贴保存（关闭后无法再看）' : '请手动选中复制',
      tone: ok ? 'ok' : 'warn',
    })
  }

  const active = (tokens ?? []).filter((t) => !t.revoked_at)
  const revoked = (tokens ?? []).filter((t) => t.revoked_at)

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="访问令牌（PAT）"
      description="Agent / argus CLI / MCP 用 Authorization: Bearer ag_pat_… 调 API（$AG_TOKEN 或 --token 注入）。明文只在生成时显示一次，请立即复制保存；令牌可随时吊销。"
      footer={<Button onClick={onClose}>关闭</Button>}
    >
      <div className="flex flex-col gap-5">
        {/* 生成区 */}
        <div className="rounded-md border border-line-soft p-3">
          <Field label="生成新令牌" hint="备注名用于辨认（如 laptop-agent）；有效期默认 90 天（服务端上限）。">
            <div className="flex items-start gap-2">
              <Input
                value={name}
                onChange={(e) => setName(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && !creating) void create()
                }}
                placeholder="laptop-agent"
                aria-label="令牌备注名"
              />
              <Button variant="primary" icon={<Plus aria-hidden />} loading={creating} onClick={() => void create()}>
                生成
              </Button>
            </div>
          </Field>
          {created ? (
            <div className="mt-3 rounded-md border border-warn/30 bg-warn-weak p-3" role="alert">
              <p className="text-xs font-medium text-warn-text">明文只显示这一次——现在复制保存，关闭后无法再看：</p>
              <div className="mt-2 flex items-start gap-2">
                <code className="min-w-0 flex-1 break-all rounded-sm bg-surface-2 px-2 py-1.5 font-mono text-2xs leading-relaxed text-fg select-all">
                  {created.token}
                </code>
                <Button size="sm" icon={<Copy aria-hidden />} onClick={() => void copyCreated()}>
                  复制
                </Button>
              </div>
              <p className="mt-2 text-2xs text-fg-3">
                注入方式：<code className="font-mono">$env:AG_TOKEN = "ag_pat_…"</code>（或 CLI
                <code className="ml-1 font-mono">--token</code>）
              </p>
            </div>
          ) : null}
        </div>

        {/* 列表区：手动刷新 */}
        <div>
          <div className="mb-2 flex items-center justify-between">
            <p className="text-xs font-medium text-fg">
              我的令牌
              {tokens ? <span className="ml-1.5 text-2xs text-fg-3">{active.length} 把有效</span> : null}
            </p>
            <Button
              size="sm"
              variant="ghost"
              icon={<RefreshCw aria-hidden className={cn(loading && 'animate-spin')} />}
              onClick={() => void reload()}
            >
              刷新
            </Button>
          </div>

          {loadError ? (
            <p className="rounded-md border border-danger/25 bg-danger-weak px-3 py-2 text-xs text-danger-text">
              {loadError}
            </p>
          ) : null}

          {!tokens && loading ? <p className="py-3 text-xs text-fg-3">加载中…</p> : null}

          {tokens && (tokens ?? []).length === 0 ? (
            <p className="rounded-md border border-dashed border-line px-3 py-4 text-xs text-fg-3">
              还没有令牌。上面的备注名生成一把，给 Agent / CLI 用。
            </p>
          ) : null}

          <ul className="flex flex-col gap-2">
            {[...active, ...revoked].map((t) => {
              const expired = t.expires_at && new Date(t.expires_at).getTime() < Date.now()
              const isConfirming = confirmingId === t.id
              return (
                <li
                  key={t.id}
                  className={cn(
                    'flex items-start justify-between gap-3 rounded-md border px-3 py-2.5',
                    t.revoked_at ? 'border-line-soft opacity-60' : 'border-line',
                  )}
                >
                  <div className="min-w-0 flex-1">
                    <p className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-fg">
                      <span className="truncate">{t.name}</span>
                      <span className="font-mono text-2xs text-fg-3">{t.preview}</span>
                      {t.revoked_at ? <Badge tone="err">已吊销</Badge> : null}
                      {!t.revoked_at && expired ? <Badge tone="warn">已过期</Badge> : null}
                    </p>
                    <p className="mt-1 text-2xs text-fg-3">
                      创建 {formatDateTime(t.created_at)}
                      {' · '}到期 {formatDateTime(t.expires_at)}
                      {' · '}最近使用 {formatRelative(t.last_used_at)}
                    </p>
                  </div>
                  {!t.revoked_at ? (
                    <Button
                      size="sm"
                      variant={isConfirming ? 'danger' : 'dangerGhost'}
                      icon={<Trash2 aria-hidden />}
                      loading={revokingId === t.id}
                      onClick={() => (isConfirming ? void revoke(t.id) : askRevoke(t.id))}
                      onBlur={() => setConfirmingId((cur) => (cur === t.id ? null : cur))}
                      aria-label={isConfirming ? `确认吊销 ${t.name}` : `吊销 ${t.name}`}
                    >
                      {isConfirming ? '确认吊销' : '吊销'}
                    </Button>
                  ) : null}
                </li>
              )
            })}
          </ul>
        </div>
      </div>
    </Dialog>
  )
}
