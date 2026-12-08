import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react'
import { ChevronRight, RefreshCw } from 'lucide-react'
import { api } from '@/api'
import type {
  ApiErrorBody,
  BlockedItem,
  BlockedStatus,
  DeviceView,
  ObserveSourceState,
  ObserveSources,
  PGItem,
  PodGroupsStatus,
  PoolStatus,
  ServiceDetail,
  ServicesStatus,
} from '@/api/types'
import { Badge, Tag } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardBody, CardHeader } from '@/components/ui/card'
import { CopyButton } from '@/components/ui/copy-button'
import { Drawer } from '@/components/ui/drawer'
import { Banner, LoadingBlock } from '@/components/ui/states'
import { Table, TableEmpty, TableWrap, TBody, TD, TH, THead, TR } from '@/components/ui/table'
import { useInterval } from '@/hooks/useInterval'
import { cn, formatClock, truncate } from '@/lib/utils'

/**
 * CodeMirror（约 424KB）只在这个抽屉的「Genet 原始 JSON」里用到，lazy 拆出去——
 * 静态 import 会把它拖进概览页的关键路径（首页每次加载都多背 138KB gz）。
 */
const RawJsonViewer = lazy(() => import('@/components/app/RawJsonViewer'))

/**
 * 资源池面板（观测层前端，概览页「全部 Task」之上的区块）。
 *
 * 数据：/pool /podgroups /services /blocked 四路 30s 轮询（页面不可见自动暂停）；
 * 红线 #14：in-flight 标记——30s 周期内上一轮未完成就跳过，绝不叠请求。
 *
 * 版面（§5 一卡一层）：整块就是**一张卡**——卡头放标题与双源状态，卡内按发丝线分四段
 * （设备 / 队列 / 服务 / 阻塞），不再各段自挂一个带框卡片（那是概览页框中框的最大来源）。
 * 双源状态 = 色点 + 文字；降级说明用左色条 Banner；阻塞条目去嵌套框。
 *
 * 四态（观测指南 §5.3 硬要求）：
 *  - 正常：数字照常；
 *  - 单源降级：只降级对应区块 + 「重试」，另一源数据保持正常并标注「诊断不完整」；
 *  - 陈旧（stale）：卡头「上次快照」角标，数字照常但明确标注非实时；
 *  - 未知值（-1）：渲染 `—`，title 说明来源未提供该口径。
 *
 * 红线：任何降级都**不得**显示 0 卡 /「无服务」/「无阻塞」；空列表区分三种语义
 * （池内无可用节点 / 队列尚未创建 / 当前无服务）分别出文案。
 */

const POOL_POLL_MS = 30_000

/* ================================================================ 降级文案（§5.3 映射，逐字） */

const DEGRADED_TEXT: Record<string, string> = {
  disabled: '未启用观测',
  auth_failed: 'Genet 鉴权失败（检查 API Key）',
  tls_error: 'Genet 证书不受信任（检查 CA 配置）',
  unreachable: 'Genet 不可达',
  schema_error: 'Genet 响应格式异常',
  forbidden: '缺少集群只读权限（检查 RBAC）',
}

function degradedText(source: ObserveSourceState, which: 'genet' | 'k8s'): string {
  const detail = source.detail ?? 'unreachable'
  if (which === 'k8s' && detail === 'unreachable') return '集群观测不可达'
  if (which === 'k8s' && detail === 'disabled') return '未启用观测'
  return DEGRADED_TEXT[detail] ?? `观测不可用（${detail}）`
}

function num(v: number | null | undefined): string {
  // -1 = 未知（后端契约），渲染 `—`，绝不冒充 0（红线 #1）
  if (v == null || v < 0) return '—'
  return String(v)
}

const UNKNOWN_TITLE = '来源未提供该口径（-1），不是 0'

/* ================================================================ 诊断的中文标签 */

const LAYER_LABEL: Record<string, string> = {
  genet_disabled: '平台调度未启用',
  genet_pool: '资源池',
  genet_release: '服务（release）',
  volcano_queue: 'Volcano 队列',
  node_resource: '节点资源',
  pod: 'Pod',
  unknown: '未分类',
}

const KIND_LABEL: Record<string, string> = {
  volcano_disabled: 'Volcano 未启用',
  install_failed: '安装失败',
  release_failed: 'release 失败',
  endpoint_blocked: '端点被阻塞',
  endpoint_not_ready: '端点未就绪',
  image_pull: '镜像拉取失败',
  mount_failed: '挂载失败',
  crash_loop: '反复崩溃',
  insufficient_device: '加速卡不足',
  insufficient_cpu_mem: 'CPU/内存不足',
  taint_or_affinity: '污点/亲和性',
  queue_closed: '队列未开放',
  queue_capability_exceeded: '超出队列配额',
  queue_not_found: '队列不存在',
  pool_empty: '池内无可用节点',
  unclassified: '未归类',
}

