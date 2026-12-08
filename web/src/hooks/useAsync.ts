import { useCallback, useEffect, useRef, useState } from 'react'
import { toApiError } from '@/api/client'
import type { ApiErrorBody } from '@/api/types'

export interface AsyncState<T> {
  data: T | null
  error: ApiErrorBody | null
  loading: boolean
}

export interface AsyncResult<T> extends AsyncState<T> {
  reload: () => void
}

/**
 * 极简服务端状态 hook：加载中 / 错误 / 数据三态 + 手动 reload。
 * 不做全局缓存（design 选了 TanStack Query，但 MVP 只有一张数据面，
 * 用 20 行换掉一个依赖；接 Query 时替换本文件即可，页面不动）。
 *
 * 语义：
 *  - reload 时**保留**上一份数据（避免 SSE 触发刷新时闪屏）；
 *  - **出错也保留上一份数据**（`data` 与 `error` 可以同时非空）：一次失败的刷新不该把页面清空——
 *    页面据此自己决定「旧数据 + 一条错误条」（刷新失败）还是「整块错误」（首次加载失败）。
 *    早期版本出错会把 `data` 置 null，于是 Task 详情在 SSE 刷新中一次失败就整页换成错误卡、
 *    集群页同时显示错误横幅和「还没有登记集群」、概览页在错误旁边显示 0 个进行中 Task。
 *  - 换对象（比如换 runId）请在外层给组件加 `key`，让它整体重挂。
 */
export function useAsync<T>(loader: () => Promise<T>, deps: readonly unknown[]): AsyncResult<T> {
  const [state, setState] = useState<AsyncState<T>>({ data: null, error: null, loading: true })
  const [nonce, setNonce] = useState(0)
  const loaderRef = useRef(loader)
  loaderRef.current = loader
  /** 上一轮 effect 的 deps：用来区分「同一查询的刷新」与「换了查询」。 */
  const prevDepsRef = useRef<readonly unknown[] | null>(null)

  /**
   * 正在跑的那一轮的令牌（null = 空闲），以及"在飞期间又有人要 reload"的标记。
   *
   * `reload()` 在有请求在飞时**不叠一轮**，只记一笔、等这轮落地后补跑：
   *  - 轮询周期短于响应时间时，旧的 effect 会被 cleanup（alive=false），响应全部被丢弃，
   *    `loading` 永远停在 true——页面就永远停在骨架屏；
   *  - 直接丢弃又会吞掉"变更后刷新列表"这类调用（新建完点刷新，列表不更新）。
   * 所以是**合并**而不是忽略。
   */
  const inFlightRef = useRef<number | null>(null)
  const pendingReloadRef = useRef(false)
  const runRef = useRef(0)

  useEffect(() => {
    let alive = true
    const token = ++runRef.current
    inFlightRef.current = token
    const previousDeps = prevDepsRef.current
    const depsChanged =
      previousDeps === null ||
      previousDeps.length !== deps.length ||
      deps.some((dep, index) => !Object.is(dep, previousDeps[index]))
    prevDepsRef.current = deps
    setState((prev) => ({ data: prev.data, error: null, loading: true }))
    let promise: Promise<T>
    try {
      promise = loaderRef.current()
    } catch (error) {
      // loader 同步抛错：effect 体内抛出会让 cleanup 永远注册不上，inFlight 永远停在 token，
      // 之后每次 reload() 都被吞掉——页面再也刷不出来。这里就地落成错误态并释放 inFlight。
      if (alive) setState((prev) => ({ data: depsChanged ? null : prev.data, error: toApiError(error), loading: false }))
      if (inFlightRef.current === token) inFlightRef.current = null
      return () => {
        alive = false
      }
    }
    promise.then(
      (data) => {
        if (alive) setState({ data, error: null, loading: false })
      },
      (error: unknown) => {
        // 出错保留上一份数据——但**只在同一个查询的刷新**时：deps 变了就是换了查询，
        // 把上一个查询的数据留在新查询的错误旁边会骗人（Task 详情切 Runner 失败时，
        // 会把上一个 Runner 的结果文件显示在新 Runner 的结果页签里）。
        if (alive) setState((prev) => ({ data: depsChanged ? null : prev.data, error: toApiError(error), loading: false }))
      },
    ).finally(() => {
      if (inFlightRef.current !== token) return
      inFlightRef.current = null
      if (pendingReloadRef.current && alive) {
        pendingReloadRef.current = false
        setNonce((n) => n + 1)
      }
    })
    return () => {
      alive = false
      if (inFlightRef.current === token) inFlightRef.current = null
      // 这一轮被 cleanup（deps 变了）：挂着的"待补跑"属于旧查询，不能留给下一个请求去兑现
      pendingReloadRef.current = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce])

  const reload = useCallback(() => {
    if (inFlightRef.current !== null) {
      pendingReloadRef.current = true
      return
    }
    setNonce((n) => n + 1)
  }, [])

  return { ...state, reload }
}
