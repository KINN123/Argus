import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'

export interface SegmentedOption<T extends string> {
  value: T
  label: ReactNode
}

export interface SegmentedProps<T extends string> {
  value: T
  onChange: (value: T) => void
  options: ReadonlyArray<SegmentedOption<T>>
  className?: string
  ariaLabel?: string
  disabled?: boolean
  /** 外层轨道的 data-testid（测试定位用；按钮本身不另设） */
  testId?: string
}

/**
 * 分段控件：轨道灰底 + 选中项蓝底浅色，用于「平台部署 / 已有服务」「auto / off」这类少量互斥选项。
 *
 * 选中态用 `bg-primary-chip + text-primary-text`（蓝 = 当前选中，与侧栏导航 / 页签同一种语言）。
 * 原来的"白药丸 + 阴影"在浅灰轨道上几乎看不出哪一项生效（识图审计：Runner 目录的角色筛选
 * 被两位审阅者都判为"像列说明文字而不是筛选"）。焦点 `ring-[3px] ring-ring/50`。
 */
export function Segmented<T extends string>({
  value,
  onChange,
  options,
  className,
  ariaLabel,
  disabled,
  testId,
}: SegmentedProps<T>) {
  return (
    <div
      role="group"
      aria-label={ariaLabel}
      data-testid={testId}
      className={cn('inline-flex rounded-md bg-surface-3 p-0.5', disabled && 'opacity-50', className)}
    >
      {options.map((option) => {
        const active = option.value === value
        return (
          <button
            key={option.value}
            type="button"
            disabled={disabled}
            aria-pressed={active}
            onClick={() => onChange(option.value)}
            className={cn(
              'h-8 whitespace-nowrap rounded-sm px-3 text-xs transition-colors duration-150',
              'outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50',
              active ? 'bg-primary-chip font-medium text-primary-text' : 'text-fg-2 hover:text-fg disabled:cursor-not-allowed',
            )}
          >
            {option.label}
          </button>
        )
      })}
    </div>
  )
}
