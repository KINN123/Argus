import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Field, Input, Select } from '@/components/ui/input'
import type { RunnerParameter } from '@/api/types'

/** 单个参数的展示文案覆盖（D-81 表单的"清晰简洁"层）：不给就回退参数名 + description 首句。 */
export interface ParamFieldCopy {
  /** 中文标签；参数名会以 mono 小字跟在后面（对得上 runner.yaml / 抽屉里的 schema） */
  label?: string
  /** 显式 `null` = 不要 hint（比 `undefined`「回退 description 首句」更强） */
  hint?: ReactNode | null
  placeholder?: string
  /** 在两列网格里占满整行（默认占一半） */
  full?: boolean
  /** 展示顺序（小的在前；缺省按 runner.yaml 声明顺序） */
  order?: number
}

/**
 * jsonl 输入的**参数表单**（D-81 的 `enum_source` 扩展，2026-11-30）。
 *
 * 平台仍然"不渲染表单"的边界不变：这里只是把 `runner.yaml.parameters` 已声明的 schema
 * 做成输入控件，产出依旧是**单行 JSONL 原文**（提交体 `deploy.input` / `runners[].input`
 * 不出现结构化字段）。因此：
 *   - 表单与原文双向同步：外部（重试回填 / 粘贴）改了 `value`，表单跟着重建；
 *   - 未声明的字段不显示，也不会被表单丢掉（解析时原样保留）；
 *   - `enum_source: model_catalog` 的参数渲染"下拉 + ☐ 自定义"，没有列表时退化为手输。
 */
