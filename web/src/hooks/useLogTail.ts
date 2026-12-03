import { useCallback, useEffect, useRef, useState } from 'react'
import { toApiError } from '@/api/client'
import type { ApiErrorBody, LogChunk } from '@/api/types'

/** 运行中日志的轮询间隔（design 要求 3~5s；与报告页的 5s 节奏一致但不联动） */
export const LOG_POLL_INTERVAL_MS = 3000

/**
 * 页面上最多拼多少字节日志（与产物文本预览同一口径）。
 *
 * 日志端点单次 ≤64 KiB（C-7.5），前端必须按 offset 续读；但整份日志可能上百 MB，
 * 全量塞进 DOM 会卡死。2 MB 之外只给「打开完整文件」入口，并在面板上明确提示，
 * 不再像以前那样静默停在第一块 64 KiB。
 */
export const LOG_PREVIEW_MAX_BYTES = 2 * 1024 * 1024

/** 服务端单次返回上限；收到满块说明后面还有，同一次轮询里继续追。 */
const LOG_CHUNK_BYTES = 64 * 1024

export interface LogTailOptions {
  /** 流身份（Task + Attempt / Run + Pod）：变了就重置并重新拉首屏 */
  streamKey: string
  /** 只有运行中才轮询；终态只做首屏读取（避免长尾请求） */
  live: boolean
  /** `offset` = 要从哪个游标之后继续读；首屏传 0（拿全量） */
  load: (offset: number) => Promise<LogChunk>
  intervalMs?: number
}

export interface LogTailState {
  text: string
  loading: boolean
  error: ApiErrorBody | null
  /** 服务端返回的覆盖区间（`X-Log-Coverage`，没有则 null） */
  coverage: string | null
  /** 轮询追加的行数（首屏不计） */
  appended: number
  /** 最后一次成功拿到数据的时间（毫秒时间戳） */
  lastUpdatedAt: number | null
  /** 日志超过 {@link LOG_PREVIEW_MAX_BYTES}，页面只加载了前 2 MB */
  truncated: boolean
  reload: () => void
}

function joinChunk(previous: string, delta: string): string {
  if (!previous) return delta
  if (!delta) return previous
  // offset 是原文游标：增量必须按原字节拼接，不能臆造换行。
  // 尤其是 TQDM：下一块常以 \r 开头，插 \n 会把一次进度刷新拆成两行。
  return `${previous}${delta}`
}

function countLines(chunk: string): number {
  return chunk.split('\n').filter((line) => line.length > 0).length
}

function nextOffsetOf(chunk: LogChunk, start: number): number {
  return typeof chunk.offset === 'number' ? chunk.offset : start + chunk.text.length
}

/**
 * 日志游标轮询（P0：运行中 Run 的日志面板不刷新）。
 *
 * 语义：
 *  1. **追加**而不是整块替换：首屏 `offset=0`，之后每次带上次的 `offset` 只取增量；
 *  2. 端点单次最多 64 KiB，所以**终态日志必须续读到 EOF**（最多 2 MB）——
 *     以前只读第一块，长日志会静默少掉大半（#206）；
 *  3. 运行中追历史积压时不按 3s 一块慢慢爬：同一轮里连续读满块，直到短块（EOF）或上限；
 *  4. 用 `useEffect` + 递归 `setTimeout`，**同一时刻只有一次请求在飞**；
 *     组件卸载 / 切页签 / `live` 翻 false 时清理定时器与结果写入；
 *  5. `live=false` 后不再轮询，但会把剩余部分补读完整，不丢尾块。
 */
