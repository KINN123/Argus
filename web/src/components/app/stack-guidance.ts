import type { StackRole, StackView } from '@/lib/yaml-doc'
import { stackView } from '@/lib/yaml-doc'

/**
 * 结构化视图的**指引层**（D-90）。
 *
 * 指引不凭空编：`genet-deploy` 的 `runner.yaml` 里就有两样权威材料——
 *   - `placeholder`：**实测跑通**的一整份 values（单机 8 卡形态）；
 *   - `description`：「写 values 的要点 A–F」，是唯一权威副本。
 * 这里把 `placeholder` 解析成示例值，让每个字段都能显示"示例填什么"、提供"按示例补全"，
 * 并把 `description` 整段渲染成「怎么填」面板。字段文案（`stack-field-copy.ts`）只负责
 * 解释语义，具体值一律来自 runner.yaml。
 */

/** 从 runner.placeholder 解析出的示例。 */
export interface StackExample {
  view: StackView
  /** 示例里的第一个角色（按示例补全角色时用） */
  role: StackRole | null
  /** 示例里出现过的资源键（requests ∪ limits），作为资源键候选 */
  resourceKeys: string[]
  /** 示例里出现过的端口 */
  ports: number[]
}

export function exampleFromPlaceholder(placeholder: string | undefined): StackExample | null {
  if (!placeholder?.trim()) return null
  const parsed = stackView(placeholder)
  if (!parsed.ok || parsed.view.rolesError) return null
  const view = parsed.view
  const keys = new Set<string>()
  const ports = new Set<number>()
  for (const role of view.roles) {
    const resources = asObject(role['resources'])
    for (const bucket of ['requests', 'limits'] as const) {
      for (const key of Object.keys(asObject(resources[bucket]))) keys.add(key)
    }
    const http = asObject(role['http'])
    for (const port of asArray(http['ports'])) {
      if (typeof port === 'number') ports.add(port)
    }
  }
  return {
    view,
    role: view.roles[0] ?? null,
    resourceKeys: [...keys],
    ports: [...ports],
  }
}

/** 取示例里某个路径的值（用于 placeholder / "示例：xxx" 提示）。 */
export function exampleValue(example: StackExample | null, path: Array<string | number>): unknown {
  if (!example) return undefined
  let cur: unknown = example.view.values
  for (const seg of path) {
    if (cur === null || cur === undefined) return undefined
    if (typeof seg === 'number') {
      if (!Array.isArray(cur)) return undefined
      cur = cur[seg]
      continue
    }
    if (typeof cur !== 'object' || Array.isArray(cur)) return undefined
    cur = (cur as Record<string, unknown>)[seg]
  }
  return cur
}

/** 把示例值写成一行可读文本（给 placeholder / 提示用）。 */
export function exampleText(value: unknown): string | undefined {
  if (value === undefined || value === null) return undefined
  if (typeof value === 'string') return value.includes('\n') ? value.split('\n')[0] + ' …' : value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  if (Array.isArray(value)) return value.map((item) => exampleText(item) ?? '').join(', ')
  return undefined
}

/** 按示例补全一个角色时要用到的键（只补**当前角色缺失**的键，不覆盖已填内容）。 */
export const ROLE_FILL_KEYS = ['image', 'replicas', 'podsPerInstance', 'launch', 'http', 'resources', 'script', 'files'] as const

/** 提交前提示（非拦截）：镜像 runner 自己的 values 预检与 Genet 硬约束。 */
export interface StackHint {
  /** 提示归属：roles / service / environment */
  scope: 'roles' | 'service' | 'environment'
  text: string
}

/**
 * 提示只**提醒**，不拦截提交：语义校验仍归 runner（`values-check`）与 Genet。
 * 这里覆盖的是「白等几小时」和「POST 前就被拒」两类最贵的错。
 */
export function stackHints(view: StackView): StackHint[] {
  const hints: StackHint[] = []
  const roleNames = view.roles.map((role) => role.name)
  const service = asObject(view.values['service'])
  const serviceRole = typeof service['role'] === 'string' ? (service['role'] as string) : ''
  const environment = asObject(view.values['environment'])
  const queue = typeof environment['queue'] === 'string' ? (environment['queue'] as string) : ''

  if (view.roles.length === 0) {
    hints.push({ scope: 'roles', text: '还没有角色：至少要有一个角色（例：engine），否则 Genet 会拒绝部署' })
  }
  if (!serviceRole) {
    hints.push({
      scope: 'service',
      text: '缺 service.role：Genet 只认它生成的 <release>-api Service，没有就永远等不到就绪（runner 会在提交前直接拒绝）',
    })
  } else if (!roleNames.includes(serviceRole)) {
    hints.push({ scope: 'service', text: `service.role 指向 ${serviceRole}，但角色列表里没有这个名字` })
  }
  if (view.roles.length > 0 && !view.roles.some((role) => asArray(asObject(role['http'])['ports']).length > 0)) {
    hints.push({
      scope: 'roles',
      text: '没有任何角色声明 http.ports：runner 预检会直接拒绝（hostNetwork 下端口就是节点端口）',
    })
  }
  if (!queue) {
    hints.push({ scope: 'environment', text: '缺 environment.queue：Volcano 队列不存在时 Pod 会永久 Pending' })
  }
  for (const role of view.roles) {
    if (typeof role['image'] !== 'string' || !(role['image'] as string).trim()) {
      hints.push({ scope: 'roles', text: `角色 ${role.name} 没有填镜像` })
    }
    const script = role['script']
    const files = asObject(role['files'])
    const paths = typeof script === 'string' ? [script] : Object.values(asObject(script)).filter((v): v is string => typeof v === 'string')
    for (const path of paths) {
      if (path && !(path in files)) {
        hints.push({ scope: 'roles', text: `角色 ${role.name} 的启动命令 ${path} 不在「文件」里，Genet 渲染时找不到它` })
      }
    }
    const resources = asObject(role['resources'])
    const hasAccelerator = ['requests', 'limits'].some((bucket) =>
      Object.keys(asObject(resources[bucket])).some((key) => key.includes('/')),
    )
    if (/(engine|prefill|decode)/.test(role.name) && !hasAccelerator) {
      hints.push({
        scope: 'roles',
        text: `角色 ${role.name} 的资源里没有加速卡：compute 角色按名字判定，缺卡会被 Genet 拒（400 compute role requires an accelerator）`,
      })
    }
  }
  return hints
}

function asObject(value: unknown): Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : {}
}

function asArray(value: unknown): unknown[] {
  return Array.isArray(value) ? value : []
}