export function RunnerParamForm({
  parameters,
  value,
  onChange,
  modelOptions = [],
  modelMountPath = '',
  testIdPrefix = 'param',
  invalid = false,
  anchorRef,
  fields,
}: {
  parameters: RunnerParameter[]
  value: string
  onChange: (raw: string) => void
  /** model_catalog 的可选值（完整路径，如 /models/Qwen3-32B） */
  modelOptions?: string[]
  modelMountPath?: string
  testIdPrefix?: string
  /** 表单整体有校验错误时，必填且为空的字段标 aria-invalid（错误摘要的「定位」也能找到它） */
  invalid?: boolean
  /** 错误定位锚点：优先挂到 `url` 参数（没有则第一个必填字段）的输入框上 */
  anchorRef?: (el: HTMLElement | null) => void
  /** 字段文案覆盖（中文标签 / 精简 hint / placeholder / 占行 / 顺序） */
  fields?: Record<string, ParamFieldCopy>
}) {
  // 按 copy.order 排序（缺省保持声明顺序）：让"整行字段"排到合适位置，两列网格不留空位
  const ordered = useMemo(() => {
    if (!fields) return parameters
    return parameters
      .map((p, index) => ({ p, order: fields[p.name]?.order ?? index }))
      .sort((a, b) => a.order - b.order)
      .map(({ p }) => p)
  }, [parameters, fields])
  /** 原文里未声明的字段：表单不动它们，提交时原样带回 */
  const extras = useRef<Record<string, unknown>>({})
  const lastEmitted = useRef<string | null>(null)
  const [values, setValues] = useState<Record<string, string>>(() => parseValues(value, parameters))
  const [customModel, setCustomModel] = useState<Record<string, boolean>>({})

  // 外部改了原文（重试回填、粘贴 JSONL）→ 重建表单；自己 emit 的改动不回灌，避免光标跳动
  useEffect(() => {
    if (value === lastEmitted.current) return
    const parsed = parseRaw(value)
    extras.current = parsed.extras
    setValues(parsed.values)
    const custom: Record<string, boolean> = {}
    for (const p of parameters) {
      if (p.enum_source !== 'model_catalog') continue
      const current = parsed.values[p.name] ?? ''
      if (current && !modelOptions.includes(current)) custom[p.name] = true
    }
    setCustomModel(custom)
    // 只按 value 重建：parameters/modelOptions 的变化不应覆盖用户正在输入的内容
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value])

  const emit = (next: Record<string, string>) => {
    const obj: Record<string, unknown> = { ...extras.current }
    for (const p of parameters) {
      const raw = (next[p.name] ?? '').trim()
      if (raw === '') {
        delete obj[p.name]
        continue
      }
      if (p.type === 'integer' || p.type === 'number') {
        const n = Number(raw)
        if (Number.isFinite(n)) obj[p.name] = n
        continue
      }
      if (p.type === 'boolean') {
        obj[p.name] = raw === 'true'
        continue
      }
      obj[p.name] = raw
    }
    const text = Object.keys(obj).length > 0 ? JSON.stringify(obj) : ''
    lastEmitted.current = text
    onChange(text)
  }

  const setField = (name: string, next: string) => {
    const merged = { ...values, [name]: next }
    setValues(merged)
    emit(merged)
  }

  /** 错误定位锚点：`url` 参数优先，否则第一个必填参数 */
  const anchorName = parameters.some((p) => p.name === 'url')
    ? 'url'
    : parameters.find((p) => p.required)?.name
  const fieldInvalid = (p: RunnerParameter) => invalid && !!p.required && !(values[p.name] ?? '').trim()

  return (
    <div className="flex flex-col gap-3" data-testid={`${testIdPrefix}-form`}>
      <div className="grid gap-3 sm:grid-cols-2">
        {ordered.map((p) => {
          const id = `${testIdPrefix}-${p.name}`
          const copy = fields?.[p.name]
          // 有中文文案时，参数名以 mono 小字跟在后面（与 runner.yaml / 抽屉 schema 对得上）
          const labelNode = (
            <>
              {copy?.label ?? p.name}
              {copy?.label ? (
                <code className="ml-1.5 font-mono text-2xs font-normal text-fg-3">{p.name}</code>
              ) : null}
            </>
          )
          const hint = copy && 'hint' in copy ? copy.hint : firstSentence(p.description)
          const fieldClass = copy?.full ? 'sm:col-span-2' : undefined

          // model_catalog：下拉 + ☐ 自定义（没有可选值时不渲染复选框，直接手输）
          if (p.enum_source === 'model_catalog') {
            const hasOptions = modelOptions.length > 0
            const custom = customModel[p.name] ?? false
            const current = values[p.name] ?? ''
            const inList = modelOptions.includes(current)
            // hint 只在**取不到列表**时说一句（用户得知道为什么是手输框）；列表正常时下拉
            // 本身就是说明，「来自 /models 挂载 · 缓存 5 分钟」是实现细节，不进表单（用户裁决 2026-12-01）。
            // copy.hint 允许显式 null 表示「不要 hint」。
            const modelHint =
              copy && 'hint' in copy
                ? copy.hint
                : hasOptions
                  ? null
                  : '暂时取不到 /models 列表，直接手填'
            return (
              <Field key={p.name} label={labelNode} hint={modelHint} htmlFor={id} className="sm:col-span-2">
                <div className="flex flex-col gap-2">
                  {hasOptions ? (
                    <div className="flex flex-wrap items-center gap-2">
                      <Select
                        id={id}
                        data-testid={`${testIdPrefix}-select-${p.name}`}
                        aria-label={`选择 ${p.name}`}
                        aria-invalid={fieldInvalid(p) || undefined}
                        value={custom || !inList ? '' : current}
                        disabled={custom}
                        onChange={(e) => setField(p.name, e.target.value)}
                        className="min-w-[16rem] flex-1"
                      >
                        <option value="">选择已有模型…</option>
                        {modelOptions.map((m) => (
                          <option key={m} value={m}>
                            {m.startsWith(modelMountPath + '/') ? m.slice(modelMountPath.length + 1) : m}
                          </option>
                        ))}
                      </Select>
                      <label className="inline-flex items-center gap-1.5 text-2xs text-fg-2">
                        <input
                          type="checkbox"
                          data-testid={`${testIdPrefix}-custom-${p.name}`}
                          checked={custom}
                          onChange={(e) => {
                            const on = e.target.checked
                            setCustomModel((prev) => ({ ...prev, [p.name]: on }))
                            if (!on && !inList) setField(p.name, '')
                          }}
                          className="size-3.5 rounded-sm border-line"
                        />
                        自定义{copy?.label ?? (p.name === 'model_path' ? '模型路径' : '值')}
                      </label>
                    </div>
                  ) : null}
                  {!hasOptions || custom ? (
                    <Input
                      id={hasOptions ? `${id}-custom` : id}
                      data-testid={`${testIdPrefix}-input-${p.name}`}
                      aria-invalid={fieldInvalid(p) || undefined}
                      ref={p.name === anchorName ? (anchorRef as never) : undefined}
                      value={current}
                      onChange={(e) => setField(p.name, e.target.value)}
                      placeholder={copy?.placeholder ?? '/models/Qwen3-32B'}
                      aria-label={p.name}
                    />
                  ) : null}
                </div>
              </Field>
            )
          }

          if (p.type === 'boolean') {
            return (
              <Field key={p.name} label={labelNode} hint={hint} htmlFor={id} className={fieldClass}>
                <Select
                  id={id}
                  data-testid={`${testIdPrefix}-input-${p.name}`}
                  aria-invalid={fieldInvalid(p) || undefined}
                  value={values[p.name] ?? ''}
                  onChange={(e) => setField(p.name, e.target.value)}
                >
                  <option value="">（默认）</option>
                  <option value="true">true</option>
                  <option value="false">false</option>
                </Select>
              </Field>
            )
          }

          return (
            <Field key={p.name} label={labelNode} hint={hint} htmlFor={id} className={fieldClass}>
              <Input
                id={id}
                data-testid={`${testIdPrefix}-input-${p.name}`}
                type={p.type === 'integer' || p.type === 'number' ? 'number' : 'text'}
                aria-invalid={fieldInvalid(p) || undefined}
                ref={p.name === anchorName ? anchorRef : undefined}
                value={values[p.name] ?? ''}
                onChange={(e) => setField(p.name, e.target.value)}
                placeholder={copy?.placeholder ?? (p.type === 'integer' || p.type === 'number' ? String(p.default ?? '') : '')}
              />
            </Field>
          )
        })}
      </div>
    </div>
  )
}