/** /blocked 的 layer 排序（与后端 §4.5 同一顺序，前端只做分组展示）。 */
const LAYER_RANK: Record<string, number> = {
  genet_disabled: 0,
  genet_pool: 1,
  genet_release: 2,
  volcano_queue: 3,
  node_resource: 4,
  pod: 5,
  unknown: 6,
}

/* ================================================================ 数据装配 */

interface PoolData {
  pool: PoolStatus
  pgs: PodGroupsStatus | null
  svcs: ServicesStatus | null
  blocked: BlockedStatus | null
}

function usePoolData(refreshKey: number) {
  const [data, setData] = useState<PoolData | null>(null)
  const [error, setError] = useState<ApiErrorBody | null>(null)
  const [loading, setLoading] = useState(true)
  const inflight = useRef(false)
  const [nonce, setNonce] = useState(0)
  const lastRefreshKey = useRef(refreshKey)

  const load = useCallback(() => {
    // 红线 #14：30s 周期内上一轮未完成就跳过（不用 AbortController 叠请求）
    if (inflight.current) return
    inflight.current = true
    setLoading(true)
    void Promise.allSettled([
      api.getPool(),
      api.getPodGroups().catch(() => null),
      api.getServices().catch(() => null),
      api.getBlocked().catch(() => null),
    ]).then(([pool, pgs, svcs, blocked]) => {
      inflight.current = false
      if (pool.status === 'rejected') {
        setError(pool.reason as ApiErrorBody)
        setData(null)
        setLoading(false)
        return
      }
      setError(null)
      setData({ pool: pool.value, pgs: pgs.status === 'fulfilled' ? pgs.value : null, svcs: svcs.status === 'fulfilled' ? svcs.value : null, blocked: blocked.status === 'fulfilled' ? blocked.value : null })
      setLoading(false)
    })
  }, [])

  useEffect(() => {
    load()
  }, [load, nonce])

  // 页头「刷新」带过来的信号：变化才重拉（挂载时 0 → 0 不重复请求）
  useEffect(() => {
    if (refreshKey !== lastRefreshKey.current) {
      lastRefreshKey.current = refreshKey
      setNonce((n) => n + 1)
    }
  }, [refreshKey])

  // 30s 轮询：useInterval 在页面不可见时不发；出错后停掉等手动刷新（与概览页口径一致）
  useInterval(load, error ? null : POOL_POLL_MS)

  return { data, error, loading, reload: () => setNonce((n) => n + 1) }
}

/* ================================================================ 面板 */

export function PoolPanel({ refreshKey = 0 }: { refreshKey?: number }) {
  const { data, error, loading, reload } = usePoolData(refreshKey)
  const [drawer, setDrawer] = useState<string | null>(null)

  if (loading && !data) {
    return (
      <Card aria-label="资源池" data-testid="pool-panel">
        <LoadingBlock label="加载资源池…" />
      </Card>
    )
  }
  if (error) {
    return (
      <Card aria-label="资源池" data-testid="pool-panel">
        <CardBody className="flex flex-wrap items-center gap-2 text-sm text-fg-2">
          <span>资源池观测不可用：{error.message}</span>
          <Button size="sm" variant="secondary" icon={<RefreshCw className="size-4" aria-hidden />} onClick={reload}>
            重试
          </Button>
        </CardBody>
      </Card>
    )
  }
  if (!data) return null

  const { pool, svcs, blocked } = data
  const sources = pool.sources
  const genetDown = !sources.genet.available
  const k8sDown = !sources.k8s.available
  const stale = sources.genet.stale || sources.k8s.stale

  return (
    <Card aria-label="资源池" data-testid="pool-panel">
      {/* 卡头：标题 + 双源状态（色点+文字）+ stale 角标 / 重试 */}
      <CardHeader
        title="资源池"
        sub={
          <span className="flex flex-wrap items-center gap-x-4 gap-y-1" data-testid="pool-sources">
            <SourceState name="Genet" state={sources.genet} which="genet" />
            <SourceState name="集群" state={sources.k8s} which="k8s" />
          </span>
        }
        actions={
          <>
            {stale ? (
              <span className="text-xs tabular-nums text-fg-3" data-testid="pool-stale" title="快照缓存未在新鲜窗口内刷新">
                上次快照 {pool.generated_at ? formatClock(pool.generated_at) : '—'}（非实时）
              </span>
            ) : null}
            {genetDown || k8sDown ? (
              <Button size="sm" variant="secondary" icon={<RefreshCw className="size-3.5" aria-hidden />} onClick={reload}>
                重试
              </Button>
            ) : null}
          </>
        }
      />

      <CardBody className="flex flex-col p-0">
        <DegradedBanners sources={sources} />

        <DeviceSection
          devices={pool.pool.devices}
          devicesKnown={pool.pool.devices_known}
          genetAvailable={sources.genet.available}
          selectorWarning={pool.pool.nodes?.selector_warning}
        />

        <div className="border-t border-line-soft">
          <QueueSection pool={pool} />
        </div>

        <div className="border-t border-line-soft">
          <ServiceSection svcs={svcs} pool={pool} onOpen={setDrawer} />
        </div>

        <div className="border-t border-line-soft">
          <BlockedSection blocked={blocked} sources={sources} />
        </div>
      </CardBody>

      {drawer ? <ServiceDrawer name={drawer} onClose={() => setDrawer(null)} /> : null}
    </Card>
  )
}

