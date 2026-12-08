/**
 * 「把某个元素滚进视口」——**只滚 `#main`**（#261 / #263）。
 *
 * 不要用裸的 `el.scrollIntoView()`：它会滚动**每一层可滚动祖先**，包括 `overflow: hidden` 的外壳
 * （`hidden` 只挡用户滚动，元素仍是 scroll container）。外壳一旦被滚走，整个 app shell 就被顶上去：
 * 页头永久消失、底部露出空白、sticky 的提交区被裁到视口外——只能刷新恢复。
 * 外壳现在改成了 `overflow-clip`（滚不动），但调用侧也不该再依赖这一点：这里显式只滚 `#main`。
 *
 * `EventTimeline` 早就踩过同一个坑（"原来对底部哨兵 scrollIntoView，它会把整个 <main> 一起拖到底"），
 * 当时只改了那一处；现在所有「滚进视口」都走这个函数。
 *
 * 语义差别（有意为之）：**不滚嵌套滚动容器**。目标在 `#main` 的普通文档流里（表单字段、Runner 行、
 * 错误摘要都是），需要滚嵌套容器的地方（CodeMirror、表格）由组件自己滚。
 */
export function scrollWithinMain(
  el: HTMLElement | null,
  options: { block?: 'center' | 'nearest'; behavior?: ScrollBehavior } = {},
): void {
  if (!el) return
  const main = document.getElementById('main')
  // 没有 #main（理论上不会发生：全页只有一个 main）就退回原生行为，别静默不滚
  if (!main) {
    el.scrollIntoView(options)
    return
  }

  const mainRect = main.getBoundingClientRect()
  const elRect = el.getBoundingClientRect()
  let delta = 0
  if (options.block === 'nearest') {
    if (elRect.top < mainRect.top) delta = elRect.top - mainRect.top
    else if (elRect.bottom > mainRect.bottom) delta = elRect.bottom - mainRect.bottom
  } else {
    // center：把元素中心对到 main 视口中心
    delta = elRect.top + elRect.height / 2 - (mainRect.top + mainRect.height / 2)
  }
  if (delta === 0) return

  main.scrollTo({ top: main.scrollTop + delta, behavior: options.behavior ?? 'auto' })
}