/** 从单行 JSONL 原文解析出 { 已声明字段: 字符串值 } 与未声明的其余字段。 */
function parseRaw(raw: string): { values: Record<string, string>; extras: Record<string, unknown> } {
  const line = raw.trim().split('\n')[0]?.trim() ?? ''
  if (!line) return { values: {}, extras: {} }
  try {
    const obj: unknown = JSON.parse(line)
    if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return { values: {}, extras: {} }
    const values: Record<string, string> = {}
    for (const [k, v] of Object.entries(obj as Record<string, unknown>)) {
      if (v === null || v === undefined) continue
      values[k] = typeof v === 'object' ? JSON.stringify(v) : String(v)
    }
    return { values, extras: obj as Record<string, unknown> }
  } catch {
    return { values: {}, extras: {} }
  }
}

function parseValues(raw: string, parameters: RunnerParameter[]): Record<string, string> {
  const parsed = parseRaw(raw)
  const values: Record<string, string> = {}
  for (const p of parameters) {
    const v = parsed.values[p.name]
    if (v !== undefined) values[p.name] = v
  }
  return values
}

/** description 的第一句（按 ；/。切）：hint 只留一句，整段语义归抽屉里的「参数与详情」。 */
function firstSentence(text?: string): string {
  if (!text) return ''
  return (text.split(/[；。]/)[0] ?? '').trim()
}