/* ================================================================ 双源状态与降级横幅 */

/** 双源状态 = 色点 + 文字（源可用性是状态，不是徽章；长文本进胶囊会变成一行大色块） */
function SourceState({ name, state, which }: { name: string; state: ObserveSourceState; which: 'genet' | 'k8s' }) {
  const ok = state.available
  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-fg-2" title={ok ? undefined : degradedText(state, which)}>
      <span className={cn('size-1.5 shrink-0 rounded-full', ok ? 'bg-success' : 'bg-warn')} aria-hidden />
      {name}
      {ok ? '正常' : '不可用'}
    </span>
  )
}

function DegradedBanners({ sources }: { sources: ObserveSources }) {
  const genetDown = !sources.genet.available
  const k8sDown = !sources.k8s.available
  if (!genetDown && !k8sDown) return null

  const genetText = degradedText(sources.genet, 'genet')
  const k8sText = degradedText(sources.k8s, 'k8s')
  if (genetDown && k8sDown) {
    return (
      <div className="px-5 pb-1 pt-4">
        <Banner tone="err" role="alert" title="观测不可用" data-testid="pool-degraded">
          {genetText}；{k8sText}。卡数、服务清单、阻塞原因都来自这两个源——当前给出的是「未知」，不是 0。
        </Banner>
      </div>
    )
  }
  if (genetDown) {
    return (
      <div className="px-5 pb-1 pt-4">
        <Banner tone="warn" title={`Genet 观测不可用——${genetText}`} data-testid="pool-degraded">
          配额、服务清单来自 Genet，本区块按「未知（—）」渲染（诊断不完整）；集群侧数字仍在，照常显示。
        </Banner>
      </div>
    )
  }
  return (
    <div className="px-5 pb-1 pt-4">
      <Banner tone="warn" title={`集群观测不可用——${k8sText}`} data-testid="pool-degraded">
        实际可调度余量与阻塞证据来自集群侧（诊断不完整）；Genet 数字仍在，照常显示。
      </Banner>
    </div>
  )
}

/* ================================================================ 设备口径（无框瓦片） */

function DeviceSection({
  devices,
  devicesKnown,
  genetAvailable,
  selectorWarning,
}: {
  devices: DeviceView[]
  devicesKnown: boolean
  genetAvailable: boolean
  /** 未配置池节点 selector（自动识别在生效）时的提示：紧贴设备瓦片展示——
   * 埋在折叠的「调度器与池节点」里等于没人看见（issue #247：mismatch 标红了
   * 数字却没给原因）。 */
  selectorWarning?: string
}) {
  if (!devicesKnown) {
    // 红线：不出现「0 卡」。区分两种语义。
    return (
      <div className="px-5 py-4">
        <p data-testid="pool-devices-empty" className="text-sm text-fg-3">
          {genetAvailable ? '池内暂无设备口径（池空或队列尚未创建）' : '设备口径不可用（Genet 降级，未知 ≠ 0）'}
        </p>
      </div>
    )
  }
  return (
    <div className="px-5 py-4">
      {selectorWarning ? (
        <Banner tone="warn" title="池节点 selector 未配置，自动识别在生效" data-testid="pool-selector-warning">
          {selectorWarning}
        </Banner>
      ) : null}
      <div className={selectorWarning ? 'mt-3 grid grid-cols-[repeat(auto-fit,minmax(300px,1fr))] gap-x-6 gap-y-4' : 'grid grid-cols-[repeat(auto-fit,minmax(300px,1fr))] gap-x-6 gap-y-4'} aria-label="设备口径">
        {devices.map((d) => (
          <DeviceTile key={d.type} device={d} />
        ))}
      </div>
    </div>
  )
}

/**
 * 容量环（用户裁决 2026-12-01：「可用资源数」用饼图承载）：
 *
 * 环 = 已分配 / 物理的占比（单口径，§2.7 两个口径不得合并——分母只取物理）；
 * 环心 = 可调度（平台的可用数）。三条硬约束：
 *  - 红线 #1：未知（-1）**不画环**——饼图会把未知渲染成 0%，与「未知 ≠ 0」冲突；退回纯文字瓦片；
 *  - 超用封顶 100%（>100% 画不出），由「超用」徽标单独表达；
 *  - 手写 SVG（stroke-dasharray），不为此引图表依赖。
 */
