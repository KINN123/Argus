import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { ChevronRight } from 'lucide-react'
import { parse as parseYaml } from 'yaml'
import { api, toApiError, writeBlockedReason } from '@/api'
import type { ApiErrorBody, DeployYamlEntry, DeployYamlVersion } from '@/api/types'
import { useIdentity } from '@/hooks/useIdentity'
import { useAsync } from '@/hooks/useAsync'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardHeader } from '@/components/ui/card'
import { Dialog } from '@/components/ui/dialog'
import { Drawer } from '@/components/ui/drawer'
import { Field, Input } from '@/components/ui/input'
import { Segmented } from '@/components/ui/segmented'
import { TableSkeleton } from '@/components/ui/skeleton'
import { EmptyState, ErrorState } from '@/components/ui/states'
import { Table, TBody, TD, TH, THead, TR, TableWrap } from '@/components/ui/table'
import { useToast } from '@/components/ui/toast'
import { YamlEditor, type YamlEditorError } from '@/components/ui/yaml-editor'
import { formatDateTime, formatNumber } from '@/lib/utils'

/**
 * 部署 YAML 库（D-89 / 07 §5.8）。
 *
 * 一条条目 = 序号 / 模型 / 框架 / UCM / 机型 + **多版本** yaml：
 *  - 版本追加式不可变（只能「新增版本」，历史版本永远可按版本号取回）；
 *  - 条目删除 = 归档（软删，行与全部版本保留）；
 *  - 读 viewer+、写 operator+：写按钮对 viewer 置灰 + title 提示（权威判定仍是服务端 403）；
 *  - 「用此 YAML 提交 Task」跳 `/submit?deploy_yaml_entry=…&deploy_yaml_version=…` 预填 deploy.input。
 */

interface MetaDraft {
  model: string
  framework: string
  ucm: string
  machine_type: string
}

const EMPTY_META: MetaDraft = { model: '', framework: '', ucm: '', machine_type: '' }

/** yaml 语法校验（与提交页同一口径：只保证能解析，语义归 Runner）。 */
function checkYaml(text: string): { error: string | null; pos: YamlEditorError | null } {
  if (!text.trim()) return { error: 'yaml 不能为空', pos: null }
  try {
    parseYaml(text)
    return { error: null, pos: null }
  } catch (e) {
    const first = (e as { linePos?: Array<{ line: number; col: number }> }).linePos?.[0]
    return {
      error: `YAML 语法错误：${(e as Error).message}`,
      pos: first ? { line: first.line, col: first.col } : { line: 1, col: 1 },
    }
  }
}

function metaIssues(meta: MetaDraft): Partial<Record<keyof MetaDraft, string>> {
  const out: Partial<Record<keyof MetaDraft, string>> = {}
  for (const key of ['model', 'framework', 'ucm', 'machine_type'] as const) {
    if (!meta[key].trim()) out[key] = '必填'
  }
  return out
}

