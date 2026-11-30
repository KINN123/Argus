import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'

export interface KpiCardProps {
  label: ReactNode
  value: ReactNode
  hint?: ReactNode
  className?: string
}

/**
 * shadcn dashboard 式紧凑 KPI：label + 大数字 + hint，无图标无彩色底。
 * （四个 pastel 图标底是概览页最大的杂色源；语义色只留给表格里的状态徽标。）
 */
export function KpiCard({ label, value, hint, className }: KpiCardProps) {
  return (
    <div
      className={cn(
        'flex min-w-0 flex-col gap-1 rounded-lg border border-line bg-surface px-5 py-4 shadow-xs',
        className,
      )}
    >
      <div className="text-xs font-medium text-fg-3">{label}</div>
      <div className="flex flex-wrap items-baseline gap-x-3">
        <p className="text-2xl font-semibold leading-none tabular-nums tracking-tight text-fg">{value}</p>
        {hint ? <p className="text-2xs leading-[18px] text-fg-3">{hint}</p> : null}
      </div>
    </div>
  )
}