export function useLogTail({ streamKey, live, load, intervalMs = LOG_POLL_INTERVAL_MS }: LogTailOptions): LogTailState {
  const [text, setText] = useState('')
  const [loading, setLoading] = useState(Boolean(streamKey))
  const [error, setError] = useState<ApiErrorBody | null>(null)
  const [coverage, setCoverage] = useState<string | null>(null)
  const [appended, setAppended] = useState(0)
  const [lastUpdatedAt, setLastUpdatedAt] = useState<number | null>(null)
  const [truncated, setTruncated] = useState(false)
  /** 首屏完成前不启动轮询，避免和首屏用同一个 offset 抢读 */
  const [ready, setReady] = useState(false)
  const [reloadToken, setReloadToken] = useState(0)

  const offsetRef = useRef(0)
  const loaderRef = useRef(load)
  loaderRef.current = load
  /** effect 内读取当前 live，不把首屏 effect 绑到 live 上（Task 结束时不清空已看内容） */
  const liveRef = useRef(live)
  liveRef.current = live
  /** 哪个流是「运行中被看到」的：只有它从 live → 结束才需要补读尾块 */
  const liveKeyRef = useRef<string | null>(null)

  /**
   * 从 `start` 连续读到 EOF（或 2 MB 上限）。
   * 每块都带服务端 `offset`，所以按字节续读、不重不漏；返回累计文本与结束游标。
   * 传 `onChunk` 时每块都回调（终态日志边读边渲染；中途失败也保留已读部分）。
   */
  const readToEnd = useCallback(async (start: number, onChunk?: (delta: string) => void) => {
    let offset = start
    let text = ''
    let coverage: string | null = null
    let truncated = false
    for (;;) {
      const chunk = await loaderRef.current(offset)
      const next = nextOffsetOf(chunk, offset)
      const advanced = next > offset
      if (chunk.text && advanced) {
        text += chunk.text
        onChunk?.(chunk.text)
      }
      if (chunk.coverage) coverage = chunk.coverage
      offset = next
      if (!chunk.text || !advanced) break
      if (offset >= LOG_PREVIEW_MAX_BYTES) {
        truncated = true
        break
      }
    }
    return { text, offset, coverage, truncated }
  }, [])

  /* ---------------------------------------------------------- 首屏 */
  useEffect(() => {
    if (!streamKey) {
      setText('')
      setLoading(false)
      setError(null)
      setCoverage(null)
      setAppended(0)
      setLastUpdatedAt(null)
      setTruncated(false)
      setReady(false)
      return
    }
    let alive = true
    offsetRef.current = 0
    setText('')
    setLoading(true)
    setError(null)
    setCoverage(null)
    setAppended(0)
    setTruncated(false)
    setReady(false)

    void (async () => {
      try {
        if (liveRef.current) {
          // 运行中：先读一块，其余交给轮询「读满块立即续读」追平；
          // 这里不无限追，避免日志持续写入时首屏永远不结束。
          const chunk = await loaderRef.current(0)
          if (!alive) return
          offsetRef.current = nextOffsetOf(chunk, 0)
          setText(chunk.text)
          setCoverage(chunk.coverage ?? null)
        } else {
          // 终态：一次把全部历史读进来（≤2 MB），不再停在第一块 64 KiB。
          // 边读边渲染：中途某一块失败时已读到的部分仍然留在面板上。
          const result = await readToEnd(0, (delta) => {
            if (alive) setText((previous) => joinChunk(previous, delta))
          })
          if (!alive) return
          offsetRef.current = result.offset
          setCoverage(result.coverage)
          setTruncated(result.truncated)
        }
        setLoading(false)
        setLastUpdatedAt(Date.now())
        setReady(true)
      } catch (e) {
        if (!alive) return
        setError(toApiError(e))
        setLoading(false)
        setReady(true)
      }
    })()

    return () => {
      alive = false
    }
  }, [streamKey, reloadToken, readToEnd])

  /* ---------------------------------------------------------- live → 终态：补读尾块 */
  useEffect(() => {
    if (!streamKey) return
    if (live) {
      liveKeyRef.current = streamKey
      return
    }
    // 只处理「同一个流从运行中结束」；切换到另一个终态 runner 时由首屏完整读取。
    if (liveKeyRef.current !== streamKey) return
    // 首屏还没读完时先等着：ready 变 true 后这个 effect 会再跑一次，别提前把标记清掉。
    if (!ready) return
    liveKeyRef.current = null

    let alive = true
    void (async () => {
      try {
        const result = await readToEnd(offsetRef.current, (delta) => {
          if (!alive) return
          setText((previous) => joinChunk(previous, delta))
          setAppended((count) => count + countLines(delta))
        })
        if (!alive) return
        offsetRef.current = result.offset
        if (result.coverage) setCoverage(result.coverage)
        if (result.truncated) setTruncated(true)
        setLastUpdatedAt(Date.now())
        setError(null)
      } catch (e) {
        if (alive) setError(toApiError(e))
      }
    })()

    return () => {
      alive = false
    }
  }, [live, ready, streamKey, readToEnd])

  /* ---------------------------------------------------------- 轮询（增量） */
  useEffect(() => {
    if (!streamKey || !live || !ready) return
    let alive = true
    let timer: ReturnType<typeof setTimeout> | null = null

    const tick = async () => {
      let offset = offsetRef.current
      try {
        // 追平积压：满块就立刻续读（最多 8 块 / 轮），短块才是 EOF。
        for (let round = 0; round < 8 && alive; round += 1) {
          if (offset >= LOG_PREVIEW_MAX_BYTES) {
            setTruncated(true)
            break
          }
          const chunk = await loaderRef.current(offset)
          if (!alive) return
          const next = nextOffsetOf(chunk, offset)
          const received = next - offset
          if (chunk.text) {
            setText((previous) => joinChunk(previous, chunk.text))
            setAppended((count) => count + countLines(chunk.text))
          }
          offset = next
          offsetRef.current = next
          if (chunk.coverage) setCoverage(chunk.coverage)
          setError(null)
          setLastUpdatedAt(Date.now())
          if (!chunk.text || received <= 0 || received < LOG_CHUNK_BYTES) break
        }
      } catch (e) {
        if (!alive) return
        // 一次失败不打断后续轮询：保留已有日志，把错误挂出来让用户能手动重试
        setError(toApiError(e))
      } finally {
        if (alive) timer = setTimeout(() => void tick(), intervalMs)
      }
    }

    timer = setTimeout(() => void tick(), intervalMs)
    return () => {
      alive = false
      if (timer !== null) clearTimeout(timer)
    }
  }, [streamKey, live, ready, intervalMs, reloadToken])

  const reload = useCallback(() => setReloadToken((token) => token + 1), [])

  return { text, loading, error, coverage, appended, lastUpdatedAt, truncated, reload }
}