export function DeployYamlLibraryPage() {
  const navigate = useNavigate()
  const toast = useToast()
  const { auth } = useIdentity()
  /** viewer 只读：写按钮置灰 + title（不靠后端 403 兜底） */
  const blocked = writeBlockedReason(auth)

  const [params, setParams] = useSearchParams()
  const openId = params.get('open')
  const setOpenId = (id: string | null) => {
    const next = new URLSearchParams(params)
    if (id) next.set('open', id)
    else next.delete('open')
    setParams(next, { replace: true })
  }

  const [query, setQuery] = useState('')
  const entries = useAsync(() => api.listDeployYamls(), [])
  const list: DeployYamlEntry[] = entries.data ?? []
  const rows = useMemo(() => {
    const needle = query.trim().toLowerCase()
    if (!needle) return list
    return list.filter((entry) =>
      `${entry.model} ${entry.framework} ${entry.ucm} ${entry.machine_type}`.toLowerCase().includes(needle),
    )
  }, [list, query])

  /* ---- 写操作弹窗状态 ---- */
  const [createOpen, setCreateOpen] = useState(false)
  const [createMeta, setCreateMeta] = useState<MetaDraft>(EMPTY_META)
  const [createYaml, setCreateYaml] = useState('')
  const [createNote, setCreateNote] = useState('')

  const [editing, setEditing] = useState<DeployYamlEntry | null>(null)
  const [editMeta, setEditMeta] = useState<MetaDraft>(EMPTY_META)

  const [versionTarget, setVersionTarget] = useState<DeployYamlEntry | null>(null)
  const [versionYaml, setVersionYaml] = useState('')
  const [versionNote, setVersionNote] = useState('')

  const [archiveTarget, setArchiveTarget] = useState<DeployYamlEntry | null>(null)

  const [saving, setSaving] = useState(false)
  const [dialogError, setDialogError] = useState<ApiErrorBody | null>(null)
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})
  const [yamlError, setYamlError] = useState<{ error: string | null; pos: YamlEditorError | null }>({
    error: null,
    pos: null,
  })

  const resetDialog = () => {
    setDialogError(null)
    setFieldErrors({})
    setYamlError({ error: null, pos: null })
    setSaving(false)
  }

  const submitCreate = async () => {
    const issues = metaIssues(createMeta)
    const yamlCheck = checkYaml(createYaml)
    setFieldErrors(issues)
    setYamlError(yamlCheck)
    if (Object.keys(issues).length > 0 || yamlCheck.error) return
    setSaving(true)
    setDialogError(null)
    try {
      const created = await api.createDeployYaml({
        ...createMeta,
        yaml: createYaml,
        note: createNote.trim() ? createNote : null,
      })
      toast({ title: `已新建条目 #${created.seq}`, description: `${created.model} · v1`, tone: 'ok' })
      setCreateOpen(false)
      setCreateMeta(EMPTY_META)
      setCreateYaml('')
      setCreateNote('')
      entries.reload()
    } catch (e) {
      setDialogError(toApiError(e))
    } finally {
      setSaving(false)
    }
  }

  const submitEdit = async () => {
    if (!editing) return
    const issues = metaIssues(editMeta)
    setFieldErrors(issues)
    if (Object.keys(issues).length > 0) return
    setSaving(true)
    setDialogError(null)
    try {
      await api.updateDeployYaml(editing.id, editMeta)
      toast({ title: '已保存元数据', tone: 'ok' })
      setEditing(null)
      entries.reload()
    } catch (e) {
      setDialogError(toApiError(e))
    } finally {
      setSaving(false)
    }
  }

  const submitVersion = async () => {
    if (!versionTarget) return
    const yamlCheck = checkYaml(versionYaml)
    setYamlError(yamlCheck)
    if (yamlCheck.error) return
    setSaving(true)
    setDialogError(null)
    try {
      const created = await api.createDeployYamlVersion(versionTarget.id, {
        yaml: versionYaml,
        note: versionNote.trim() ? versionNote : null,
      })
      toast({ title: `已追加 v${created.version}`, description: '历史版本保持不变', tone: 'ok' })
      setVersionTarget(null)
      setVersionYaml('')
      setVersionNote('')
      entries.reload()
    } catch (e) {
      setDialogError(toApiError(e))
    } finally {
      setSaving(false)
    }
  }

  const submitArchive = async () => {
    if (!archiveTarget) return
    setSaving(true)
    setDialogError(null)
    try {
      await api.archiveDeployYaml(archiveTarget.id)
      toast({ title: `已归档 #${archiveTarget.seq}`, description: '行与全部版本仍保留在库里', tone: 'ok' })
      if (openId === archiveTarget.id) setOpenId(null)
      setArchiveTarget(null)
      entries.reload()
    } catch (e) {
      setDialogError(toApiError(e))
    } finally {
      setSaving(false)
    }
  }

  const openEdit = (entry: DeployYamlEntry) => {
    resetDialog()
    setEditMeta({
      model: entry.model,
      framework: entry.framework,
      ucm: entry.ucm,
      machine_type: entry.machine_type,
    })
    setEditing(entry)
  }

  const openVersion = (entry: DeployYamlEntry) => {
    resetDialog()
    setVersionYaml('')
    setVersionNote('')
    setVersionTarget(entry)
  }

  return (
    <>
      <Card>
        <CardHeader
          tone="primary"
          title="部署 YAML 库"
          sub={
            query
              ? `${rows.length} 个匹配`
              : `${list.length} 条条目 · 每个条目的 yaml 多版本、只增不改`
          }
          actions={
            <div className="flex flex-wrap items-center gap-2">
              <Input
                aria-label="搜索部署 YAML 条目"
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder="搜索模型 / 框架 / UCM / 机型"
                className="w-56"
              />
              <Button
                variant="primary"
                data-testid="deploy-yaml-create"
                disabled={Boolean(blocked)}
                title={blocked ?? '新建条目（含首版 yaml）'}
                onClick={() => {
                  resetDialog()
                  setCreateMeta(EMPTY_META)
                  setCreateYaml('')
                  setCreateNote('')
                  setCreateOpen(true)
                }}
              >
                新建条目
              </Button>
            </div>
          }
        />
        {entries.error ? (
          <div className="p-4">
            <ErrorState error={entries.error} onRetry={entries.reload} />
          </div>
        ) : null}
        {entries.loading && list.length === 0 ? (
          <TableSkeleton rows={4} cols={7} />
        ) : rows.length === 0 ? (
          entries.error && !entries.data ? null : (
            <EmptyState
              title={query ? `没有匹配「${query}」的条目` : '库里还没有条目'}
              description="新建一条条目，把一份可跑的部署描述（values）收进来；之后每次调整都追加新版本。"
            />
          )
        ) : (
          <TableWrap>
            <Table>
              <THead>
                <TR className="hover:bg-transparent">
                  <TH>序号</TH>
                  <TH>模型</TH>
                  <TH>框架</TH>
                  <TH>UCM</TH>
                  <TH>机型</TH>
                  <TH>部署 yaml</TH>
                  <TH className="text-right">操作</TH>
                </TR>
              </THead>
              <TBody>
                {rows.map((entry) => (
                  <TR
                    key={entry.id}
                    className="cursor-pointer"
                    data-testid="deploy-yaml-row"
                    onClick={(event) => {
                      const target = event.target as HTMLElement | null
                      if (target?.closest('button, a, input, label')) return
                      setOpenId(entry.id)
                    }}
                  >
                    <TD className="tabular-nums text-xs text-fg-3">{entry.seq}</TD>
                    <TD>
                      <button
                        type="button"
                        onClick={() => setOpenId(entry.id)}
                        aria-label={`查看 ${entry.model} 的部署 yaml`}
                        className="group block text-left outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50"
                      >
                        <span className="text-sm font-medium text-fg group-hover:text-primary-text group-hover:underline">
                          {entry.model}
                        </span>
                      </button>
                    </TD>
                    <TD className="text-xs text-fg-2">{entry.framework}</TD>
                    <TD className="font-mono text-xs text-fg-2">{entry.ucm}</TD>
                    <TD className="text-xs text-fg-2">{entry.machine_type}</TD>
                    <TD>
                      <Badge tone="muted" data-testid="deploy-yaml-version">
                        v{entry.latest_version}
                      </Badge>
                      {entry.version_count > 1 ? (
                        <span className="ml-2 text-2xs text-fg-3">共 {entry.version_count} 版</span>
                      ) : null}
                    </TD>
                    <TD className="text-right">
                      <div className="inline-flex items-center gap-1">
                        <Button
                          size="sm"
                          variant="ghost"
                          data-testid={`deploy-yaml-add-version-${entry.seq}`}
                          disabled={Boolean(blocked)}
                          title={blocked ?? '追加一个不可变的新版本'}
                          onClick={() => openVersion(entry)}
                        >
                          新增版本
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          data-testid={`deploy-yaml-edit-${entry.seq}`}
                          disabled={Boolean(blocked)}
                          title={blocked ?? '改元数据（yaml 不可改）'}
                          onClick={() => openEdit(entry)}
                        >
                          编辑
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          data-testid={`deploy-yaml-archive-${entry.seq}`}
                          disabled={Boolean(blocked)}
                          title={blocked ?? '归档（软删，行与版本保留）'}
                          onClick={() => {
                            resetDialog()
                            setArchiveTarget(entry)
                          }}
                        >
                          归档
                        </Button>
                        <span className="text-fg-3" aria-hidden>
                          <ChevronRight className="size-4" />
                        </span>
                      </div>
                    </TD>
                  </TR>
                ))}
              </TBody>
            </Table>
          </TableWrap>
        )}
      </Card>

      {/* key 随条目换：useAsync 换 deps 时会保留上一条的 data，直接改 URL 的 ?open=A→B
          会拿 A 的 latest_version 去请求 B 的版本（404 且不再重选）——换 key 强制重挂。 */}
      <DeployYamlDrawer
        key={openId ?? 'closed'}
        entryId={openId}
        onClose={() => setOpenId(null)}
        onSubmitTask={(entryId, version) =>
          navigate(`/submit?deploy_yaml_entry=${encodeURIComponent(entryId)}&deploy_yaml_version=${version}`)
        }
      />

      {/* 新建条目（必须带首版 yaml） */}
      <Dialog
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title="新建部署 YAML 条目"
        description="元数据用于检索；yaml 是首版（v1），之后只能追加新版本。"
        size="xl"
        initialFocus="field"
        footer={
          <>
            <Button onClick={() => setCreateOpen(false)}>取消</Button>
            <Button variant="primary" loading={saving} data-testid="deploy-yaml-create-save" onClick={() => void submitCreate()}>
              保存
            </Button>
          </>
        }
      >
        {dialogError ? <ErrorState error={dialogError} compact className="mb-3" /> : null}
        <div className="grid gap-3 sm:grid-cols-2">
          {(['model', 'framework', 'ucm', 'machine_type'] as const).map((key) => (
            <Field key={key} label={key} required error={fieldErrors[key]}>
              <Input
                value={createMeta[key]}
                onChange={(e) => setCreateMeta({ ...createMeta, [key]: e.target.value })}
                data-testid={`deploy-yaml-create-${key}`}
              />
            </Field>
          ))}
        </div>
        <div className="mt-3">
          <Field label="note" hint="版本备注（可空）">
            <Input value={createNote} onChange={(e) => setCreateNote(e.target.value)} data-testid="deploy-yaml-create-note" />
          </Field>
        </div>
        <div className="mt-3">
          <YamlEditor
            value={createYaml}
            onChange={setCreateYaml}
            aria-label="首版部署 yaml"
            title="values.yaml（v1）"
            rows={12}
            error={yamlError.pos}
            hint="只做语法校验；语义由 runner 与 Genet 判定"
            testId="deploy-yaml-create-yaml"
          />
          {yamlError.error ? (
            <p role="alert" className="mt-1 text-2xs text-danger-text">
              {yamlError.error}
            </p>
          ) : null}
        </div>
      </Dialog>

      {/* 改元数据 */}
      <Dialog
        open={editing !== null}
        onClose={() => setEditing(null)}
        title={editing ? `编辑元数据：#${editing.seq}` : '编辑元数据'}
        description="只改元数据；yaml 版本不可改（要换 yaml 请新增版本）。"
        initialFocus="field"
        footer={
          <>
            <Button onClick={() => setEditing(null)}>取消</Button>
            <Button variant="primary" loading={saving} data-testid="deploy-yaml-edit-save" onClick={() => void submitEdit()}>
              保存
            </Button>
          </>
        }
      >
        {dialogError ? <ErrorState error={dialogError} compact className="mb-3" /> : null}
        <div className="grid gap-3 sm:grid-cols-2">
          {(['model', 'framework', 'ucm', 'machine_type'] as const).map((key) => (
            <Field key={key} label={key} required error={fieldErrors[key]}>
              <Input
                value={editMeta[key]}
                onChange={(e) => setEditMeta({ ...editMeta, [key]: e.target.value })}
                data-testid={`deploy-yaml-edit-${key}`}
              />
            </Field>
          ))}
        </div>
      </Dialog>

      {/* 追加版本 */}
      <Dialog
        open={versionTarget !== null}
        onClose={() => setVersionTarget(null)}
        title={versionTarget ? `新增版本：#${versionTarget.seq} ${versionTarget.model}` : '新增版本'}
        description="版本追加式不可变：保存后历史版本原样保留，不能改写或删除。"
        size="xl"
        initialFocus="field"
        footer={
          <>
            <Button onClick={() => setVersionTarget(null)}>取消</Button>
            <Button variant="primary" loading={saving} data-testid="deploy-yaml-version-save" onClick={() => void submitVersion()}>
              追加版本
            </Button>
          </>
        }
      >
        {dialogError ? <ErrorState error={dialogError} compact className="mb-3" /> : null}
        <Field label="note" hint="这一版改了什么（可空）">
          <Input value={versionNote} onChange={(e) => setVersionNote(e.target.value)} data-testid="deploy-yaml-version-note" />
        </Field>
        <div className="mt-3">
          <YamlEditor
            value={versionYaml}
            onChange={setVersionYaml}
            aria-label="新版部署 yaml"
            title="values.yaml（新版本）"
            rows={12}
            error={yamlError.pos}
            hint="只做语法校验；语义由 runner 与 Genet 判定"
            testId="deploy-yaml-version-yaml"
          />
          {yamlError.error ? (
            <p role="alert" className="mt-1 text-2xs text-danger-text">
              {yamlError.error}
            </p>
          ) : null}
        </div>
      </Dialog>

      {/* 归档确认 */}
      <Dialog
        open={archiveTarget !== null}
        onClose={() => setArchiveTarget(null)}
        title="归档这个条目？"
        description="归档后列表不再显示它；行与全部版本仍保留在库里（不可恢复）。"
        footer={
          <>
            <Button onClick={() => setArchiveTarget(null)}>取消</Button>
            <Button
              variant="danger"
              loading={saving}
              data-testid="deploy-yaml-archive-confirm"
              onClick={() => void submitArchive()}
            >
              确认归档
            </Button>
          </>
        }
      >
        {dialogError ? <ErrorState error={dialogError} compact className="mb-3" /> : null}
        {archiveTarget ? (
          <p className="text-xs text-fg-2">
            将被归档：<span className="font-mono text-fg">#{archiveTarget.seq}</span> · {archiveTarget.model} ·{' '}
            {archiveTarget.framework} · {archiveTarget.ucm} · {archiveTarget.machine_type}（共 {archiveTarget.version_count} 版）
          </p>
        ) : null}
      </Dialog>
    </>
  )
}

