import { useState } from 'react'
import { ArrowDown, ArrowUp, Plus, Trash2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Input, Select, Textarea } from '@/components/ui/input'
import { ParamHelp } from '@/components/app/param-field-shared'
import { formatPath, type YamlChange, type YamlPath } from '@/lib/yaml-doc'

/**
 * 通用字段树（D-90）：结构化视图里**没有专用控件**的字段都走这里。
 *
 * 语义（与 Genet 的 Stack 向导一致）：
 * - 增删键 / 列表项，切换类型（切换会**重置**该节点的值为该类型的初值）；
 * - **删除 = 恢复继承**（键从文档里消失，chart 默认值重新生效）；写 `null` / `{}` / `[]`
 *   是**显式值**，两者不同；
 * - 列表项可上移 / 下移（顺序对端口、挂载、启动顺序有意义）。
 *
 * 它只发出 `YamlChange`，由上层统一打到 YAML AST 上（注释 / 锚点 / 键序不丢）。
 */

export type FieldKind = 'string' | 'number' | 'boolean' | 'map' | 'list' | 'null'

const KIND_OPTIONS: Array<{ value: FieldKind; label: string }> = [
  { value: 'string', label: '文本' },
  { value: 'number', label: '数字' },
  { value: 'boolean', label: '布尔' },
  { value: 'map', label: '对象' },
  { value: 'list', label: '列表' },
  { value: 'null', label: 'null' },
]

export function valueKind(value: unknown): FieldKind {
  if (value === null) return 'null'
  if (Array.isArray(value)) return 'list'
  if (typeof value === 'boolean') return 'boolean'
  if (typeof value === 'number') return 'number'
  if (typeof value === 'object') return 'map'
  return 'string'
}

function initialValue(kind: FieldKind): unknown {
  switch (kind) {
    case 'string':
      return ''
    case 'number':
      return 0
    case 'boolean':
      return false
    case 'map':
      return {}
    case 'list':
      return []
    case 'null':
      return null
  }
}

export interface StackFieldTreeProps {
  /** 展示名（字段名或「其他方案字段」这类标题） */
  name: string
  /** 该节点在文档里的路径；根节点传 [] */
  path: YamlPath
  value: unknown
  commit: (changes: YamlChange[]) => void
  /** 该节点的问号说明（markdown）；空串 = 不显示问号 */
  hint?: string
  /** 由专用控件管理的键：不在树里显示、也不能新增同名键 */
  excluded?: readonly string[]
  /** 常用键候选（新增键时可选） */
  suggestions?: readonly string[]
  /** 根节点：不渲染自身的名字 / 类型 / 删除，只渲染子节点 */
  root?: boolean
  /** 缩进层级（内部递归用） */
  depth?: number
  testId: string
}

