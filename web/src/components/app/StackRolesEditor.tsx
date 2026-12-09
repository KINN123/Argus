import { useState } from 'react'
import { ArrowDown, ArrowUp, Plus, Trash2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useToast } from '@/components/ui/toast'
import { Input, Select, Textarea } from '@/components/ui/input'
import { ParamHelp } from '@/components/app/param-field-shared'
import { StackFieldTree } from '@/components/app/StackFieldTree'
import { StackImagePicker } from '@/components/app/StackImagePicker'
import {
  LAUNCH_OPTIONS,
  MANAGED_ROLE_KEYS,
  RESOURCE_KEY_SUGGESTIONS,
  ROLE_FIELD_COPY,
  SERVING_PODS_OPTIONS,
} from '@/components/app/stack-field-copy'
import { ROLE_FILL_KEYS, type StackExample } from '@/components/app/stack-guidance'
import type { StackRole, YamlChange, YamlPath } from '@/lib/yaml-doc'

/**
 * 角色列表与角色表单（D-90 第一版范围）。
 *
 * 覆盖：名称 / 镜像（含镜像仓选择器）/ 规模 / `launch` / `http.ports` + `servingPods` /
 * `resources.requests|limits` / `script` + `files` / `dependencies`；角色上的其余字段
 * （storage / affinity / leaderWorkerPattern / 任意扩展键）交给通用字段树。
 *
 * **不做**业务校验：`service.role`、`roles[].http.ports` 之类的语义仍由 runner 预检负责。
 */

function copy(key: string) {
  // noUncheckedIndexedAccess：文案表按 key 取，缺项回退到键名（不猜语义）。
  return ROLE_FIELD_COPY[key] ?? { label: key, hint: '' }
}