function CapacityRing({ device: d }: { device: DeviceView }) {
  if (d.allocated < 0 || d.physical <= 0) {
    // 占位保持瓦片文字列对齐（同类池整体降级时全部无环，视觉一致）
    return <div className="size-16 shrink-0" aria-hidden />
  }
  const over = d.allocated > d.physical
  const ratio = Math.min(d.allocated / d.physical, 1)
  const R = 26
  const C = 2 * Math.PI * R
  return (
    <div className="relative size-16 shrink-0">
      <svg viewBox="0 0 64 64" className="size-16" role="img" aria-label={`${d.short} 已分配 ${d.allocated}/${d.physical}${over ? '，超用' : ''}`}>
        <circle cx="32" cy="32" r={R} fill="none" strokeWidth="6" className="stroke-line-soft" />
        <circle
          cx="32"
          cy="32"
          r={R}
          fill="none"
          strokeWidth="6"
          strokeLinecap="round"
          className={over ? 'stroke-danger' : 'stroke-fg-2'}
          strokeDasharray={`${(C * ratio).toFixed(1)} ${C.toFixed(1)}`}
          transform="rotate(-90 32 32)"
        />
      </svg>
      <div className="absolute inset-0 flex flex-col items-center justify-center gap-0.5">
        <span className="text-lg font-semibold leading-none tabular-nums text-fg" title={d.schedulable < 0 ? UNKNOWN_TITLE : undefined}>
          {num(d.schedulable)}
        </span>
        <span className="text-2xs leading-none text-fg-3">可用</span>
      </div>
    </div>
  )
}

function DeviceTile({ device: d }: { device: DeviceView }) {
  const mismatchTip = d.mismatch ? `Genet physical=${d.physical}，K8s Σ allocatable 不一致（两个口径都保留，不自动选边）` : undefined
  return (
    <div data-testid={`pool-device-${d.short}`} className="flex min-w-0 items-center gap-4">
      <CapacityRing device={d} />
      <div className="flex min-w-0 flex-col gap-1.5">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="min-w-0 truncate text-xs font-medium text-fg-3">{d.short}</span>
          {d.is_share ? <Tag mono>份额</Tag> : null}
          {d.mismatch ? (
            <span title={mismatchTip} className="text-2xs text-warn-text" data-testid="pool-mismatch">
              口径不一致
            </span>
          ) : null}
          {d.overused ? <Badge tone="err">超用</Badge> : null}
        </div>
        <div className="flex flex-wrap items-baseline gap-x-1.5">
          <span className="text-xl font-semibold leading-none tabular-nums tracking-tight text-fg sm:text-2xl" title={UNKNOWN_TITLE}>
            {num(d.allocated)}
          </span>
          <span className="text-xs text-fg-3">/</span>
          <span className="text-base tabular-nums text-fg-2" title={UNKNOWN_TITLE}>
            {num(d.physical)}
          </span>
          <span className="text-2xs text-fg-3">已分配 / 物理</span>
        </div>
        <p className="text-xs tabular-nums text-fg-3">
          配额 <span title={UNKNOWN_TITLE}>{num(d.quota)}</span>
          <span className="mx-1.5" aria-hidden>
            ·
          </span>
          可调度{' '}
          <span title={UNKNOWN_TITLE} data-testid={d.schedulable < 0 ? 'pool-unknown-value' : undefined}>
            {num(d.schedulable)}
          </span>
        </p>
      </div>
    </div>
  )
}

/* ================================================================ 队列（两个口径分列，§2.7） */

