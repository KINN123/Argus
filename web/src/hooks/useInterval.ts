import { useEffect, useRef } from 'react'

/**
 * 固定间隔轮询（概览 KPI 30s、集群水位 30s）。
 *
 * 两条纪律：
 *  - 回调永远取最新的一次（`ref` 转发），依赖数组只跟 `delayMs` 走，调用方不必把回调包成 useCallback；
 *  - 页面不可见（切到别的标签页 / 最小化）时不发请求——没人看的刷新只是给后端添流量；
 *    回到前台后下一拍自然补上。
 *
 * `delayMs` 传 `null` 即暂停（例如出错后停止轮询，等用户手动刷新）。
 */
export function useInterval(callback: () => void, delayMs: number | null): void {
  const saved = useRef(callback)

  useEffect(() => {
    saved.current = callback
  }, [callback])

  useEffect(() => {
    if (delayMs == null) return
    const id = window.setInterval(() => {
      if (document.visibilityState === 'visible') saved.current()
    }, delayMs)
    return () => window.clearInterval(id)
  }, [delayMs])
}