/** 文本 → 与原值同类型的标量（原值是数字且文本像数字就写数字，避免无意义的类型翻转）。 */
function scalarLike(original: unknown, raw: string): unknown {
  if (typeof original === 'number') {
    const numeric = Number(raw)
    if (raw.trim() !== '' && !Number.isNaN(numeric)) return numeric
  }
  return raw
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export function StackRolesEditor({
  roles,
  values,
  commit,
  testId,
  example,
}: {
  roles: StackRole[]
  /** 顶层值（改名时要同步 gang / service.role / monitoring.roles 里的引用） */
  values: Record<string, unknown>
  commit: (changes: YamlChange[]) => void
  testId: string
  /** runner.yaml placeholder 解析出的示例（示例值与「按示例补全」的数据来源） */
  example: StackExample | null
}) {
  const toast = useToast()
  const [selected, setSelected] = useState(0)
  const [pickerOpen, setPickerOpen] = useState(false)
  const [newPort, setNewPort] = useState('')
  const [newFilePath, setNewFilePath] = useState('')
  const [newResourceKey, setNewResourceKey] = useState('')
  const [newResourceValue, setNewResourceValue] = useState('')

  const index = Math.min(selected, Math.max(roles.length - 1, 0))
  const role = roles[index]
  const roleNames = roles.map((item) => item.name)

  const rolePath = (key: string): YamlPath => ['roles', index, key]

  const addRole = () => {
    let name = `role-${roles.length + 1}`
    let suffix = roles.length + 1
    while (roleNames.includes(name)) {
      suffix += 1
      name = `role-${suffix}`
    }
    commit([{ path: ['roles', roles.length], value: { name } }])
    setSelected(roles.length)
  }

  const removeRole = (target: number) => {
    commit([{ path: ['roles', target], value: undefined }])
    setSelected(0)
  }

  const moveRole = (target: number, delta: number) => {
    const next = target + delta
    if (next < 0 || next >= roles.length) return
    commit([
      { path: ['roles', target], value: roles[next] },
      { path: ['roles', next], value: roles[target] },
    ])
    setSelected(next)
  }

  /** 改名要同步已声明的引用（gang / service.role / monitoring.roles / 各角色 dependencies）。 */
  const renameRole = (oldName: string, nextName: string) => {
    if (nextName === oldName) return
    const changes: YamlChange[] = [{ path: rolePath('name'), value: nextName }]
    const swapInList = (path: YamlPath, list: unknown) => {
      if (!Array.isArray(list) || !list.includes(oldName)) return
      changes.push({ path, value: list.map((item) => (item === oldName ? nextName : item)) })
    }
    swapInList(['gang'], values['gang'])
    const monitoring = isPlainObject(values['monitoring']) ? values['monitoring'] : {}
    swapInList(['monitoring', 'roles'], monitoring['roles'])
    roles.forEach((item, i) => swapInList(['roles', i, 'dependencies'], item['dependencies']))
    const service = isPlainObject(values['service']) ? values['service'] : {}
    if (service['role'] === oldName) {
      changes.push({ path: ['service', 'role'], value: nextName })
    }
    commit(changes)
  }

  const exampleRole = example?.role ?? null
  const exampleText = (key: string): string | undefined => {
    const value = exampleRole?.[key]
    if (value === undefined || value === null) return undefined
    if (typeof value === 'string') return value.includes('\n') ? value.split('\n')[0] + ' …' : value
    if (typeof value === 'number' || typeof value === 'boolean') return String(value)
    return undefined
  }
  const examplePorts = example?.ports ?? []
  const resourceKeySuggestions = [...new Set([...(example?.resourceKeys ?? []), ...RESOURCE_KEY_SUGGESTIONS])]

  /** 按示例补全**当前角色缺失**的键（已填的不覆盖）。 */
  const fillFromExample = (target: StackRole) => {
    if (!exampleRole) return
    const changes: YamlChange[] = []
    for (const key of ROLE_FILL_KEYS) {
      if (target[key] !== undefined && target[key] !== null && target[key] !== '') continue
      const value = exampleRole[key]
      if (value === undefined) continue
      changes.push({ path: rolePath(key), value })
    }
    if (changes.length === 0) {
      toast({ title: '这个角色已经填全了', description: '示例里没有可补的字段', tone: 'ok' })
      return
    }
    commit(changes)
  }

  if (!role) {
    return (
      <div className="flex flex-col gap-2" data-testid={testId}>
        <p className="text-xs text-fg-3">还没有角色。空白方案从零个角色开始。</p>
        <Button size="sm" variant="ghost" icon={<Plus className="size-3" aria-hidden />} data-testid={`${testId}-add-role`} onClick={addRole}>
          添加角色
        </Button>
      </div>
    )
  }

  const http = isPlainObject(role['http']) ? role['http'] : {}
  const ports = Array.isArray(http['ports']) ? (http['ports'] as unknown[]) : []
  const resources = isPlainObject(role['resources']) ? role['resources'] : {}
  const requests = isPlainObject(resources['requests']) ? resources['requests'] : {}
  const limits = isPlainObject(resources['limits']) ? resources['limits'] : {}
  const files = isPlainObject(role['files']) ? role['files'] : {}
  const script = role['script']
  const dependencies = Array.isArray(role['dependencies']) ? (role['dependencies'] as unknown[]) : []

  const resourceRows = (bucket: 'requests' | 'limits') => {
    const entries = Object.entries(bucket === 'requests' ? requests : limits)
    const path = (key: string): YamlPath => rolePath('resources') .concat(bucket, key)
    return (
      <div className="flex flex-col gap-1.5">
        {entries.map(([key, value]) => (
          <div key={`${bucket}-${key}`} className="flex items-center gap-1.5">
            <code className="w-40 shrink-0 truncate font-mono text-2xs text-fg-2">{key}</code>
            <Input
              aria-label={`${bucket} ${key} 数量`}
              value={String(value ?? '')}
              onChange={(event) => commit([{ path: path(key), value: scalarLike(value, event.target.value) }])}
            />
            <Button
              size="sm"
              variant="ghost"
              className="size-8 px-0"
              aria-label={`移除 ${bucket} ${key}`}
              onClick={() => commit([{ path: path(key), value: undefined }])}
            >
              <Trash2 aria-hidden />
            </Button>
          </div>
        ))}
        <div className="flex flex-wrap items-center gap-1.5">
          <Input
            aria-label={`${bucket} 新资源键`}
            value={newResourceKey}
            placeholder="资源键（如 huawei.com/Ascend910）"
            className="h-7 w-56 text-xs"
            onChange={(event) => setNewResourceKey(event.target.value)}
          />
          <Select
            aria-label={`${bucket} 常用资源键`}
            value=""
            className="h-7 w-44 text-xs"
            onChange={(event) => {
              if (event.target.value) setNewResourceKey(event.target.value)
            }}
          >
            <option value="">常用键…</option>
            {resourceKeySuggestions.map((key) => (
              <option key={key} value={key}>{key}</option>
            ))}
          </Select>
          <Input
            aria-label={`${bucket} 新资源数量`}
            value={newResourceValue}
            placeholder='数量（如 "8"、256Gi）'
            className="h-7 w-40 text-xs"
            onChange={(event) => setNewResourceValue(event.target.value)}
          />
          <Button
            size="sm"
            variant="ghost"
            data-testid={`${testId}-${bucket}-add`}
            onClick={() => {
              const key = newResourceKey.trim()
              if (!key) return
              commit([{ path: path(key), value: newResourceValue }])
              setNewResourceKey('')
              setNewResourceValue('')
            }}
          >
            添加
          </Button>
        </div>
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-3" data-testid={testId}>
      {/* 角色列表 */}
      <div className="flex flex-wrap items-center gap-1.5">
        {roles.map((item, i) => (
          <button
            key={`${item.name}-${i}`}
            type="button"
            aria-pressed={i === index}
            data-testid={`${testId}-role-${i}`}
            className={
              i === index
                ? 'rounded-md bg-primary-chip px-2 py-1 font-mono text-xs text-primary-text'
                : 'rounded-md border border-line px-2 py-1 font-mono text-xs text-fg-2 hover:bg-line-soft'
            }
            onClick={() => setSelected(i)}
          >
            {item.name}
          </button>
        ))}
        <Button size="sm" variant="ghost" icon={<Plus className="size-3" aria-hidden />} data-testid={`${testId}-add-role`} onClick={addRole}>
          添加角色
        </Button>
      </div>

      {/* 选中角色：改名 / 换序 / 删除 */}
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="text-2xs text-fg-3">第 {index + 1} 个角色</span>
        <Button
          size="sm"
          variant="ghost"
          className="size-7 px-0"
          aria-label="上移角色"
          disabled={index === 0}
          onClick={() => moveRole(index, -1)}
        >
          <ArrowUp aria-hidden />
        </Button>
        <Button
          size="sm"
          variant="ghost"
          className="size-7 px-0"
          aria-label="下移角色"
          disabled={index === roles.length - 1}
          onClick={() => moveRole(index, 1)}
        >
          <ArrowDown aria-hidden />
        </Button>
        <Button
          size="sm"
          variant="ghost"
          aria-label={`删除角色 ${role.name}`}
          data-testid={`${testId}-remove-role`}
          onClick={() => removeRole(index)}
        >
          删除角色
        </Button>
        {exampleRole ? (
          <Button
            size="sm"
            variant="ghost"
            data-testid={`${testId}-fill-from-example`}
            title="用 runner.yaml 里实测跑通的示例值补全这个角色**还没填**的字段（已填的不覆盖）"
            onClick={() => fillFromExample(role)}
          >
            按示例补全这个角色
          </Button>
        ) : null}
      </div>

      <div className="flex flex-col gap-3 rounded-md border border-line p-3">
        {/* 名称 */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('name').label}</span>
            <ParamHelp name="roles[].name" text={copy('name').hint} />
          </div>
          <Input
            aria-label="角色名"
            data-testid={`${testId}-field-name`}
            value={role.name}
            placeholder={copy('name').placeholder}
            onChange={(event) => renameRole(role.name, event.target.value)}
          />
        </div>

        {/* 镜像 */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('image').label}</span>
            <ParamHelp name="roles[].image" text={copy('image').hint} />
          </div>
          <div className="flex items-center gap-1.5">
            <Input
              aria-label="镜像"
              data-testid={`${testId}-field-image`}
              value={String(role['image'] ?? '')}
              placeholder={exampleText('image') ?? copy('image').placeholder}
              onChange={(event) => commit([{ path: rolePath('image'), value: event.target.value }])}
            />
            <Button size="sm" variant="ghost" data-testid={`${testId}-pick-image`} onClick={() => setPickerOpen(true)}>
              从镜像仓选择
            </Button>
          </div>
        </div>

        {/* 规模 */}
        <div className="flex flex-wrap gap-3">
          {(['replicas', 'podsPerInstance'] as const).map((key) => (
            <div key={key} className="flex min-w-40 flex-col gap-1">
              <div className="flex items-center gap-1">
                <span className="text-xs font-medium text-fg-2">{copy(key).label}</span>
                <ParamHelp name={`roles[].${key}`} text={copy(key).hint} />
              </div>
              <Input
                aria-label={copy(key).label}
                data-testid={`${testId}-field-${key}`}
                inputMode="numeric"
                placeholder={exampleText(key) ?? copy(key).placeholder}
                value={role[key] === undefined || role[key] === null ? '' : String(role[key])}
                onChange={(event) => {
                  const raw = event.target.value.trim()
                  if (raw === '') {
                    commit([{ path: rolePath(key), value: undefined }])
                    return
                  }
                  const numeric = Number(raw)
                  if (Number.isNaN(numeric)) return
                  commit([{ path: rolePath(key), value: numeric }])
                }}
              />
            </div>
          ))}
        </div>

        {/* launch */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('launch').label}</span>
            <ParamHelp name="roles[].launch" text={copy('launch').hint} />
          </div>
          <Select
            aria-label="脚本调用方式"
            className="w-56"
            value={typeof role['launch'] === 'string' ? (role['launch'] as string) : ''}
            onChange={(event) =>
              commit([{ path: rolePath('launch'), value: event.target.value === '' ? undefined : event.target.value }])
            }
          >
            <option value="">（不写，继承默认 direct）</option>
            {LAUNCH_OPTIONS.map((option) => (
              <option key={option} value={option}>{option}</option>
            ))}
          </Select>
        </div>

        {/* http.ports / servingPods */}
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('http').label}</span>
            <ParamHelp name="roles[].http.ports" text={copy('http').hint} />
          </div>
          {ports.map((port, portIndex) => (
            <div key={`port-${portIndex}`} className="flex items-center gap-1.5">
              <Input
                aria-label={`端口 ${portIndex + 1}`}
                className="w-32"
                inputMode="numeric"
                value={String(port ?? '')}
                onChange={(event) => {
                  const numeric = Number(event.target.value)
                  if (event.target.value.trim() === '' || Number.isNaN(numeric)) return
                  commit([{ path: [...rolePath('http'), 'ports', portIndex], value: numeric }])
                }}
              />
              <Button
                size="sm"
                variant="ghost"
                className="size-8 px-0"
                aria-label={`移除端口 ${portIndex + 1}`}
                onClick={() => commit([{ path: [...rolePath('http'), 'ports', portIndex], value: undefined }])}
              >
                <Trash2 aria-hidden />
              </Button>
            </div>
          ))}
          <div className="flex items-center gap-1.5">
            <Input
              aria-label="新端口"
              className="w-32"
              inputMode="numeric"
              placeholder={examplePorts.length > 0 ? String(examplePorts[0]) : copy('http').placeholder}
              value={newPort}
              onChange={(event) => setNewPort(event.target.value)}
            />
            <Button
              size="sm"
              variant="ghost"
              data-testid={`${testId}-add-port`}
              onClick={() => {
                const numeric = Number(newPort)
                if (newPort.trim() === '' || Number.isNaN(numeric)) return
                commit([{ path: [...rolePath('http'), 'ports', ports.length], value: numeric }])
                setNewPort('')
              }}
            >
              添加端口
            </Button>
          </div>
          <div className="flex items-center gap-1.5">
            <span className="text-xs text-fg-2">{copy('servingPods').label}</span>
            <ParamHelp name="roles[].http.servingPods" text={copy('servingPods').hint} />
            <Select
              aria-label="提供服务的 Pod"
              className="w-56"
              value={typeof http['servingPods'] === 'string' ? (http['servingPods'] as string) : ''}
              onChange={(event) =>
                commit([
                  {
                    path: [...rolePath('http'), 'servingPods'],
                    value: event.target.value === '' ? undefined : event.target.value,
                  },
                ])
              }
            >
              <option value="">（不写）</option>
              {SERVING_PODS_OPTIONS.map((option) => (
                <option key={option} value={option}>{option}</option>
              ))}
            </Select>
          </div>
        </div>

        {/* 资源 */}
        <div className="flex flex-col gap-2">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('resources').label}</span>
            <ParamHelp name="roles[].resources" text={copy('resources').hint} />
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-2xs text-fg-3">requests（申请量）</span>
            {resourceRows('requests')}
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-2xs text-fg-3">limits（上限）</span>
            {resourceRows('limits')}
          </div>
        </div>

        {/* 启动与文件 */}
        <div className="flex flex-col gap-2">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('script').label}</span>
            <ParamHelp name="roles[].script" text={copy('script').hint} />
          </div>
          {isPlainObject(script) ? (
            <div className="flex flex-wrap gap-2">
              {(['leader', 'worker'] as const).map((slot) => (
                <Input
                  key={slot}
                  aria-label={`${slot} 启动脚本路径`}
                  className="w-64"
                  placeholder={`/uc-stack/${slot}.sh`}
                  value={String(script[slot] ?? '')}
                  onChange={(event) => commit([{ path: [...rolePath('script'), slot], value: event.target.value }])}
                />
              ))}
            </div>
          ) : (
            <Input
              aria-label="启动脚本路径"
              data-testid={`${testId}-field-script`}
              placeholder={exampleText('script') ?? copy('script').placeholder}
              value={typeof script === 'string' ? script : ''}
              onChange={(event) => commit([{ path: rolePath('script'), value: event.target.value }])}
            />
          )}

          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('files').label}</span>
            <ParamHelp name="roles[].files" text={copy('files').hint} />
          </div>
          {Object.entries(files).map(([path, body]) => (
            <div key={path} className="flex flex-col gap-1 rounded-md border border-line-soft p-2">
              <div className="flex items-center gap-1.5">
                <code className="min-w-0 flex-1 truncate font-mono text-2xs text-fg-2">{path}</code>
                <Button
                  size="sm"
                  variant="ghost"
                  className="size-7 px-0"
                  aria-label={`删除文件 ${path}`}
                  onClick={() => commit([{ path: [...rolePath('files'), path], value: undefined }])}
                >
                  <Trash2 aria-hidden />
                </Button>
              </div>
              <Textarea
                aria-label={`文件 ${path} 正文`}
                rows={6}
                className="font-mono text-xs"
                value={String(body ?? '')}
                onChange={(event) => commit([{ path: [...rolePath('files'), path], value: event.target.value }])}
              />
            </div>
          ))}
          <div className="flex items-center gap-1.5">
            <Input
              aria-label="新文件路径"
              className="w-64"
              placeholder={copy('files').placeholder}
              value={newFilePath}
              onChange={(event) => setNewFilePath(event.target.value)}
            />
            <Button
              size="sm"
              variant="ghost"
              data-testid={`${testId}-add-file`}
              onClick={() => {
                const path = newFilePath.trim()
                if (!path) return
                commit([{ path: [...rolePath('files'), path], value: '#!/usr/bin/env bash\n' }])
                setNewFilePath('')
              }}
            >
              添加文件
            </Button>
          </div>
        </div>

        {/* 依赖 */}
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-1">
            <span className="text-xs font-medium text-fg-2">{copy('dependencies').label}</span>
            <ParamHelp name="roles[].dependencies" text={copy('dependencies').hint} />
          </div>
          <div className="flex flex-wrap gap-3">
            {roleNames
              .filter((name) => name !== role.name)
              .map((name) => (
                <label key={name} className="inline-flex items-center gap-1.5 text-xs text-fg-2">
                  <input
                    type="checkbox"
                    checked={dependencies.includes(name)}
                    onChange={(event) => {
                      const next = event.target.checked
                        ? [...dependencies, name]
                        : dependencies.filter((item) => item !== name)
                      commit([{ path: rolePath('dependencies'), value: next }])
                    }}
                  />
                  {name}
                </label>
              ))}
            {roleNames.length <= 1 ? <span className="text-2xs text-fg-3">只有这一个角色，无可依赖对象</span> : null}
          </div>
        </div>

        {/* 其余角色字段 */}
        <details className="rounded-md border border-line-soft px-2 py-1.5" data-testid={`${testId}-role-other`}>
          <summary className="cursor-pointer text-xs text-fg-2">角色全部配置字段（storage / affinity / 其他扩展键）</summary>
          <div className="mt-2">
            <StackFieldTree
              name={`roles[${index}]`}
              path={['roles', index]}
              value={role}
              commit={commit}
              excluded={MANAGED_ROLE_KEYS}
              root
              testId={`${testId}-role-tree`}
            />
          </div>
        </details>
      </div>

      <StackImagePicker
        open={pickerOpen}
        onClose={() => setPickerOpen(false)}
        onSelect={(imageRef) => commit([{ path: rolePath('image'), value: imageRef }])}
      />
    </div>
  )
}
