import { Suspense } from 'react'
import { Outlet, useLocation } from 'react-router-dom'
import { AppSidebar } from '@/components/app/AppSidebar'
import { CommandMenuProvider } from '@/components/app/CommandMenu'
import { SiteHeader } from '@/components/app/SiteHeader'
import { SidebarInset, SidebarProvider } from '@/components/ui/shadcn/sidebar'
import { ErrorBoundary } from '@/components/ui/error-boundary'

/**
 * 控制台外壳（shadcn `dashboard-01` 骨架）：
 *
 * ```
 * <SidebarProvider>
 *   <AppSidebar variant="inset" />   ← 可折叠 256px ↔ icon rail，Ctrl/Cmd+B
 *   <SidebarInset>
 *     <SiteHeader />                 ← sticky h-14：面包屑 + 命令面板入口 + 新建 Task + 用户菜单
 *     <main id="main">…</main>
 *   </SidebarInset>
 * </SidebarProvider>
 * ```
 *
 * 两条**结构**纪律：
 *  1. 侧栏在 DOM 里先于主内容（shadcn 的骨架如此；移动端侧栏收进 Radix Dialog 的 sheet，
 *     键盘顺序是：跳转链接 → 折叠按钮 → 面包屑 → 主内容）；
 *  2. `hasRail` 恒 false —— 右栏（288px）全站取消（D-62），`data-rail="off"` 保留给布局断言；
 *     不要在这里重新引入右栏，页面容器与内容层也不要因为外壳改造而改结构。
 *
 * `SidebarInset` 在 registry 里是 `<main>`，这里渲染成 `div`，真正的 landmark 是下面这个
 * `<main id="main">`（全页唯一 main；测试与读屏都按这个来）。
 *
 * `CommandMenuProvider` 包在外壳上：命令面板（Ctrl/⌘+K）是全站的，切路由不丢；
 * 它内部要用 `useNavigate`，所以必须在 `<BrowserRouter>` 之内（外壳是路由元素，天然满足）。
 */
export function AppShell() {
  // D-62：概览也要整幅宽度承载全量 Task 表 —— 现在没有页面需要右栏
  const hasRail = false
  const { pathname } = useLocation()
  // 淡入动画的 key 用**页面身份**而不是整个 pathname（#176）：`/tasks/:id` 与 `/tasks/:id/file`
  // 是同一条路由（详情 + 叠加的文件弹窗），若 key 跟着变，打开弹窗就会把整棵子树（含详情页）
  // 卸载重挂——产物分组的展开态 / 滚动位置 / 选中节点全丢。只剥 `/file` 后缀，别的照旧。
  const pageKey = pathname.replace(/\/file\/?$/, '') || '/'

  return (
    <SidebarProvider data-rail={hasRail ? 'on' : 'off'}>
      <a
        href="#main"
        className="sr-only focus:not-sr-only focus:absolute focus:left-2 focus:top-2 focus:z-[70] focus:rounded-md focus:bg-surface focus:px-3 focus:py-1.5 focus:text-xs focus:shadow-overlay"
      >
        跳到主内容
      </a>

      <CommandMenuProvider>
        <AppSidebar />

        <SidebarInset>
          <SiteHeader />

          {/* tabIndex=-1：「跳到主内容」跳过来时焦点真的落在内容区（否则浏览器只移动顺序焦点起点，
              activeElement 还是 body，下一次 Tab 又回到侧栏——跳链等于没跳）。
              不给焦点环：这是一整块内容区域，一圈框只会是噪音。 */}
          <main id="main" tabIndex={-1} className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto outline-none">
            {/* 内容封顶居中（对齐 design/prototype/shadcn-ux-reference 的 .container: 1380px）：
                宽屏不再横向铺满，信息密度回到 shadcn dashboard 的舒适区。
                按 pathname 作 key + 150ms 淡入：换页时内容"落定"而不是硬切；
                `motion-safe` 让系统开了"减少动效"的用户直接看到终态。 */}
            <div
              key={pageKey}
              className="mx-auto flex w-full max-w-[1380px] flex-col gap-5 p-7 motion-safe:animate-fade-in max-[768px]:p-4 [&>*]:shrink-0"
            >
              <Suspense
                fallback={
                  <div className="flex items-center justify-center rounded-xl border border-line bg-surface py-16 text-xs text-fg-3 shadow-xs">
                    页面加载中…
                  </div>
                }
              >
                {/* 单页渲染抛错 / lazy chunk 加载失败：只换掉这一块，外壳与侧栏不连坐（否则整页白屏） */}
                <ErrorBoundary resetKeys={[pathname]}>
                  <Outlet />
                </ErrorBoundary>
              </Suspense>

              {/* ≤1024px 时右栏被收成两列：页面把右栏内容 portal 到这里（主内容底部的可展开区块），
                  折叠 ≠ 隐藏 —— 事件流与边界说明仍然可达（C4）。当前 hasRail 恒 false，这段是保底。 */}
              {hasRail ? <div id="rail-inline" data-testid="rail-inline" className="min-[1025px]:hidden" /> : null}
            </div>
          </main>
        </SidebarInset>
      </CommandMenuProvider>
    </SidebarProvider>
  )
}
