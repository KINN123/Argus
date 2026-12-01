import { useEffect, useRef, useState } from 'react'
import { Check, Copy } from 'lucide-react'
import { copyText } from '@/lib/utils'
import { cn } from '@/lib/utils'

export interface CopyButtonProps {
  /** 要复制的内容（Task ID / trace_id / 路径…） */
  value: string
  /** 无障碍名称与悬停提示，例如「复制 Task ID」 */
  label: string
  /** 复制成功的播报文案（读屏 + title） */
  copiedLabel?: string
  testId?: string
  className?: string
}

/**
 * 一键复制按钮：32px 的图标钮，复制后图标换成 ✓ 约 1.5s。
 *
 *  - 可点面积 32px（审计的 P1 线），图标钮一律带 `aria-label`；
 *  - 结果用 `role="status"` 播报，不弹 toast——复制是"顺手"的动作，不该抢注意力；
 *  - 剪贴板不可用（http / 权限策略）时 `copyText` 自己会退回 execCommand，
 *    两条路都失败就保持原图标，不显示假的"已复制"。
 */
export function CopyButton({ value, label, copiedLabel = '已复制', testId, className }: CopyButtonProps) {
  const [copied, setCopied] = useState(false)
  const timer = useRef<number | null>(null)

  useEffect(
    () => () => {
      if (timer.current !== null) window.clearTimeout(timer.current)
    },
    [],
  )

  const onClick = async () => {
    const ok = await copyText(value)
    if (!ok) return
    setCopied(true)
    if (timer.current !== null) window.clearTimeout(timer.current)
    timer.current = window.setTimeout(() => setCopied(false), 1500)
  }

  return (
    <button
      type="button"
      data-testid={testId}
      aria-label={label}
      title={copied ? copiedLabel : label}
      data-copied={copied || undefined}
      onClick={() => void onClick()}
      className={cn(
        'inline-flex size-8 shrink-0 items-center justify-center rounded-md text-fg-3 transition-colors duration-150',
        'outline-none hover:bg-line-soft hover:text-fg focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50',
        copied && 'text-success-text',
        className,
      )}
    >
      {copied ? <Check className="size-3.5" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
      <span role="status" className="sr-only">
        {copied ? copiedLabel : ''}
      </span>
    </button>
  )
}