function QueueSection({ pool }: { pool: PoolStatus }) {
  const p = pool.pool
  const genetDown = !pool.sources.genet.available
  const k8sDown = !pool.sources.k8s.available
  const counts = [
    { label: '运行', genet: p.workloads.genet.running, k8s: p.workloads.k8s.running },
    { label: '排队（inqueue）', genet: p.workloads.genet.inqueue, k8s: p.workloads.k8s.inqueue },
    { label: '等待（pending）', genet: p.workloads.genet.pending, k8s: p.workloads.k8s.pending },
    { label: '未知', genet: p.workloads.genet.unknown, k8s: p.workloads.k8s.unknown },
  ]
  const diff = p.workloads.genet.inqueue + p.workloads.genet.pending - (p.workloads.k8s.inqueue + p.workloads.k8s.pending)
  const known = genetDown || k8sDown ? false : p.workloads.genet.inqueue >= 0 && p.workloads.k8s.inqueue >= 0

  return (
    <>
      {/* 空语义横幅（红线）：折叠时也保持可见 */}
      {!k8sDown && p.nodes.total === 0 ? (
        <Banner tone="warn" title="池内无可用节点" data-testid="pool-empty-nodes">
          K8s 池节点为 0（selector「{p.nodes.selector || '自动识别'}」没有圈到带加速卡的节点）——设备与负载按「未知（—）」渲染，不当作 0。
        </Banner>
      ) : null}
      {!genetDown && p.queue_present === false ? (
        <Banner tone="warn" title="队列尚未创建">
          池 {p.type || '—'} 暂无队列 {p.queue}（平台尚未创建）——不是空闲。
        </Banner>
      ) : null}

      {/* 队列区默认折叠：摘要行带队列名 / 状态 / 调度器 / 节点数 */}
      <details data-testid="pool-queue" className="group px-5 py-1">
        <summary data-testid="pool-queue-toggle" className="flex h-9 cursor-pointer list-none flex-wrap items-center gap-2 text-sm [&::-webkit-details-marker]:hidden">
          <ChevronRight className="size-3.5 text-fg-3 transition-transform group-open:rotate-90" aria-hidden />
          <span className="font-medium text-fg-2">队列</span>
          <span className="font-mono text-xs text-fg-2" data-testid="pool-queue-name">
            {genetDown ? '口径不可用' : p.queue_present === false ? `${p.queue} 尚未创建` : `${p.queue || '—'} · ${p.queue_state || '—'}`}
          </span>
          <span className="text-xs text-fg-3">调度器 {p.scheduler || '—'}</span>
          <span className="text-xs tabular-nums text-fg-3">节点 {num(p.nodes.ready)}/{num(p.nodes.total)}</span>
          {p.overused ? <Badge tone="err">超用</Badge> : null}
        </summary>

      {/* 左：workload 双口径（口径含义放列头 tooltip）；右：调度器与池节点明细 */}
      <div className="grid gap-x-10 gap-y-4 pb-3 md:grid-cols-2">
        <div className="min-w-0">
        <div className="mb-1 text-xs font-medium text-fg-3">workload 口径</div>
        <div className="flex items-baseline border-b border-line-soft pb-1 text-xs" role="row" aria-label="workload 双口径">
          <span className="flex-1 text-fg-3" title="Genet 口径 = 队列整体；集群口径 = 本池 PodGroup（按池队列过滤）——两个数不得合并">
            口径
          </span>
          <span className="w-16 text-right text-fg-3" title="Genet 口径 = 队列整体（Volcano 队列视角）">
            Genet
          </span>
          <span className="w-20 text-right text-fg-3" title="集群口径 = 本池 PodGroup（按池队列过滤）">
            集群
          </span>
        </div>
        <div className="tabular-nums">
          {counts.map((c) => (
            <div key={c.label} className="flex items-baseline py-0.5 text-xs">
              <span className="flex-1 text-fg-2">{c.label}</span>
              <span className="w-16 text-right text-fg" title={c.genet < 0 ? UNKNOWN_TITLE : undefined}>
                {num(c.genet)}
              </span>
              <span className="w-20 text-right text-fg" title={c.k8s < 0 ? UNKNOWN_TITLE : undefined}>
                {num(c.k8s)}
              </span>
            </div>
          ))}
        </div>
          {known && diff !== 0 ? (
            <p className="mt-2 text-2xs text-fg-3" data-testid="pool-workload-diff">
              两侧相差 {Math.abs(diff)}——口径不同属正常，长期不为 0 值得看一眼。
            </p>
          ) : null}
        </div>

        <div className="min-w-0">
          <div className="mb-1 text-xs font-medium text-fg-3">调度器与池节点</div>
          <dl className="flex flex-col gap-1 text-xs">
            <div className="flex items-baseline gap-3">
              <dt className="w-20 shrink-0 text-fg-3">调度器</dt>
              <dd className="min-w-0 text-fg-2">{p.scheduler || '—'}</dd>
            </div>
            <div className="flex items-baseline gap-3">
              <dt className="w-20 shrink-0 text-fg-3">池节点</dt>
              <dd className="min-w-0 tabular-nums text-fg-2">
                {num(p.nodes.ready)}/{num(p.nodes.total)} ready
              </dd>
            </div>
            {p.nodes.names?.length ? (
              <div className="flex items-baseline gap-3">
                <dt className="w-20 shrink-0 text-fg-3">节点名</dt>
                <dd className="min-w-0 break-all font-mono text-xs leading-5 text-fg-3">{p.nodes.names.join(', ')}</dd>
              </div>
            ) : null}
          </dl>
        </div>
        </div>
      </details>
    </>
  )
}

/* ================================================================ 服务表 */

