import type { RunnerPodSnapshot } from '@/api/types'

/**
 * 把 Pod 快照变成日志面板等待态的说明（#178）：一行标题「在等什么」+ 几行定位信息。
 * 观测不可用（available=false）时只说「观测不可用 + 原因」，不编 Pod 信息。
 */
export function podPendingLines(snap: RunnerPodSnapshot | null | undefined): { title: string; lines: string[] } | null {
  if (!snap) return null
  if (!snap.available) {
    const why = snap.reason === 'disabled' ? '未接 K8s' : snap.reason === 'forbidden' ? '无权限读 Pod' : 'K8s 不可达'
    return { title: '等待 Pod 就绪，暂无日志', lines: [`Pod 信息=${why}，无法观测`] }
  }
  const blocking = snap.blocking ? `：${blockingLabel(snap.blocking)}` : ''
  const title = snap.pod ? `Pod ${snap.phase || 'Pending'}${blocking}` : `等待 Pod 就绪${blocking}`
  const lines: string[] = []
  if (snap.pod) {
    lines.push(`Pod=${snap.pod.name}`)
    lines.push(`命名空间=${snap.pod.namespace}`)
    if (snap.pod.node) lines.push(`节点=${snap.pod.node}`)
    lines.push(`已等待=${humanSeconds(snap.pod.queued_for_seconds)}`)
    const waiting = snap.pod.containers.find((c) => c.reason && !c.ready)
    if (waiting) lines.push(`容器=${waiting.name}（${waiting.reason}）`)
  } else {
    lines.push('Job 已提交，Pod 尚未创建')
  }
  return { title, lines }
}

/** 等待态里最值得看的几条事件（Warning 优先，最多 3 条）。 */
export function podPendingEvents(snap: RunnerPodSnapshot | null | undefined): string[] {
  if (!snap || !snap.available || snap.events.length === 0) return []
  const sorted = [...snap.events].sort((a, b) => (a.type === 'Warning' ? -1 : 1) - (b.type === 'Warning' ? -1 : 1))
  return sorted.slice(0, 3).map((e) => `${e.reason}: ${e.message}`)
}

const BLOCKING_LABEL: Record<string, string> = {
  ImagePullBackOff: '拉镜像失败',
  ErrImagePull: '拉镜像失败',
  ImagePullSlow: '镜像较大，拉取中',
  CreateContainerConfigError: '容器配置错误',
  CreateContainerError: '创建容器失败',
  PodInitializing: '初始化中',
  ContainerCreating: '创建容器中',
  pending: '排队中',
  unknown: '状态未知',
  job_not_submitted_or_pod_not_created: 'Job 已提交，等 Pod 创建',
  OOMKilled: '内存超限被杀',
}

function blockingLabel(key: string): string {
  if (BLOCKING_LABEL[key]) return `${BLOCKING_LABEL[key]}（${key}）`
  if (key.startsWith('unscheduled: ')) return `调度不上（${key.slice('unscheduled: '.length)}）`
  return key
}

function humanSeconds(s: number): string {
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m${s % 60}s`
  return `${Math.floor(s / 3600)}h${Math.floor((s % 3600) / 60)}m`
}
