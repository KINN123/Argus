import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, Download, Loader2 } from 'lucide-react'
import { api, isApiClientError } from '@/api'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, DeployLogEntry, DeployLogs, DeployPod } from '@/api/types'
import { LogToolbar } from '@/components/app/LogToolbar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog } from '@/components/ui/dialog'
import { Banner, EmptyState, ErrorState } from '@/components/ui/states'
import { useFollowScroll } from '@/hooks/useFollowScroll'
import { LOG_POLL_INTERVAL_MS } from '@/hooks/useLogTail'
import { formatBytes, saveBlob } from '@/lib/download'
import { stripErrorCodePrefix } from '@/lib/error-format'
import { logMarkerTone } from '@/lib/log-markers'
import { isTqdmProgressLine, splitLogLines } from '@/lib/log-text'
import { cn } from '@/lib/utils'

/**
 * Deploy Pod 日志面板（契约 v2：`GET /tasks/{id}/deploy/logs`，07 §5.1「部署 Pod 日志在 deploy 节点下按 Pod 分页签」）。
 *
 * `?pod=` 可选：单 Pod 直接服务、多 Pod 必选（缺了 409 `pod_ambiguous`，不存在的 pod 404），
 * `offset` 只作用于该 Pod 的日志流，`tail_lines` 与 `offset` 二选一；
 * `pods[]` / `gaps[]` 每次返回全部 Pod（用来渲染页签）。
 *
 * 三条必须守住的语义：
 *  1. 一个部署可能多个 Pod：**按 Pod 分页签，不合并**；
 *  2. `gaps[]` 是事实缺口（Pod 重启 / 回收），要在时间轴上**显式插一条**「此处不连续」；
 *  3. `pods=[]` 时**不发日志请求**：排队中就说排队，已回收 / 外接模式就说原因。
 *
 * 运行中（`live`）按 `offset` 游标轮询、**追加**新 entry；Task 终态后停止轮询并标注
 * 「Task 已结束，日志不再更新」。轮询用递归 `setTimeout`，同一时刻只有一次在飞，
 * 切 Pod / 切页签 / 卸载都会清掉。
 */

/** 深色终端里按行着色：错误红、告警/重启琥珀、成功绿，时间戳稍亮。 */
function lineClass(line: string): string {
  if (/\b(ERROR|FATAL|panic|OOMKilled)\b/i.test(line)) return 'text-log-error'
  if (/\b(WARN|WARNING|restart|timeout|retry)\b/i.test(line)) return 'text-log-warn'
  if (/\b(ready|listening|succeeded|recovered)\b/i.test(line)) return 'text-log-ok'
  if (/^\d{2}:\d{2}:\d{2}/.test(line)) return 'text-log-time'
  return 'text-log-muted'
}

/** gap 的时间戳只显示到秒，省得一行被塞满。 */
function formatGapTime(value: string): string {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleTimeString('zh-CN', { hour12: false })
}

function LogBlock({ entry }: { entry: DeployLogEntry }) {
  return (
    <pre className="min-w-full font-mono text-xs leading-[22px]">
      {splitLogLines(entry.text).map((line, index) => {
        // 与 LogViewer 同一套语义：标记行是分隔条，不是正文；内容原样保留。
        const markerTone = logMarkerTone(line)
        return (
          <span
            key={`${entry.pod}-${entry.offset}-${index}`}
            data-testid={markerTone ? 'log-marker' : 'deploy-log-line'}
            data-marker-tone={markerTone ?? undefined}
            data-log-progress={isTqdmProgressLine(line) ? 'tqdm' : undefined}
            className={cn(
              'block w-max min-w-full whitespace-pre',
              markerTone
                ? cn(
                    // 分隔行：黄/红字 + 上下发丝线；不染底不加圆角（黑底上的圆角色块像不可点的告警卡）
                    'my-1 border-y border-white/10 py-0.5 text-center text-xs',
                    markerTone === 'warn' && 'text-log-warn',
                    markerTone === 'danger' && 'text-log-error',
                    markerTone === 'neutral' && 'text-log-muted',
                  )
                : lineClass(line),
            )}
          >
            {line}
          </span>
        )
      })}
    </pre>
  )
}