function ServiceSection({
  svcs,
  pool,
  onOpen,
}: {
  svcs: ServicesStatus | null
  pool: PoolStatus
  onOpen: (name: string) => void
}) {
  const genetDown = !pool.sources.genet.available
  const items = svcs?.items ?? []

  return (
    <div data-testid="pool-services">
      <details className="group px-5 py-1">
        <summary data-testid="pool-services-toggle" className="flex h-9 cursor-pointer list-none flex-wrap items-center gap-2 text-sm [&::-webkit-details-marker]:hidden">
          <ChevronRight className="size-3.5 text-fg-3 transition-transform group-open:rotate-90" aria-hidden />
          <span className="font-medium text-fg-2">服务</span>
          {genetDown ? (
            <span className="text-xs text-fg-3">服务清单来自 Genet，当前不可用（未知 ≠ 有服务）——集群侧的 Pod / 事件仍在阻塞面板里照常给出</span>
          ) : svcs && svcs.summary.total === 0 ? (
            <span className="text-xs text-fg-3">当前无服务（Genet 清单为空）</span>
          ) : svcs && svcs.summary.total >= 0 ? (
            <span className="text-xs tabular-nums text-fg-3">
              共 {svcs.summary.total} · 就绪 {svcs.summary.ready} · 阻塞 {svcs.summary.blocked}
              {svcs.summary.unknown > 0 ? ` · 未知 ${svcs.summary.unknown}` : ''}
            </span>
          ) : (
            <span className="text-xs text-fg-3">计数不可用（Genet 降级，未知 ≠ 无服务）</span>
          )}
        </summary>
        <div className="pb-3">
          <TableWrap>
          <Table>
            <THead>
              <TR className="hover:bg-transparent">
                <TH>名称</TH>
                <TH>命名空间</TH>
                <TH>状态</TH>
                <TH>端点</TH>
                <TH>Pod（就绪/总数）</TH>
                <TH>阻塞层</TH>
                <TH>阻塞原因</TH>
                <TH>归属</TH>
                <TH>
                  <span className="sr-only">打开</span>
                </TH>
              </TR>
            </THead>
            <TBody>
              {items.length === 0 ? (
                <TableEmpty colSpan={9}>
                  {svcs && svcs.summary.total === 0 ? '当前无服务（Genet 清单为空）' : '服务清单不可用'}
                </TableEmpty>
              ) : (
                items.map((s) => (
                  <TR
                    key={s.name}
                    data-testid="pool-service-row"
                    className="cursor-pointer"
                    onClick={() => onOpen(s.name)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault()
                        onOpen(s.name)
                      }
                    }}
                    tabIndex={0}
                    aria-label={`查看服务 ${s.name} 详情`}
                  >
                    <TD className="font-mono text-fg">{truncate(s.name, 28)}</TD>
                    <TD>{s.namespace || '—'}</TD>
                    <TD>
                      <span className="text-xs text-fg-2">{s.status || '—'}</span>
                    </TD>
                    <TD>
                      <span
                        className={cn('text-xs', s.endpoint?.status === 'ready' ? 'text-fg-2' : 'text-warn-text')}
                        title={s.endpoint?.message || s.endpoint?.url || ''}
                      >
                        {s.endpoint?.status || '—'}
                      </span>
                    </TD>
                    <TD className="tabular-nums">
                      {s.pods.filter((p) => p.ready).length}/{s.pods.length}
                    </TD>
                    <TD>
                      {s.blocked ? (
                        <Badge tone="warn" data-testid="pool-blocked-badge">
                          {LAYER_LABEL[s.blocked.layer] ?? s.blocked.layer}
                        </Badge>
                      ) : (
                        <span className="text-xs text-fg-3">—</span>
                      )}
                    </TD>
                    <TD className="max-w-56">
                      <span className="block truncate font-mono text-xs text-fg-2" title={s.blocked?.reason || ''}>
                        {s.blocked?.reason || '—'}
                      </span>
                    </TD>
                    <TD>
                      {s.owned_by === 'argus' ? (
                        <span className="inline-flex items-center gap-1.5 text-xs text-fg-2">
                          <span className="size-1.5 shrink-0 rounded-full bg-primary" aria-hidden />
                          Argus
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1.5 text-xs text-fg-3">
                          <span className="size-1.5 shrink-0 rounded-full bg-fg-3" aria-hidden />
                          外部
                        </span>
                      )}
                    </TD>
                    <TD className="text-fg-3">
                      <ChevronRight className="size-4" aria-hidden />
                    </TD>
                  </TR>
                ))
              )}
            </TBody>
          </Table>
        </TableWrap>
        </div>
      </details>
    </div>
  )
}

/* ================================================================ 阻塞面板 */

