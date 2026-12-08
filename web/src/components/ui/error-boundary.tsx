import { Component, type ErrorInfo, type ReactNode } from 'react'
import { Button } from './button'

/**
 * 渲染期错误兜底（整个前端之前**一个错误边界都没有**）：
 * 任何页面抛错、或 `React.lazy` 的 chunk 加载失败（发版后哈希失效 / CDN 抖动 / 离线），
 * React 19 会把整棵子树卸载成**白屏**——没有提示、没有重试，只能硬刷新。
 * `Suspense` 只接得住 lazy 的 pending，接不住 rejected。
 *
 * 用法：`AppShell` 里包住 `<Outlet />`（单页出错不连坐外壳与侧栏），
 * `main.tsx` 里再包一层 `<App />` 作最后一道网。
 *
 * 只兜渲染错误：数据请求的失败仍由 `useAsync` / `ErrorState` 那条路径处理。
 */
export class ErrorBoundary extends Component<
  { children: ReactNode; resetKeys?: readonly unknown[] },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null }

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  /**
   * `resetKeys` 变了就清掉错误态——**不重挂子树**。
   * AppShell 传 `pathname`：`/tasks/:id` ↔ `/tasks/:id/file` 是同一条路由（不能重挂详情页，
   * #176），但文件弹窗的 chunk 加载失败不应该在关掉弹窗后还把整页换成错误卡。
   */
  componentDidUpdate(prevProps: { resetKeys?: readonly unknown[] }) {
    const prev = prevProps.resetKeys
    const next = this.props.resetKeys
    if (!this.state.error || !next) return
    if (prev?.length !== next.length || next.some((key, index) => !Object.is(key, prev?.[index]))) {
      this.setState({ error: null })
    }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    // 没有上报通道，先留在控制台：排障时至少能看到组件栈
    console.error('[argus] 渲染错误', error, info.componentStack)
  }

  render() {
    if (!this.state.error) return this.props.children
    return (
      <div
        role="alert"
        data-testid="render-error-boundary"
        className="flex flex-col gap-3 rounded-lg border border-danger/25 bg-danger-weak px-5 py-4"
      >
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium text-fg">页面渲染出错</span>
          <span className="text-xs text-fg-3">刷新通常能恢复；反复出现请把下面的信息反馈给维护者</span>
        </div>
        <p className="break-all font-mono text-2xs text-fg-2">{this.state.error.message}</p>
        <div className="flex flex-wrap gap-2">
          <Button size="sm" variant="secondary" onClick={() => this.setState({ error: null })}>
            重试渲染
          </Button>
          <Button size="sm" variant="secondary" onClick={() => window.location.reload()}>
            重新加载页面
          </Button>
        </div>
      </div>
    )
  }
}