/** 已消费到的行号（下一页 / 下一轮轮询的游标） */
function cursorOf(entries: DeployLogEntry[]): number {
  return entries.reduce((max, entry) => Math.max(max, entry.offset + entry.line_count), 0)
}

/** 追加去重：`pod + offset` 是这条 entry 的身份 */
function appendEntries(previous: DeployLogEntry[], next: DeployLogEntry[]): DeployLogEntry[] {
  const seen = new Set(previous.map((entry) => `${entry.pod}:${entry.offset}`))
  return [...previous, ...next.filter((entry) => !seen.has(`${entry.pod}:${entry.offset}`))]
}

interface DeployLogView {
  task_id: string
  entries: DeployLogEntry[]
  gaps: DeployLogs['gaps']
  truncated: boolean
  next_offset: number
}

function toView(data: DeployLogs): DeployLogView {
  return {
    task_id: data.task_id,
    entries: data.entries,
    gaps: data.gaps,
    truncated: data.truncated,
    next_offset: data.next_offset,
  }
}

export interface DeployLogsPanelProps {
  taskId: string
  /** attempt 序号；缺省取最新 attempt（`?attempt=`） */
  attempt?: number
  /** `GET /tasks/{id}/deploy` 的 `deploy.phase`：pods 为空时用它判断"排队中"还是"已回收" */
  deployState: string | null
  /** `GET /tasks/{id}/deploy` 的 pods：有 Pod 才请求日志端点 */
  pods: DeployPod[]
  /** Task 是否仍在运行：运行中才轮询（终态停止，避免长尾请求） */
  live?: boolean
  /** 受控的当前 Pod（Pod 拓扑表点某一行时由外部切换） */
  pod?: string | null
  /** 切 Pod 时通知外部（表格高亮 / 滚动定位） */
  onPodChange?: (name: string) => void
}