export function StackFieldTree({
  name,
  path,
  value,
  commit,
  hint = '',
  excluded = [],
  suggestions = [],
  root = false,
  depth = 0,
  testId,
}: StackFieldTreeProps) {
  const kind = valueKind(value)
  const [newKey, setNewKey] = useState('')
  const [newKind, setNewKind] = useState<FieldKind>('string')
  const [keyError, setKeyError] = useState<string | null>(null)

  const children = kind === 'map' ? Object.entries(value as Record<string, unknown>) : []
  const items = kind === 'list' ? (value as unknown[]) : []

  const setSelf = (next: unknown) => commit([{ path, value: next }])
  const removeSelf = () => commit([{ path, value: undefined }])

  const addKey = () => {
    const key = newKey.trim()
    if (!key) {
      setKeyError('字段名不能为空')
      return
    }
    if (excluded.includes(key)) {
      setKeyError('这个字段由专用控件管理，请在上面的表单里改')
      return
    }
    if (children.some(([existing]) => existing === key)) {
      setKeyError('字段已存在')
      return
    }
    setKeyError(null)
    commit([{ path: [...path, key], value: initialValue(newKind) }])
    setNewKey('')
  }

  const addItem = () => commit([{ path: [...path, items.length], value: initialValue(newKind) }])

  const moveItem = (index: number, delta: number) => {
    const target = index + delta
    if (target < 0 || target >= items.length) return
    // 交换两项：一次提交里发两条 change，顺序即结果。
    commit([
      { path: [...path, index], value: items[target] },
      { path: [...path, target], value: items[index] },
    ])
  }

  const header = root ? null : (
    <div className="flex items-center gap-1.5">
      <code className="font-mono text-2xs text-fg-2">{name}</code>
      {hint ? <ParamHelp name={name} text={hint} /> : null}
      <Select
        aria-label={`${formatPath(path) || name} 类型`}
        value={kind}
        className="h-7 w-24 text-xs"
        onChange={(event) => setSelf(initialValue(event.target.value as FieldKind))}
      >
        {KIND_OPTIONS.map((option) => (
          <option key={option.value} value={option.value}>{option.label}</option>
        ))}
      </Select>
      <Button
        size="sm"
        variant="ghost"
        className="size-7 px-0"
        aria-label={`删除 ${formatPath(path) || name}（恢复继承）`}
        title="删除 = 恢复继承（chart 默认值重新生效）"
        data-testid={`${testId}-remove`}
        onClick={removeSelf}
      >
        <Trash2 aria-hidden />
      </Button>
    </div>
  )

  return (
    <div
      className={root ? 'flex flex-col gap-1.5' : 'flex flex-col gap-1.5 rounded-md border border-line-soft px-2 py-1.5'}
      data-testid={testId}
      style={root ? undefined : { marginLeft: depth > 0 ? 12 : 0 }}
    >
      {header}

      {kind === 'string' ? (
        typeof value === 'string' && value.includes('\n') ? (
          <Textarea
            aria-label={`${formatPath(path) || name} 内容`}
            value={value as string}
            rows={4}
            className="font-mono text-xs"
            onChange={(event) => setSelf(event.target.value)}
          />
        ) : (
          <Input
            aria-label={`${formatPath(path) || name} 内容`}
            value={String(value ?? '')}
            onChange={(event) => setSelf(event.target.value)}
          />
        )
      ) : null}

      {kind === 'number' ? (
        <Input
          aria-label={`${formatPath(path) || name} 数值`}
          inputMode="decimal"
          value={String(value ?? 0)}
          onChange={(event) => {
            const raw = event.target.value
            if (raw.trim() === '') return
            const numeric = Number(raw)
            if (Number.isNaN(numeric)) return
            setSelf(numeric)
          }}
        />
      ) : null}

      {kind === 'boolean' ? (
        <Select
          aria-label={`${formatPath(path) || name} 布尔值`}
          value={value === true ? 'true' : 'false'}
          onChange={(event) => setSelf(event.target.value === 'true')}
        >
          <option value="true">true</option>
          <option value="false">false</option>
        </Select>
      ) : null}

      {kind === 'null' ? (
        <p className="text-2xs text-fg-3">显式 null（与"删除该键"不同：null 会被写进文档）</p>
      ) : null}

      {kind === 'map' ? (
        <div className="flex flex-col gap-1.5">
          {children.length === 0 ? (
            <p className="text-2xs text-fg-3">空对象（显式值）</p>
          ) : null}
          {children.map(([key, child]) => (
            <StackFieldTree
              key={key}
              name={key}
              path={[...path, key]}
              value={child}
              commit={commit}
              depth={depth + 1}
              testId={`${testId}-${key}`}
            />
          ))}
          <div className="flex flex-wrap items-center gap-1.5">
            <Input
              aria-label={`${formatPath(path) || name} 新字段名`}
              value={newKey}
              placeholder="新字段名"
              className="h-7 w-40 text-xs"
              onChange={(event) => setNewKey(event.target.value)}
            />
            {suggestions.length > 0 ? (
              <Select
                aria-label={`${formatPath(path) || name} 常用字段`}
                value=""
                className="h-7 w-40 text-xs"
                onChange={(event) => {
                  if (event.target.value) setNewKey(event.target.value)
                }}
              >
                <option value="">常用字段…</option>
                {suggestions
                  .filter((key) => !children.some(([existing]) => existing === key) && !excluded.includes(key))
                  .map((key) => (
                    <option key={key} value={key}>{key}</option>
                  ))}
              </Select>
            ) : null}
            <Select
              aria-label={`${formatPath(path) || name} 新字段类型`}
              value={newKind}
              className="h-7 w-24 text-xs"
              onChange={(event) => setNewKind(event.target.value as FieldKind)}
            >
              {KIND_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>{option.label}</option>
              ))}
            </Select>
            <Button
              size="sm"
              variant="ghost"
              icon={<Plus className="size-3" aria-hidden />}
              data-testid={`${testId}-add-key`}
              onClick={addKey}
            >
              添加字段
            </Button>
          </div>
          {keyError ? <p role="alert" className="text-2xs text-danger-text">{keyError}</p> : null}
        </div>
      ) : null}

      {kind === 'list' ? (
        <div className="flex flex-col gap-1.5">
          {items.length === 0 ? <p className="text-2xs text-fg-3">空列表（显式值）</p> : null}
          {items.map((item, index) => (
            <div key={`${testId}-item-${index}`} className="flex items-start gap-1.5">
              <div className="min-w-0 flex-1">
                <StackFieldTree
                  name={`[${index}]`}
                  path={[...path, index]}
                  value={item}
                  commit={commit}
                  depth={depth + 1}
                  testId={`${testId}-item-${index}`}
                />
              </div>
              <div className="flex flex-col gap-1">
                <Button
                  size="sm"
                  variant="ghost"
                  className="size-7 px-0"
                  aria-label={`上移第 ${index + 1} 项`}
                  disabled={index === 0}
                  onClick={() => moveItem(index, -1)}
                >
                  <ArrowUp aria-hidden />
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  className="size-7 px-0"
                  aria-label={`下移第 ${index + 1} 项`}
                  disabled={index === items.length - 1}
                  onClick={() => moveItem(index, 1)}
                >
                  <ArrowDown aria-hidden />
                </Button>
              </div>
            </div>
          ))}
          <div className="flex flex-wrap items-center gap-1.5">
            <Select
              aria-label={`${formatPath(path) || name} 新列表项类型`}
              value={newKind}
              className="h-7 w-24 text-xs"
              onChange={(event) => setNewKind(event.target.value as FieldKind)}
            >
              {KIND_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>{option.label}</option>
              ))}
            </Select>
            <Button
              size="sm"
              variant="ghost"
              icon={<Plus className="size-3" aria-hidden />}
              data-testid={`${testId}-add-item`}
              onClick={addItem}
            >
              添加列表项
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  )
}
