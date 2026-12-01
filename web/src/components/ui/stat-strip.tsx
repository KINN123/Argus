import type { HTMLAttributes, ReactNode } from 'react'
import { cn } from '@/lib/utils'

/**
 * 统计条：卡片底部的一排「标签 + 数值」格子（结果页结论卡、详情页执行概览共用）。
 *
 * 视觉约定：顶部一条发丝线、格子之间竖线分隔、末格不画线；数值等宽（`tabular-nums`）。
 * 窄屏两列、`sm` 起四列——调用方按这个节奏放内容，一格别塞超过两行。
 */
export function StatStrip({ className, ...rest }: HTMLAttributes<HTMLElement>) {
  return <dl className={cn('grid grid-cols-2 border-t border-line-soft sm:grid-cols-4', className)} {...rest} />
}

export interface StatItemProps extends HTMLAttributes<HTMLElement> {
  label: ReactNode
  /** 第二行：说明 / 分段计数（弱化） */
  sub?: ReactNode
  /** 数值字号档：默认 14px；纯数字类可用 `lg`（20px） */
  size?: 'md' | 'lg'
  mono?: boolean
}

export function StatItem({ label, sub, size = 'md', mono = false, className, children, ...rest }: StatItemProps) {
  return (
    <div className={cn('min-w-0 border-r border-line-soft px-5 py-4 last:border-r-0', className)} {...rest}>
      <dt className="text-xs text-fg-3">{label}</dt>
      <dd
        className={cn(
          'mt-1 break-words tabular-nums text-fg',
          size === 'lg' ? 'text-xl font-semibold leading-none' : 'text-sm font-medium leading-5',
          mono && 'font-mono text-xs',
        )}
      >
        {children}
      </dd>
      {sub ? <dd className="mt-1 text-2xs leading-4 text-fg-3">{sub}</dd> : null}
    </div>
  )
}