export function DeployLogsPanel({
  taskId,
  attempt,
  deployState,
  pods,
  live = false,
  pod: podProp = null,
  onPodChange,
}: DeployLogsPanelProps) {
  const [pod, setPod] = useState<string | null>(null)
  const [tailLatest, setTailLatest] = useState(false)
  const [data, setData] = useState<DeployLogView | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<ApiErrorBody | null>(null)
  const [loadingMore, setLoadingMore] = useState(false)
  const [moreError, setMoreError] = useState<string | null>(null)
  const [appended, setAppended] = useState(0)
  const [lastUpdatedAt, setLastUpdatedAt] = useState<number | null>(null)
  const [reloadToken, setReloadToken] = useState(0)
  /** 多容器 Pod 的容器页签（落盘文件名是 `<pod>.<container>.log`） */
  const [container, setContainer] = useState<string | null>(null)
  const [downloading, setDownloading] = useState(false)
  const [downloadNotice, setDownloadNotice] = useState<string | null>(null)
  const [downloadError, setDownloadError] = useState<ApiErrorBody | null>(null)
  /** 展开为大窗（#203）：在固定视口弹窗里看，日志在窗内独立滚动，不把整页撑长 */
  const [expanded, setExpanded] = useState(false)
  /**
   * 切 Pod 不闪（issue #190 讨论反馈）：data 归属的 Pod + stale-while-revalidate——
   * 切页签时**保留旧 Pod 的内容降透明度展示**，新 Pod 首页到达后再整体替换；
   * 只在完全没有内容（首屏）时才走骨架屏。ref 镜像供 effect 内读取（不进依赖）。
   */
  const [switching, setSwitching] = useState(false)
  const dataRef = useRef<DeployLogView | null>(null)
  /** data 归属的完整流键（task/attempt/pod）——跨 Task 导航时不误用旧 Task 的内容 */
  const dataStreamRef = useRef<string | null>(null)
  const putData = (next: DeployLogView | null, pod: string | null) => {
    dataRef.current = next
    dataStreamRef.current = pod == null ? null : `${taskId}/${attempt ?? 1}/${pod}`
    setData(next)
  }

  const cursorRef = useRef(0)

  // 页签默认选第一个 Pod；`pods` 变了就回落到第一个。外部传入的 `pod` 优先（Pod 拓扑表点击）。
  const selectedPod = useMemo(() => {
    if (pods.length === 0) return null
    const wanted = podProp ?? pod
    return pods.some((item) => item.name === wanted) ? (wanted as string) : (pods[0]?.name ?? null)
  }, [pods, pod, podProp])

  const selectedPodMeta = useMemo(
    () => pods.find((item) => item.name === selectedPod) ?? null,
    [pods, selectedPod],
  )

  /** 容器名：deploy-state.json 的 Pod 快照没有容器字段（§9.2），从日志段与 Pod 名推断 */
  const containerNames = useMemo(() => {
    const names = new Set<string>()
    for (const entry of data?.entries ?? []) {
      if (entry.pod === selectedPod && entry.container) names.add(entry.container)
    }
    if (names.size === 0 && selectedPodMeta) {
      // 单容器主 Pod 常叫 main / server；PD 分离的 Pod 名自带角色段
      const role = selectedPodMeta.role
      names.add(role && role !== 'main' ? role : 'main')
    }
    return [...names]
  }, [selectedPodMeta, data, selectedPod])

  const selectedContainer =
    container && containerNames.includes(container) ? container : (containerNames[0] ?? null)

  // 切 Pod 时容器选择回到该 Pod 的第一个
  useEffect(() => {
    setContainer(null)
    setDownloadNotice(null)
    setDownloadError(null)
  }, [selectedPod])

  const follow = useFollowScroll(data?.entries.length ?? 0, Boolean(data?.entries.length))

  /**
   * 弹窗内容在 Radix Portal 的第二次 commit 才挂上，父组件 effect 拿 ref 时为 null；
   * 用回调 ref 在滚动容器挂载那一刻贴底（展开大窗 / 关闭回内嵌都从最新一行开始）。
   */
  const attachScroller = useCallback((node: HTMLDivElement | null) => {
    follow.ref.current = node
    if (node) node.scrollTop = node.scrollHeight
  }, [follow.ref])

  /** 关闭弹窗后把焦点还给重新挂载的展开按钮（同 LogViewer：#203）。 */
  const panelRef = useRef<HTMLDivElement>(null)
  const closeDialog = () => {
    setExpanded(false)
    requestAnimationFrame(() => {
      panelRef.current
        ?.querySelector<HTMLButtonElement>('[data-testid="deploy-log-expand"]')
        ?.focus({ preventScroll: true })
    })
  }

  // Pod 全部回收（或切到没有 Pod 的 Task）时数据源已经没了：收起大窗，别留下一个悬空的弹窗。
  useEffect(() => {
    if (pods.length === 0) setExpanded(false)
  }, [pods.length])

  /* ------------------------------------------------------ 首屏：全量（或 tail） */
  useEffect(() => {
    if (!selectedPod) {
      putData(null, null)
      setLoading(false)
      setError(null)
      setAppended(0)
      setLastUpdatedAt(null)
      setSwitching(false)
      return
    }
    let alive = true
    cursorRef.current = 0
    setError(null)
    setMoreError(null)
    setAppended(0)
    // stale-while-revalidate：手里已有**别的流**（task/attempt/pod 任一不同）的内容 →
    // 先保留展示（降透明度），新 Pod 首页到达后整体替换；没有内容（首屏/清空后）才走骨架屏。
    const wantStream = `${taskId}/${attempt ?? 1}/${selectedPod}`
    const stale = dataRef.current != null && dataStreamRef.current !== wantStream
    setSwitching(stale)
    if (stale) {
      setLoading(false)
    } else {
      putData(null, null)
      setLoading(true)
    }
    api
      .getTaskDeployLogs(taskId, {
        attempt,
        pod: selectedPod,
        // tail_lines 与 offset 二选一：要看最新就不带 offset
        ...(tailLatest ? { tail_lines: 40 } : { offset: 0 }),
      })
      .then(
        (next) => {
          if (!alive) return
          cursorRef.current = cursorOf(next.entries)
          putData(toView(next), selectedPod)
          setSwitching(false)
          setLoading(false)
          setLastUpdatedAt(Date.now())
        },
        (e: unknown) => {
          if (!alive) return
          setError(toApiError(e))
          setSwitching(false)
          setLoading(false)
        },
      )
    return () => {
      alive = false
    }
  }, [taskId, attempt, selectedPod, tailLatest, reloadToken])

  /* ------------------------------------------------------ 轮询：按游标追加 */
  useEffect(() => {
    if (!live || !selectedPod || tailLatest) return
    let alive = true
    let timer: ReturnType<typeof setTimeout> | null = null

    const tick = async () => {
      try {
        const next = await api.getTaskDeployLogs(taskId, { attempt, pod: selectedPod, offset: cursorRef.current })
        if (!alive) return
        cursorRef.current = Math.max(cursorRef.current, cursorOf(next.entries))
        const previous = dataRef.current
        const merged = previous
          ? {
              ...previous,
              entries: appendEntries(previous.entries, next.entries),
              gaps: next.gaps,
              truncated: next.truncated,
              next_offset: next.next_offset,
            }
          : toView(next)
        putData(merged, selectedPod)
        setAppended((count) => count + next.entries.reduce((sum, entry) => sum + entry.line_count, 0))
        setLastUpdatedAt(Date.now())
        setError(null)
      } catch (e) {
        if (!alive) return
        setError(toApiError(e))
      } finally {
        if (alive) timer = setTimeout(() => void tick(), LOG_POLL_INTERVAL_MS)
      }
    }

    timer = setTimeout(() => void tick(), LOG_POLL_INTERVAL_MS)
    return () => {
      alive = false
      if (timer !== null) clearTimeout(timer)
    }
  }, [taskId, attempt, selectedPod, tailLatest, live, reloadToken])

  const switchPod = (next: string) => {
    setPod(next)
    onPodChange?.(next)
  }

  const logFileName = `${selectedPod ?? 'pod'}.log`

  /**
   * 下载**当前 Pod（与容器）**的落盘日志（D-59：`deploy/logs/<pod>[.<container>].log`）。
   *
   * 必须走带鉴权的 fetch → Blob（`saveBlob`），不能裸 `<a href>`：
   * dev 是 Bearer、OIDC 是 Cookie，裸链会 401。
   * 单容器 Pod 落盘是 `<pod>.log`，多容器是 `<pod>.<container>.log`（execution.md §7.2）；
   * 前端不确定时就两个都试，只有**全部 404** 才说"还没落盘"。
   */
  const downloadDeployLog = async () => {
    if (!selectedPod) return
    setDownloading(true)
    setDownloadNotice(null)
    setDownloadError(null)

    // v2 落盘路径：`attempts/<n>/runners/<deploy_seq>/logs/<pod>.log`（§8.6，D-26/D-59）。
    // deploy_seq 我们不直接知道，按常见序位（1 = service-deploy）优先、再逐个 seq 兜底。
    const deploySeqCandidates = ['1', '2']
    const candidates = deploySeqCandidates.map(
      (seq) => `attempts/${attempt ?? 1}/runners/${seq}/logs/${selectedPod}.log`,
    )

    let lastError: unknown = null
    for (const candidate of candidates) {
      try {
        const blob = await api.downloadFile(taskId, candidate)
        saveBlob(blob, `${selectedPod}.log`)
        setDownloadNotice(`${candidate} · ${formatBytes(blob.size)} 已开始下载`)
        setDownloading(false)
        return
      } catch (e) {
        lastError = e
      }
    }

    setDownloading(false)
    if (isApiClientError(lastError) && lastError.status === 404) {
      // 盘上还没有这份日志（Pod 刚创建 / 容器还没输出）：是事实，不是错误，不弹红色。
      setDownloadNotice('该 Pod 的日志还没落盘（可能刚创建）')
      return
    }
    setDownloadError(toApiError(lastError))
  }

  const loadMore = async () => {
    if (!selectedPod) return
    setLoadingMore(true)
    setMoreError(null)
    try {
      const next = await api.getTaskDeployLogs(taskId, { attempt, pod: selectedPod, offset: cursorRef.current })
      cursorRef.current = Math.max(cursorRef.current, cursorOf(next.entries))
      setData((previous) =>
        previous
          ? {
              ...previous,
              entries: appendEntries(previous.entries, next.entries),
              gaps: next.gaps,
              truncated: next.truncated,
              next_offset: next.next_offset,
            }
          : toView(next),
      )
    } catch (e) {
      setMoreError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoadingMore(false)
    }
  }

  /* 没有 Pod：不发请求，按 deploy 状态说清楚为什么没有日志 */
  if (pods.length === 0) {
    const queued = deployState === 'queued' || deployState === 'accepted' || deployState === 'deploying'
    return (
      <div className="px-5 py-4">
        {queued ? (
          <Banner tone="warn" title="部署排队中，Pod 起来后才有日志" />
        ) : (
          <EmptyState title="Pod 已回收" description="历史日志可在产物区下载。" />
        )}
      </div>
    )
  }

  if (error && !data) return <ErrorState error={error} onRetry={() => setReloadToken((token) => token + 1)} compact />
  if (loading && !data) {
    return (
      <p className="flex items-center gap-2 px-5 py-4 text-xs text-fg-3">
        <Loader2 className="size-3.5 animate-spin" aria-hidden />
        加载 Deploy 日志…
      </p>
    )
  }
  if (!data) return null

  const gaps = data.gaps.filter((gap) => gap.pod === selectedPod)
  const lineCount = data.entries.reduce((sum, entry) => sum + entry.line_count, 0)

  const panel = (
    <div ref={panelRef} className={cn('flex flex-col gap-2', expanded ? 'min-h-0 flex-1' : 'px-5 py-4')}>
      {error ? (
        <p role="alert" className="text-xs text-danger-text">
          {error.code}：{stripErrorCodePrefix(error.code, error.message)}（日志已保留，下一轮自动重试）
        </p>
      ) : null}
      {downloadNotice ? (
        <p data-testid="deploy-log-download-notice" role="status" className="text-xs text-fg-2">
          {downloadNotice}
        </p>
      ) : null}
      {downloadError ? (
        <p data-testid="deploy-log-download-error" role="alert" className="text-xs text-danger-text">
          {downloadError.code}：{downloadError.message}
        </p>
      ) : null}
      {/* Pod 页签（多 Pod 不合并，切页签 = 换 ?pod=）+ 容器页签 + 面板特有动作；状态与复制/下载在下一行工具条 */}
      <div className="flex flex-wrap items-center gap-2">
        <div role="tablist" aria-label="Pod 页签" className="flex flex-wrap items-center gap-1">
          {pods.map((item) => (
            <button
              key={item.name}
              type="button"
              role="tab"
              aria-selected={selectedPod === item.name}
              data-testid="deploy-log-pod-tab"
              onClick={() => switchPod(item.name)}
              className={cn(
                'inline-flex h-8 items-center gap-1.5 rounded-sm px-2.5 font-mono text-xs transition-colors duration-150',
                'outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50',
                selectedPod === item.name
                  ? 'bg-primary-chip font-medium text-primary-text'
                  : 'text-fg-2 hover:bg-surface-2 hover:text-fg',
              )}
              title={`${item.name}${(item.restarts ?? 0) > 0 ? ` · 重启 ${item.restarts} 次` : ''}`}
            >
              {item.name}
              {(item.restarts ?? 0) > 0 ? <Badge tone="warn">重启 {item.restarts}</Badge> : null}
            </button>
          ))}
        </div>

        {/* 多容器 Pod：落盘文件名是 <pod>.<container>.log，下载按当前容器走 */}
        {containerNames.length > 1 ? (
          <div role="tablist" aria-label="容器页签" className="flex flex-wrap items-center gap-1">
            {containerNames.map((name) => (
              <button
                key={name}
                type="button"
                role="tab"
                aria-selected={selectedContainer === name}
                data-testid="deploy-log-container-tab"
                onClick={() => setContainer(name)}
                className={cn(
                  'h-8 rounded-sm px-2 font-mono text-xs transition-colors duration-150',
                  'outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50',
                  selectedContainer === name
                    ? 'bg-primary-chip text-primary-text'
                    : 'text-fg-3 hover:bg-surface-2 hover:text-fg',
                )}
              >
                {name}
              </button>
            ))}
          </div>
        ) : null}

        <label className="ml-auto flex h-8 cursor-pointer items-center gap-1.5 text-xs text-fg-2">
          <input
            type="checkbox"
            checked={tailLatest}
            onChange={(e) => {
              setTailLatest(e.target.checked)
            }}
            className="size-3.5 accent-primary"
          />
          {/* tail 是一次性快照：勾上就暂停自动刷新，取消勾选恢复跟随 */}
          先看最新 40 行
        </label>
      </div>

      <LogToolbar
        testIdPrefix="deploy-log"
        source={{ label: logFileName }}
        live={live && lineCount > 0 && !tailLatest}
        ended={!live}
        lastUpdatedAt={lastUpdatedAt}
        appended={appended}
        following={live && lineCount > 0 && !tailLatest ? follow.following : undefined}
        onPause={() => follow.setFollowing(false)}
        onResume={follow.resume}
        expanded={expanded}
        onToggleExpand={expanded ? closeDialog : () => setExpanded(true)}
      >
        <span className="mr-1 text-xs tabular-nums text-fg-3">
          {lineCount} 行{data.truncated ? ' · 还有更多' : ''}
        </span>
        <Button
          size="sm"
          variant="secondary"
          data-testid="download-deploy-log"
          icon={<Download className="size-3.5" aria-hidden />}
          loading={downloading}
          onClick={() => void downloadDeployLog()}
          title="下载该 Pod 的落盘日志"
        >
          下载 .log
        </Button>
      </LogToolbar>

      <div className={cn('overflow-hidden rounded-md bg-terminal', expanded && 'flex min-h-0 flex-1 flex-col')}>
        <div
          ref={attachScroller}
          onScroll={follow.onScroll}
          data-testid="deploy-log-scroller"
          className={cn(
            'overflow-auto px-3 py-2 pb-3 transition-opacity',
            expanded ? 'min-h-0 flex-1' : 'max-h-[24rem]',
            switching && 'opacity-60',
          )}
        >
          {data.entries.length === 0 ? (
            <p className="py-6 text-center font-mono text-xs text-log-muted">（这段区间没有日志行）</p>
          ) : (
            data.entries.map((entry, index) => (
              <div key={`${entry.pod}-${entry.offset}`}>
                {index > 0 ? (
                  <p className="mb-1 font-mono text-2xs text-log-muted">
                    ── {entry.pod} · {entry.container} · 从第 {entry.offset} 行 ──
                  </p>
                ) : null}
                <LogBlock entry={entry} />
              </div>
            ))
          )}
          {/* 事实缺口：显式插一条，不假装连续（与终端里的标记行同一种分隔样式，不再套虚线框） */}
          {gaps.map((gap) => (
            <p
              key={`${gap.pod}-${gap.from}`}
              className="my-1 flex items-center gap-3 text-center font-mono text-xs text-log-warn"
            >
              <span className="h-px flex-1 bg-white/10" aria-hidden />
              <span>
                ⚠ 此处不连续：{gap.reason}（{formatGapTime(gap.from)} → {formatGapTime(gap.to)}，Pod {gap.pod}）
              </span>
              <span className="h-px flex-1 bg-white/10" aria-hidden />
            </p>
          ))}
        </div>

        {data.truncated ? (
          <div className="flex items-center justify-end gap-2 border-t border-white/10 px-3 py-2">
            {moreError ? <span className="mr-auto text-xs text-log-error">{moreError}</span> : null}
            <Button
              size="sm"
              variant="ghost"
              data-testid="deploy-log-load-more"
              className="text-log-time hover:bg-white/10 hover:text-white"
              loading={loadingMore}
              onClick={() => void loadMore()}
            >
              加载更多 <ChevronDown className="size-3" aria-hidden />
            </Button>
          </div>
        ) : null}
      </div>
    </div>
  )

  if (!expanded) return panel

  return (
    <Dialog
      open
      onClose={closeDialog}
      size="xl"
      title="服务 Pod 日志"
      description={selectedPod ? (
        <span className="break-all font-mono text-xs">
          {selectedPod}{selectedContainer ? ` / ${selectedContainer}` : ''}
        </span>
      ) : undefined}
    >
      {panel}
    </Dialog>
  )
}