/**
 * 条目详情抽屉：版本选择 + 只读 yaml + 「用此 YAML 提交 Task」。
 * 抽屉状态在 URL（`?open=<entry_id>`），刷新 / 分享可复现。
 */
function DeployYamlDrawer({
  entryId,
  onClose,
  onSubmitTask,
}: {
  entryId: string | null
  onClose: () => void
  onSubmitTask: (entryId: string, version: number) => void
}) {
  const detail = useAsync(() => (entryId ? api.getDeployYaml(entryId) : Promise.resolve(null)), [entryId])
  const [version, setVersion] = useState<number | null>(null)
  const [versionData, setVersionData] = useState<DeployYamlVersion | null>(null)
  const [versionError, setVersionError] = useState<ApiErrorBody | null>(null)
  const [loadingVersion, setLoadingVersion] = useState(false)
  const requested = useRef<number | null>(null)
  /** 请求序号：只认最后一次版本请求的响应（防乱序）。 */
  const requestSeq = useRef(0)

  const versions = detail.data?.versions ?? []
  const entry = detail.data?.entry ?? null

  // 目录到达后默认看最新版；条目换了就重新选最新版。
  useEffect(() => {
    setVersion(null)
    setVersionData(null)
    setVersionError(null)
    requested.current = null
    requestSeq.current += 1 // 让上一个条目还在飞的响应作废
  }, [entryId])

  useEffect(() => {
    if (!entry) return
    if (version !== null) return
    const latest = entry.latest_version
    if (latest >= 1) setVersion(latest)
  }, [entry, version])

  useEffect(() => {
    if (!entryId || version === null) return
    if (requested.current === version) return
    requested.current = version
    // 换版本就把旧原文清掉：否则切版本期间会显示**上一个版本**的 yaml（标题却写着新版本号）。
    setVersionData(null)
    setLoadingVersion(true)
    setVersionError(null)
    const token = ++requestSeq.current
    api
      .getDeployYamlVersion(entryId, version)
      .then((v) => {
        // 连点 v1 → v2 → v1 时响应可能乱序：只认最后一次请求。
        if (token === requestSeq.current) setVersionData(v)
      })
      .catch((e: unknown) => {
        if (token === requestSeq.current) setVersionError(toApiError(e))
      })
      .finally(() => {
        if (token === requestSeq.current) setLoadingVersion(false)
      })
  }, [entryId, version])

  const versionOptions = useMemo(
    () => versions.map((v) => ({ value: String(v.version), label: `v${v.version}` })),
    [versions],
  )
  const currentMeta = versions.find((v) => v.version === version) ?? null

  return (
    <Drawer
      open={entryId !== null}
      onClose={onClose}
      size="xl"
      title={entry ? `#${entry.seq} · ${entry.model}` : '部署 YAML 条目'}
      description={
        entry
          ? `${entry.framework} · ${entry.ucm} · ${entry.machine_type} · 共 ${entry.version_count} 版`
          : '加载中…'
      }
      footer={
        entry && version !== null ? (
          <div className="flex w-full items-center gap-2">
            <Button
              variant="primary"
              data-testid="deploy-yaml-submit-task"
              onClick={() => onSubmitTask(entry.id, version)}
            >
              用此 YAML 提交 Task
            </Button>
            <span className="text-2xs text-fg-3">跳到提交页并预填 deploy.input（可继续修改）</span>
          </div>
        ) : undefined
      }
    >
      {detail.error ? <ErrorState error={detail.error} onRetry={detail.reload} /> : null}
      {detail.loading && !detail.data ? <TableSkeleton rows={3} cols={2} /> : null}
      {entry ? (
        <div className="flex flex-col gap-3">
          {versionOptions.length > 0 ? (
            <div className="flex flex-wrap items-center gap-2">
              <Segmented<string>
                ariaLabel="选择 yaml 版本"
                testId="deploy-yaml-version-picker"
                value={String(version ?? entry.latest_version)}
                onChange={(next) => setVersion(Number.parseInt(next, 10))}
                options={versionOptions}
              />
              {currentMeta ? (
                <span className="text-2xs text-fg-3" data-testid="deploy-yaml-version-meta">
                  {currentMeta.note ? `${currentMeta.note} · ` : ''}
                  {formatNumber(currentMeta.size_bytes)} B · sha256 {currentMeta.sha256.slice(0, 12)}… ·{' '}
                  {formatDateTime(currentMeta.created_at)}
                </span>
              ) : null}
            </div>
          ) : null}

          {versionError ? <ErrorState error={versionError} compact /> : null}
          {loadingVersion && !versionData ? <TableSkeleton rows={6} cols={1} /> : null}
          {/* 只渲染「当前选中版本」的原文：版本号必须与选择一致，绝不拿上一版的内容顶替 */}
          {versionData && versionData.version === version && versionData.yaml !== undefined ? (
            <YamlEditor
              value={versionData.yaml}
              aria-label={`v${versionData.version} 部署 yaml`}
              title={`values.yaml（v${versionData.version}）`}
              rows={18}
              readOnly
              testId="deploy-yaml-view"
            />
          ) : null}
        </div>
      ) : null}
    </Drawer>
  )
}
