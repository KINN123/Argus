import type { HTMLAttributes, ReactNode } from 'react'
import { cn } from '@/lib/utils'

/**
 * 统计行：卡片里的一组「标签 · 数值」，**不画格子**。
 *
 * 原来的"顶部一条线 + 竖线分四格 + 20px 大数字"看起来像可下钻的 KPI 磁贴，实际是静态文本
 *（识图审计：两位审阅者都把它列为"像可点但不可点"）。现在只是一行弱化的等宽数字，
 * 真正要强调的东西（进度 / 结论）由页面的主视觉承担，统计行不抢戏。
 */
export function StatStrip({ className, ...rest }: HTMLAttributes<HTMLElement>) {
  return (
    <dl
      className={cn('flex flex-wrap gap-x-6 gap-y-2 px-5 py-3 text-xs text-fg-3', className)}
      {...rest}
    />
  )
}

export interface StatItemProps extends HTMLAttributes<HTMLElement> {
  label: ReactNode
  children: ReactNode
  mono?: boolean
  /** 需要强调的那一格（例如"失败 1"） */
  tone?: 'danger' | 'warn' | 'success'
}

export function StatItem({ label, mono = false, tone, className, children, ...rest }: StatItemProps) {
  const TONE = { danger: 'text-danger-text', warn: 'text-warn-text', success: 'text-success-text' }
  return (
    <div className={cn('flex min-w-0 items-baseline gap-1.5', className)} {...rest}>
      <dt className="shrink-0">{label}</dt>
      <dd className={cn('min-w-0 font-medium tabular-nums text-fg', mono && 'font-mono text-2xs font-normal', tone && TONE[tone])}>
        {children}
      </dd>
    </div>
  )
}