function BlockedSection({ blocked, sources }: { blocked: BlockedStatus | null; sources: ObserveSources }) {
  const items = blocked?.items ?? []
  const groups = new Map<string, BlockedItem[]>()
  for (const item of items) {
    const list = groups.get(item.layer) ?? []
    list.push(item)
    groups.set(item.layer, list)
  }
  const ordered = [...groups.entries()].sort((a, b) => (LAYER_RANK[a[0]] ?? 99) - (LAYER_RANK[b[0]] ?? 99))
  const anyDown = !sources.genet.available || !sources.k8s.available

  return (
    <div data-testid="pool-blocked">
      <details className="group px-5 py-1">
        <summary data-testid="pool-blocked-toggle" className="flex h-9 cursor-pointer list-none flex-wrap items-center gap-2 text-sm [&::-webkit-details-marker]:hidden">
          <ChevronRight className="size-3.5 text-fg-3 transition-transform group-open:rotate-90" aria-hidden />
          <span className="font-medium text-fg-2">阻塞</span>
          {anyDown ? (
            <span className="text-xs text-fg-3">阻塞结论不可用（观测降级，未知 ≠ 无阻塞）</span>
          ) : items.length > 0 ? (
            <span className="text-xs tabular-nums text-fg-3">{items.length} 条 · 证据为原文</span>
          ) : (
            <span className="text-xs text-fg-3">当前无阻塞</span>
          )}
        </summary>
        {items.length > 0 ? (
        <div className="divide-y divide-line-soft">
          {ordered.map(([layer, list]) => (
            <details key={layer} className="group" open={ordered.length <= 3}>
              <summary className="flex h-9 cursor-pointer list-none flex-wrap items-center gap-2 text-sm [&::-webkit-details-marker]:hidden">
                <ChevronRight className="size-3.5 text-fg-3 transition-transform group-open:rotate-90" aria-hidden />
                <span className="font-medium text-fg-2">{LAYER_LABEL[layer] ?? layer}</span>
                <span className="text-xs tabular-nums text-fg-3">{list.length}</span>
              </summary>
              <div className="flex flex-col gap-3 pb-3 sm:pl-6">
                {list.map((item) => (
                  <BlockedRow key={`${item.subject}/${item.kind}/${item.namespace ?? ''}`} item={item} />
                ))}
              </div>
            </details>
          ))}
        </div>
        ) : null}
      </details>
    </div>
  )
}

function BlockedRow({ item }: { item: BlockedItem }) {
  return (
    // 条目 = 左色条 + 内容（阻塞是注意态，但不套框——框中框是脏的最大来源）
    <div data-testid="pool-blocked-item" className="border-l-[3px] border-warn py-0.5 pl-3">
      <div className="flex flex-wrap items-center gap-2">
        <Badge tone="warn">{KIND_LABEL[item.kind] ?? item.kind}</Badge>
        {item.subject ? <span className="font-mono text-xs text-fg">{item.subject}</span> : <span className="text-xs text-fg-3">（池级）</span>}
        {item.namespace ? <span className="text-xs text-fg-3">{item.namespace}</span> : null}
        <span className="ml-auto">
          <CopyButton value={JSON.stringify(item.blocked, null, 2)} label="复制诊断 JSON" copiedLabel="已复制诊断 JSON" />
        </span>
      </div>
      <p className="mt-1 break-all font-mono text-xs leading-5 text-fg-2">{item.blocked.reason || '（无原文）'}</p>
      {item.blocked.hint ? <p className="mt-0.5 text-xs text-fg-3">{item.blocked.hint}</p> : null}
      {item.blocked.evidence.length > 0 ? (
        <details className="group mt-1">
          <summary
            className="inline-flex h-8 cursor-pointer list-none items-center gap-1 text-xs text-fg-3 hover:text-fg-2 [&::-webkit-details-marker]:hidden"
            data-testid="pool-evidence-toggle"
          >
            <ChevronRight className="size-3.5 transition-transform group-open:rotate-90" aria-hidden />
            证据 {item.blocked.evidence.length} 条（原文）
          </summary>
          <ul className="mt-1 flex flex-col gap-1" data-testid="pool-evidence">
            {item.blocked.evidence.map((e, i) => (
              <li key={i} className="font-mono text-xs leading-5 text-fg-3">
                <span className="text-fg-2">[{e.source}]</span>
                {e.at ? <span className="ml-1.5">{formatClock(e.at)}</span> : null}
                <span className="ml-1.5 break-all">{e.text}</span>
              </li>
            ))}
          </ul>
        </details>
      ) : null}
    </div>
  )
}

/* ================================================================ 服务详情抽屉 */

