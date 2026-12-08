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

  useEffect(() => {
    let alive = true
    const previousDeps = prevDepsRef.current
    const depsChanged =
      previousDeps === null ||
      previousDeps.length !== deps.length ||
      deps.some((dep, index) => !Object.is(dep, previousDeps[index]))
    prevDepsRef.current = deps
    setState((prev) => ({ data: prev.data, error: null, loading: true }))
    loaderRef.current().then(
      (data) => {
        if (alive) setState({ data, error: null, loading: false })
      },
      (error: unknown) => {
        // 出错保留上一份数据——但**只在同一个查询的刷新**时：deps 变了就是换了查询，
        // 把上一个查询的数据留在新查询的错误旁边会骗人（Task 详情切 Runner 失败时，
        // 会把上一个 Runner 的结果文件显示在新 Runner 的结果页签里）。
        if (alive) setState((prev) => ({ data: depsChanged ? null : prev.data, error: toApiError(error), loading: false }))
      },
    )
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce])

  const reload = useCallback(() => setNonce((n) => n + 1), [])

  return { ...state, reload }
}
