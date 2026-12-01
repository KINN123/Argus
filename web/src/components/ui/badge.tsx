import type { HTMLAttributes, ReactNode } from 'react'
import { Clock3, X } from 'lucide-react'
import { cn } from '@/lib/utils'
import type { Tone } from '@/lib/status'

/**
 * 状态表达只有两种形态（2026-12-01 识图审计后收敛）：
 *
 *  - **普通态**（ok / info / primary / muted）= 色点 + 文字，**无底无框**。
 *    成功、执行中、就绪这类"不用管"的状态满屏都是，染底胶囊一多就成了色噪，
 *    而且胶囊长得像按钮（「▷ 执行中」被当成播放键）。
 *  - **注意态**（warn / err）= 柔和染底胶囊 + 图标。只有需要人看一眼的状态才占这个视觉权重：
 *    失败 / 跳过 / 排队中 / 未就绪 / 必填 / 凭据。
 *
 * 元信息（角色、输入格式、失败策略、计数、产物类型）不是状态：用纯文本或弱底 `Tag`，不要用 Badge。
 * 文字始终承担语义，颜色只做扫读锚点（design/impl/web-and-delivery §6 状态表达）。
 */
const DOT: Record<Tone, string> = {
  ok: 'bg-success',
  warn: 'bg-warn',
  err: 'bg-danger',
  info: 'bg-primary',
  primary: 'bg-primary',
  muted: 'bg-fg-3',
}

const ATTENTION: Record<'warn' | 'err', { icon: typeof X; className: string }> = {
  warn: { icon: Clock3, className: 'border-warn/20 bg-warn-chip text-warn-text' },
  err: { icon: X, className: 'border-danger/20 bg-danger-chip text-danger-text' },
}

export interface BadgeProps extends HTMLAttributes<HTMLSpanElement> {
  tone?: Tone
  children: ReactNode
}

export function Badge({ tone = 'muted', className, children, ...rest }: BadgeProps) {
  if (tone === 'warn' || tone === 'err') {
    const { icon: Icon, className: fill } = ATTENTION[tone]
    return (
      <span
        className={cn(
          'inline-flex h-6 shrink-0 items-center gap-1 whitespace-nowrap rounded-full border px-2 text-xs font-medium leading-none',
          '[&>svg]:pointer-events-none [&>svg]:size-3 [&>svg]:stroke-[2]',
          fill,
          className,
        )}
        data-tone={tone}
        {...rest}
      >
        <Icon aria-hidden />
        {children}
      </span>
    )
  }
  return (
    <span
      className={cn('inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap text-xs text-fg', className)}
      data-tone={tone}
      {...rest}
    >
      <span className={cn('size-1.5 shrink-0 rounded-full', DOT[tone])} aria-hidden />
      {children}
    </span>
  )
}

export interface TagProps extends HTMLAttributes<HTMLSpanElement> {
  /** 机器标识符（runner 名 / 版本 / 路径）：等宽 */
  mono?: boolean
  children: ReactNode
}

/**
 * 中性元信息标签（弱底、直角圆角）：给"不是状态但需要一点边界"的短标识用（角色、版本、文件类型）。
 * 能用纯文本就用纯文本；`mono` 的 ID / 路径在页头等显眼处直接写等宽文本即可，不必套 Tag——
 * 带底的 ID 看起来像可点的芯片。
 */
export function Tag({ mono = false, className, children, ...rest }: TagProps) {
  return (
    <span
      className={cn(
        'inline-flex h-5 max-w-full shrink-0 items-center gap-1 whitespace-nowrap rounded-sm px-1.5 text-2xs leading-none text-fg-3',
        'border border-line/70 bg-surface-2',
        mono && 'font-mono',
        className,
      )}
      {...rest}
    >
      {children}
    </span>
  )
}
