import { useEffect, useRef, useState } from 'react'
import { ParamHelp } from '@/components/app/param-field-shared'
import { StackFieldTree } from '@/components/app/StackFieldTree'
import { StackRolesEditor } from '@/components/app/StackRolesEditor'
import { MANAGED_TOP_KEYS, TOP_FIELD_COPY } from '@/components/app/stack-field-copy'
import { exampleFromPlaceholder, stackHints, type StackExample } from '@/components/app/stack-guidance'
import { Input, Select } from '@/components/ui/input'
import { MarkdownView } from '@/components/ui/markdown-view'
import { useToast } from '@/components/ui/toast'
import { editYamlDocument, stackView, type YamlChange } from '@/lib/yaml-doc'

/**
 * uc-stack 部署描述的结构化视图（D-90）。
 *
 * 提交仍是**同一个 `deploy.input` 原文**：这里每次编辑都从原文重新解析，把 `YamlChange`
 * 打到 YAML AST 上再整体写回——语义、注释、锚点、键序不丢，字节级格式不保证。
 * 锚点共享的子树拒绝结构化编辑（会连带改掉其他引用），提示回原文模式。
 *
 * 指引来自 runner.yaml（不是这里编的）：
 *   - `description`（「写 values 的要点 A–F」）整段渲染成「怎么填」面板；
 *   - `placeholder`（实测跑通的一份 values）解析成**示例值**：字段占位、按示例补全角色、资源键候选。
 * 另有非拦截的提交前提示（缺 service.role / 缺端口 / 缺队列…）——只提醒，语义校验仍归 runner。
 */