function ServiceDrawer({ name, onClose }: { name: string; onClose: () => void }) {
  const [detail, setDetail] = useState<ServiceDetail | null>(null)
  const [error, setError] = useState<ApiErrorBody | null>(null)
  const [loading, setLoading] = useState(true)
  /** 「Genet 原始 JSON」是否展开：展开才挂 lazy 的 CodeMirror */
  const [rawOpen, setRawOpen] = useState(false)

  useEffect(() => {
    let alive = true
    setLoading(true)
    setError(null)
    api
      .getService(name)
      .then(
        (d) => {
          if (alive) {
            setDetail(d)
            setLoading(false)
          }
        },
        (err: unknown) => {
          if (alive) {
            setError(err as ApiErrorBody)
            setLoading(false)
          }
        },
      )
    return () => {
      alive = false
    }
  }, [name])

  return (
    <Drawer
      open
      onClose={onClose}
      size="lg"
      title={<span className="font-mono">{name}</span>}
      description={detail ? `${detail.namespace} · ${detail.status || '—'} · ${detail.model || ''}` : undefined}
    >
      {loading ? <LoadingBlock /> : null}
      {!loading && error ? (
        <Banner tone="err" role="alert" title={error.code === 'NOT_FOUND' ? '服务不存在' : '详情加载失败'}>
          {error.message}
        </Banner>
      ) : null}
      {detail ? (
        <div className="flex flex-col gap-4" data-testid="pool-drawer">
          {detail.blocked ? (
            <div>
              <h4 className="mb-1 text-xs font-medium text-fg-3">阻塞诊断</h4>
              <BlockedRow item={{ layer: detail.blocked.layer, kind: detail.blocked.kind, subject: detail.name, namespace: detail.namespace, task_id: detail.task_id ?? '', blocked: detail.blocked }} />
            </div>
          ) : null}

          {detail.pods.length > 0 ? (
            <div>
              <h4 className="mb-1 text-xs font-medium text-fg-3">
                Pod（就绪/总数 {detail.pods.filter((p) => p.ready).length}/{detail.pods.length}）
              </h4>
              <TableWrap>
                <Table>
                  <THead>
                    <TR className="hover:bg-transparent">
                      <TH>名称</TH>
                      <TH>节点</TH>
                      <TH>相位</TH>
                      <TH>等待原因</TH>
                    </TR>
                  </THead>
                  <TBody>
                    {detail.pods.map((p) => (
                      <TR key={p.name}>
                        <TD className="font-mono text-xs">{truncate(p.name, 32)}</TD>
                        <TD className="text-xs">{p.node || '未调度'}</TD>
                        <TD className="text-xs">{p.phase || '—'}</TD>
                        <TD className="text-xs">{p.waiting_reason || '—'}</TD>
                      </TR>
                    ))}
                  </TBody>
                </Table>
              </TableWrap>
            </div>
          ) : null}

          {detail.podgroups.length > 0 ? (
            <div>
              <h4 className="mb-1 text-xs font-medium text-fg-3">PodGroup conditions（原文）</h4>
              <TableWrap>
                <Table>
                  <THead>
                    <TR className="hover:bg-transparent">
                      <TH>type</TH>
                      <TH>status</TH>
                      <TH>message</TH>
                      <TH>时间</TH>
                    </TR>
                  </THead>
                  <TBody>
                    {detail.podgroups.flatMap((pg: PGItem) =>
                      (pg.conditions ?? []).map((c, i) => (
                        <TR key={`${pg.name}/${i}`}>
                          <TD className="text-xs">{c.type}</TD>
                          <TD className="text-xs">{c.status}</TD>
                          <TD className="max-w-72 break-all font-mono text-xs leading-5 text-fg-2">{c.message || c.reason || '—'}</TD>
                          <TD className="whitespace-nowrap text-xs text-fg-3">{c.last_transition_time ? formatClock(c.last_transition_time) : '—'}</TD>
                        </TR>
                      )),
                    )}
                  </TBody>
                </Table>
              </TableWrap>
            </div>
          ) : null}

          {detail.events.length > 0 ? (
            <div>
              <h4 className="mb-1 text-xs font-medium text-fg-3">K8s 事件（白名单内）</h4>
              <ul className="flex flex-col divide-y divide-line-soft">
                {detail.events.map((e, i) => (
                  <li key={i} className="border-l-[3px] border-warn py-1 pl-3">
                    <div className="flex flex-wrap items-center gap-2 text-xs text-fg-3">
                      <Badge tone="warn">{e.reason}</Badge>
                      <span className="font-mono">{e.object}</span>
                      {e.count ? <span>×{e.count}</span> : null}
                      {e.last_time ? <span>{formatClock(e.last_time)}</span> : null}
                    </div>
                    <p className="mt-0.5 break-all font-mono text-xs leading-5 text-fg-2">{e.message}</p>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          {detail.failure_message ? (
            <div>
              <h4 className="mb-1 text-xs font-medium text-fg-3">安装失败原因（Genet 操作历史，helm 原文）</h4>
              <pre className="max-h-48 overflow-auto rounded-md bg-surface-2 px-3 py-2 font-mono text-xs leading-5 text-fg-2">
                {detail.failure_message}
              </pre>
            </div>
          ) : null}

          {detail.raw != null ? (
            /* 展开时才挂 CodeMirror（lazy chunk）：抽屉打开本身不该触发 424KB 的下载 */
            <details onToggle={(event) => setRawOpen(event.currentTarget.open)}>
              <summary className="inline-flex h-8 cursor-pointer list-none items-center gap-1 text-xs text-fg-3 hover:text-fg-2 [&::-webkit-details-marker]:hidden">
                <ChevronRight className="size-3.5 transition-transform group-open:rotate-90" aria-hidden />
                Genet 原始 JSON
              </summary>
              {rawOpen ? (
                <div className="mt-2 overflow-hidden rounded-md" data-testid="pool-drawer-raw">
                  <Suspense
                    fallback={
                      <pre className="max-h-48 overflow-auto rounded-md bg-surface-2 px-3 py-2 font-mono text-xs leading-5 text-fg-2">
                        {JSON.stringify(detail.raw, null, 2)}
                      </pre>
                    }
                  >
                    <RawJsonViewer value={JSON.stringify(detail.raw, null, 2)} />
                  </Suspense>
                </div>
              ) : null}
            </details>
          ) : null}
        </div>
      ) : null}
    </Drawer>
  )
}
