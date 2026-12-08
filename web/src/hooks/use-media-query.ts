import { useEffect, useState } from 'react'

/**
 * 订阅一条 CSS 媒体查询（`window.matchMedia`）。
 *
 * 只在**必须换 DOM 结构**的响应式分支上用它（例如窄屏把明细折进 `<details>`）；
 * 纯样式差异一律用 Tailwind 断点类，别把布局判断散进 JS。
 *
 * 初值直接读 `matchMedia`，所以首帧就是对的（没有"先宽后窄"的闪烁）；
 * 本仓是纯客户端应用，不存在 SSR hydration 不一致的问题。
 */
export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(
    () => typeof window !== 'undefined' && window.matchMedia(query).matches,
  )

  useEffect(() => {
    const media = window.matchMedia(query)
    const sync = () => setMatches(media.matches)
    sync()
    media.addEventListener('change', sync)
    return () => media.removeEventListener('change', sync)
  }, [query])

  return matches
}
