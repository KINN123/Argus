import { Badge, Tag } from '@/components/ui/badge'
import { cn } from '@/lib/utils'
import { deployStateMeta, runnerStatusMeta, taskStatusMeta, waitingReasonLabel } from '@/lib/status'

/** 状态徽标三件套：Task / runner / Deploy。文字 + 色，不靠颜色单独表意。 */

/** 色点配色（表格状态格用）：跟 Badge 的 tone 一一对应。 */
const TONE_DOT: Record<string, string> = {
  info: 'bg-primary',
  ok: 'bg-success',
  err: 'bg-danger',
  warn: 'bg-warn',
  muted: 'bg-fg-3',
}

/**
 * 表格里的状态格：**色点 + 文字**（shadcn 表格惯例）。
 * 胶囊里塞图标 + 中文会显得拥挤；这里语义由文字承载，色点只做扫读锚点。
 */
export function TaskStatusDot({ status, className }: { status: string; className?: string }) {
  const meta = taskStatusMeta(status)
  return (
    <span
      className={cn('inline-flex items-center gap-1.5 whitespace-nowrap text-xs text-fg', className)}
      title={status}
    >
      <span className={cn('size-1.5 shrink-0 rounded-full', TONE_DOT[meta.tone] ?? TONE_DOT.muted)} aria-hidden />
      {meta.label}
    </span>
  )
}

export function TaskStatusBadge({ status, className }: { status: string; className?: string }) {
  const meta = taskStatusMeta(status)
  return (
    <Badge tone={meta.tone} showIcon className={className} title={status}>
      {meta.label}
    </Badge>
  )
}

export function RunnerStatusBadge({ status, className }: { status: string; className?: string }) {
  const meta = runnerStatusMeta(status)
  return (
    <Badge tone={meta.tone} showIcon className={className} title={status}>
      {meta.label}
    </Badge>
  )
}

export function DeployStateBadge({ state, className }: { state: string | null | undefined; className?: string }) {
  const meta = deployStateMeta(state)
  return (
    <Badge tone={meta.tone} showIcon className={className} title={state ?? undefined}>
      {meta.label}
    </Badge>
  )
}

/** 排队原因（waiting_reason）的中文胶囊。 */
export function WaitingReasonTag({ reason }: { reason: string | null | undefined }) {
  const label = waitingReasonLabel(reason)
  if (!label) return null
  return <Tag>{label}</Tag>
}