export function StackValuesInput({
  value,
  onChange,
  testId = 'stack-values-input',
  ariaLabel = '部署描述结构化编辑',
  onInvalidValue,
  runnerDescription,
  runnerPlaceholder,
}: {
  value: string
  onChange: (next: string) => void
  testId?: string
  ariaLabel?: string
  /** 原文变成无法安全映射的形态时调用（外层据此切回原文模式） */
  onInvalidValue: () => void
  /** runner.yaml 的 description（「写 values 的要点」，权威指引） */
  runnerDescription?: string
  /** runner.yaml 的 placeholder（实测跑通的整份 values，示例值来源） */
  runnerPlaceholder?: string
}) {
  const toast = useToast()
  const lastEmitted = useRef(value)
  // 视图只从原文派生：进入结构化模式时原文必然可解析（外层有护栏）。
  const [parsed, setParsed] = useState(() => stackView(value))
  const [example] = useState<StackExample | null>(() => exampleFromPlaceholder(runnerPlaceholder))

  useEffect(() => {
    if (value === lastEmitted.current) return
    const next = stackView(value)
    if (!next.ok || next.view.rolesError) {
      // 外部改了原文（粘贴 / 切回原文再改）：不能静默转换，交回原文模式。
      onInvalidValue()
      return
    }
    setParsed(next)
  }, [value, onInvalidValue])

  if (!parsed.ok) {
    return (
      <p role="alert" data-testid={`${testId}-invalid`} className="text-xs text-danger-text">
        原文无法解析为部署描述，已切回原文模式。
      </p>
    )
  }
  const current = parsed.view

  const commit = (changes: YamlChange[]) => {
    const result = editYamlDocument(value, changes)
    if (!result.ok) {
      toast({ title: '这次修改没有写入', description: result.message, tone: 'warn' })
      return
    }
    const next = stackView(result.text)
    lastEmitted.current = result.text
    if (next.ok) setParsed(next)
    onChange(result.text)
  }

  const service = asObject(current.values['service'])
  const monitoring = asObject(current.values['monitoring'])
  const serviceMonitor = asObject(monitoring['serviceMonitor'])
  const environment = asObject(current.values['environment'])
  const gang = Array.isArray(current.values['gang']) ? (current.values['gang'] as unknown[]) : []
  const monitoringRoles = Array.isArray(monitoring['roles']) ? (monitoring['roles'] as unknown[]) : []
  const roleNames = current.roles.map((role) => role.name)
  const hints = stackHints(current)

  const toggleInList = (path: YamlChange['path'], list: unknown[], name: string, checked: boolean) => {
    const next = checked ? [...list, name] : list.filter((item) => item !== name)
    commit([{ path, value: next }])
  }

  return (
    <div className="flex flex-col gap-4" data-testid={testId}>
      {/* 隐藏的原文通道：测试与读屏用它核对"结构化编辑写回的就是提交原文" */}
      <textarea
        className="sr-only"
        tabIndex={-1}
        aria-label={`${ariaLabel} 值`}
        data-testid={`${testId}-value`}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />

      {/* 怎么填：runner.yaml 的权威说明（默认收起，点开看要点 A–F） */}
      {runnerDescription?.trim() ? (
        <details open className="rounded-md border border-line bg-surface-2 px-3 py-2" data-testid={`${testId}-guide`}>
          <summary className="cursor-pointer text-xs font-medium text-fg-2">
            怎么填（来自 runner.yaml 的「写 values 的要点」）
          </summary>
          <div className="mt-2 max-h-80 overflow-auto">
            <MarkdownView compact source={runnerDescription} />
          </div>
        </details>
      ) : null}

      {/* 提交前提示：只提醒，不拦截 */}
      {hints.length > 0 ? (
        <ul
          data-testid={`${testId}-hints`}
          className="flex flex-col gap-1 rounded-md border border-line bg-surface-2 px-3 py-2"
        >
          <li className="text-2xs text-fg-3">提交前提示（不拦截提交；语义校验仍由 runner 与 Genet 负责）</li>
          {hints.map((hint, index) => (
            <li key={`${hint.scope}-${index}`} className="text-xs text-fg-2">
              · {hint.text}
            </li>
          ))}
        </ul>
      ) : null}

      {current.rolesError ? (
        <p role="alert" data-testid={`${testId}-roles-error`} className="text-xs text-danger-text">
          {current.rolesError}。请到原文模式修正。
        </p>
      ) : null}

      <section className="flex flex-col gap-2">
        <h4 className="text-xs font-medium text-fg-2">角色（roles）</h4>
        <StackRolesEditor
          roles={current.roles}
          values={current.values}
          commit={commit}
          testId={`${testId}-roles`}
          example={example}
        />
      </section>

      <section className="flex flex-col gap-3 rounded-md border border-line p-3">
        <h4 className="text-xs font-medium text-fg-2">方案关系</h4>

        {/* service */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{topCopy('service').label}</span>
            <ParamHelp name="service" text={topCopy('service').hint} />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Select
              aria-label="服务入口角色"
              data-testid={`${testId}-service-role`}
              className="w-48"
              value={typeof service['role'] === 'string' ? (service['role'] as string) : ''}
              onChange={(event) =>
                commit([
                  {
                    path: ['service', 'role'],
                    value: event.target.value === '' ? undefined : event.target.value,
                  },
                ])
              }
            >
              <option value="">（未声明）</option>
              {roleNames.map((name) => (
                <option key={name} value={name}>{name}</option>
              ))}
            </Select>
            <Input
              aria-label="Service 类型"
              className="w-40"
              placeholder={exampleTextOf(example?.view.values['service'], 'type') ?? 'ClusterIP'}
              value={typeof service['type'] === 'string' ? (service['type'] as string) : ''}
              onChange={(event) =>
                commit([{ path: ['service', 'type'], value: event.target.value === '' ? undefined : event.target.value }])
              }
            />
            <Input
              aria-label="Service 端口"
              className="w-28"
              inputMode="numeric"
              placeholder={exampleTextOf(example?.view.values['service'], 'port') ?? '80'}
              value={service['port'] === undefined || service['port'] === null ? '' : String(service['port'])}
              onChange={(event) => {
                const raw = event.target.value.trim()
                if (raw === '') {
                  commit([{ path: ['service', 'port'], value: undefined }])
                  return
                }
                const numeric = Number(raw)
                if (Number.isNaN(numeric)) return
                commit([{ path: ['service', 'port'], value: numeric }])
              }}
            />
          </div>
        </div>

        {/* gang */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{topCopy('gang').label}</span>
            <ParamHelp name="gang" text={topCopy('gang').hint} />
          </div>
          <div className="flex flex-wrap gap-3">
            {roleNames.length === 0 ? <span className="text-2xs text-fg-3">先添加角色</span> : null}
            {roleNames.map((name) => (
              <label key={name} className="inline-flex items-center gap-1.5 text-xs text-fg-2">
                <input
                  type="checkbox"
                  checked={gang.includes(name)}
                  onChange={(event) => toggleInList(['gang'], gang, name, event.target.checked)}
                />
                {name}
              </label>
            ))}
          </div>
        </div>

        {/* monitoring */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{topCopy('monitoring').label}</span>
            <ParamHelp name="monitoring" text={topCopy('monitoring').hint} />
          </div>
          <div className="flex flex-wrap items-center gap-3">
            {roleNames.map((name) => (
              <label key={name} className="inline-flex items-center gap-1.5 text-xs text-fg-2">
                <input
                  type="checkbox"
                  checked={monitoringRoles.includes(name)}
                  onChange={(event) => toggleInList(['monitoring', 'roles'], monitoringRoles, name, event.target.checked)}
                />
                {name}
              </label>
            ))}
            <label className="inline-flex items-center gap-1.5 text-xs text-fg-2">
              <input
                type="checkbox"
                checked={serviceMonitor['enabled'] === true}
                onChange={(event) => commit([{ path: ['monitoring', 'serviceMonitor', 'enabled'], value: event.target.checked }])}
              />
              创建 ServiceMonitor
            </label>
          </div>
        </div>

        {/* environment.queue */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{topCopy('queue').label}</span>
            <ParamHelp name="environment.queue" text={topCopy('queue').hint} />
          </div>
          <Input
            aria-label="Volcano 队列"
            data-testid={`${testId}-queue`}
            className="w-64"
            placeholder={exampleTextOf(example?.view.values['environment'], 'queue') ?? topCopy('queue').placeholder}
            value={typeof environment['queue'] === 'string' ? (environment['queue'] as string) : ''}
            onChange={(event) =>
              commit([{ path: ['environment', 'queue'], value: event.target.value === '' ? undefined : event.target.value }])
            }
          />
        </div>
      </section>

      {/* 其余字段：通用字段树 */}
      <section className="flex flex-col gap-3">
        <h4 className="text-xs font-medium text-fg-2">其他方案字段</h4>
        {(['podDefaults', 'podOverrides', 'environment'] as const).map((key) => (
          <details key={key} className="rounded-md border border-line-soft px-2 py-1.5" data-testid={`${testId}-${key}`}>
            <summary className="flex cursor-pointer items-center gap-1 text-xs text-fg-2">
              <span>{topCopy(key).label}</span>
              <code className="font-mono text-2xs text-fg-3">{key}</code>
            </summary>
            <div className="mt-2">
              <StackFieldTree
                name={key}
                path={[key]}
                value={current.values[key]}
                commit={commit}
                hint={topCopy(key).hint}
                excluded={key === 'environment' ? ['queue'] : []}
                testId={`${testId}-${key}-tree`}
              />
            </div>
          </details>
        ))}

        <details className="rounded-md border border-line-soft px-2 py-1.5" data-testid={`${testId}-other`}>
          <summary className="cursor-pointer text-xs text-fg-2">其他顶层字段（不在上面表单里的键）</summary>
          <div className="mt-2">
            <StackFieldTree
              name="顶层"
              path={[]}
              value={current.values}
              commit={commit}
              excluded={MANAGED_TOP_KEYS}
              root
              testId={`${testId}-root-tree`}
            />
          </div>
        </details>
      </section>
    </div>
  )
}

/** noUncheckedIndexedAccess：文案表按 key 取，缺项回退到键名（不猜语义）。 */
function topCopy(key: string) {
  return TOP_FIELD_COPY[key] ?? { label: key, hint: '' }
}

/** 从示例对象里取一个键的可读文本（示例值优先于手写 placeholder）。 */
function exampleTextOf(container: unknown, key: string): string | undefined {
  if (typeof container !== 'object' || container === null || Array.isArray(container)) return undefined
  const value = (container as Record<string, unknown>)[key]
  if (value === undefined || value === null) return undefined
  if (typeof value === 'string') return value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  return undefined
}

function asObject(value: unknown): Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : {}
}
