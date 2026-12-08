import { useEffect, useRef, useState, type ReactNode } from 'react'
import { CircleHelp, Plus, Trash2 } from 'lucide-react'
import * as PopoverPrimitive from '@radix-ui/react-popover'
import {
  isInteger,
  isLosslessNumber,
  isNumber,
  parseLosslessNumber,
  parse as parseLosslessJson,
  stringify as stringifyLosslessJson,
} from 'lossless-json'
import type { RunnerParameter } from '@/api/types'
import { Button } from '@/components/ui/button'
import { Input, Label, Select, Textarea } from '@/components/ui/input'
import { MarkdownView } from '@/components/ui/markdown-view'
import { Table, TableWrap, TBody, TD, TH, THead, TR } from '@/components/ui/table'
import type { InputIssue } from '@/lib/input-validate'
import {
  addJsonlRecord,
  ensureJsonlRecord,
  jsonlRecordLine,
  jsonlRecords,
  parseJsonlDocument,
  removeJsonlRecord,
  serializeJsonlDocument,
  updateJsonlRecord,
  type JsonlDocument,
  type JsonlRecordNode,
} from '@/lib/jsonl-records'
import { cn } from '@/lib/utils'

/**
 * 通用 Runner JSONL 结构化视图：多记录共用一个 input 原文，平台不增加任何提交字段。
 * 现有 RunnerParamForm 仍服务 deploy 的单行特化表单；这里不复用其“只读首行”的序列化状态。
 */
export function RunnerStructuredInput({
  value,
  onChange,
  parameters,
  issues = [],
  modelOptions = [],
  ariaLabel,
  placeholder,
  testId = 'runner-structured-input',
  layout = 'compact',
  onInvalidValue,
}: {
  value: string
  onChange: (next: string) => void
  parameters: RunnerParameter[]
  issues?: InputIssue[]
  modelOptions?: string[]
  ariaLabel: string
  placeholder?: string
  testId?: string
  /** 展开弹窗使用一条记录一行的可编辑表格；正常态保持紧凑两列。 */
  layout?: 'compact' | 'table'
  /** 外部填入/粘贴产生非法原文时退回源码模式，绝不用空表单覆盖它。 */
  onInvalidValue: () => void
}) {
  const [document, setDocument] = useState<JsonlDocument>(() => {
    const parsed = parseJsonlDocument(value)
    return ensureJsonlRecord(parsed.ok ? parsed.document : { nodes: [], eol: '\n' })
  })
  const [selectedId, setSelectedId] = useState(() => jsonlRecords(document)[0]?.id ?? '')
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [addedFields, setAddedFields] = useState<Record<string, string[]>>({})
  const [tableFields, setTableFields] = useState<string[]>([])
  const [customModels, setCustomModels] = useState<Record<string, boolean>>({})
  const lastEmitted = useRef(value)

  // 示例填入、撤销、重试回填和隐藏 value 通道都属于外部原文变更。
  useEffect(() => {
    if (value === lastEmitted.current) return
    lastEmitted.current = value
    const parsed = parseJsonlDocument(value)
    if (!parsed.ok) {
      onInvalidValue()
      return
    }
    const next = ensureJsonlRecord(parsed.document)
    setDocument(next)
    setSelectedId(jsonlRecords(next)[0]?.id ?? '')
    setDrafts({})
    setAddedFields({})
    setTableFields([])
    setCustomModels({})
    // onInvalidValue 是父组件的稳定模式切换语义；只由外部 value 触发重建。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value])

  const commit = (next: JsonlDocument, select?: string) => {
    const normalized = ensureJsonlRecord(next)
    const text = serializeJsonlDocument(normalized)
    lastEmitted.current = text
    setDocument(normalized)
    if (select) setSelectedId(select)
    onChange(text)
  }

  const records = jsonlRecords(document)
  const selected = records.find((record) => record.id === selectedId) ?? records[0]
  if (!selected) return null
  const selectedIndex = records.findIndex((record) => record.id === selected.id)
  const added = addedFields[selected.id] ?? []
  const visible = parameters.filter(
    (param) => param.required === true || Object.hasOwn(selected.value, param.name) || added.includes(param.name),
  )
  const available = parameters.filter((param) => !visible.some((item) => item.name === param.name))
  const tableParameters = parameters.filter(
    (param) => param.required === true || tableFields.includes(param.name) || records.some((record) => Object.hasOwn(record.value, param.name)),
  )
  const tableAvailable = parameters.filter((param) => !tableParameters.some((item) => item.name === param.name))
  const knownNames = new Set(parameters.map((param) => param.name))
  const extras = Object.entries(selected.value).filter(([name]) => !knownNames.has(name))

  const fieldKey = (recordId: string, name: string) => `${recordId}:${name}`
  const fieldText = (record: JsonlRecordNode, param: RunnerParameter): string => {
    const key = fieldKey(record.id, param.name)
    if (Object.hasOwn(drafts, key)) return drafts[key] ?? ''
    const current = record.value[param.name]
    if (current === undefined) return ''
    if (typeof current === 'string') return current
    if (isLosslessNumber(current)) return current.toString()
    return stringifyLosslessJson(current) ?? String(current)
  }

  const writeField = (record: JsonlRecordNode, param: RunnerParameter, raw: string) => {
    // 布尔的“未填写”是字段缺失，不是空字符串；required 仍显示，表格可选列也保留。
    if (param.type === 'boolean' && raw === '') {
      removeField(record, param)
      return
    }
    const key = fieldKey(record.id, param.name)
    setDrafts((previous) => ({ ...previous, [key]: raw }))
    let nextValue: unknown = raw
    if (param.type === 'integer' || param.type === 'number') {
      const numeric = raw.trim()
      if (isNumber(numeric)) nextValue = parseLosslessNumber(numeric)
    } else if (param.type === 'boolean') {
      if (raw === 'true') nextValue = true
      else if (raw === 'false') nextValue = false
    } else if (param.type === 'object' || param.type === 'array') {
      try {
        const parsed: unknown = parseLosslessJson(raw)
        const matches = param.type === 'array'
          ? Array.isArray(parsed)
          : parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed) && !isLosslessNumber(parsed)
        if (matches) nextValue = parsed
      } catch {
        // 输入中间态保留在草稿；原文里暂存字符串，现有类型校验会阻止误提交。
      }
    }
    commit(updateJsonlRecord(document, record.id, { ...record.value, [param.name]: nextValue }))
  }

  const removeField = (record: JsonlRecordNode, param: RunnerParameter) => {
    const nextValue = { ...record.value }
    delete nextValue[param.name]
    setDrafts((previous) => {
      const next = { ...previous }
      delete next[fieldKey(record.id, param.name)]
      return next
    })
    setAddedFields((previous) => ({
      ...previous,
      [record.id]: (previous[record.id] ?? []).filter((name) => name !== param.name),
    }))
    // 仅隐藏尚未写入的可选框不产生 `{}`，也不规范化原文。
    if (Object.hasOwn(record.value, param.name)) commit(updateJsonlRecord(document, record.id, nextValue))
  }

  const fieldIssue = (record: JsonlRecordNode, param: RunnerParameter) =>
    issues.find((issue) => issue.line === jsonlRecordLine(document, record.id) && issue.field === param.name)

  const addRecord = () => {
    const next = addJsonlRecord(document)
    commit(next.document, next.id)
  }

  const deleteRecord = (record: JsonlRecordNode, recordIndex: number) => {
    const next = removeJsonlRecord(document, record.id)
    const remaining = jsonlRecords(next)
    const nextSelected = selected.id === record.id
      ? remaining[Math.min(recordIndex, remaining.length - 1)]?.id
      : selected.id
    commit(next, nextSelected)
  }

  const renderTableControl = (record: JsonlRecordNode, param: RunnerParameter, recordIndex: number) => {
    const key = fieldKey(record.id, param.name)
    const current = fieldText(record, param)
    const error = validateFieldDraft(param, current) ?? fieldIssue(record, param)?.message
    const label = `记录 ${recordIndex + 1} ${param.name}`
    const controlTestId = `${testId}-row-${recordIndex + 1}-field-${param.name}`
    if (param.enum_source === 'model_catalog') {
      return (
        <ModelValueInput
          id={`${testId}-table-${record.id}-${param.name}`}
          name={param.name}
          label={label}
          value={current}
          options={modelOptions}
          custom={customModels[key] ?? (current !== '' && !modelOptions.includes(current))}
          invalid={Boolean(error)}
          placeholder={param.example}
          onCustomChange={(custom) => {
            setCustomModels((previous) => ({ ...previous, [key]: custom }))
            if (!custom && current && !modelOptions.includes(current)) writeField(record, param, '')
          }}
          onChange={(next) => writeField(record, param, next)}
        />
      )
    }
    if (param.type === 'boolean') {
      return (
        <Select
          aria-label={label}
          aria-invalid={Boolean(error) || undefined}
          title={error}
          data-testid={controlTestId}
          value={current === 'true' || current === 'false' || current === '' ? current : '__invalid__'}
          onChange={(event) => writeField(record, param, event.target.value)}
        >
          <option value="">未填写</option>
          {current !== '' && current !== 'true' && current !== 'false' ? <option value="__invalid__" disabled>无效值</option> : null}
          <option value="true">true</option>
          <option value="false">false</option>
        </Select>
      )
    }
    return (
      <Input
        aria-label={label}
        aria-invalid={Boolean(error) || undefined}
        title={error}
        data-testid={controlTestId}
        type={param.type === 'integer' || param.type === 'number' ? 'number' : 'text'}
        step={param.type === 'integer' ? 1 : param.type === 'number' ? 'any' : undefined}
        value={current}
        placeholder={param.type === 'array' ? (param.example ?? '["…"]') : param.type === 'object' ? (param.example ?? '{"…"}') : paramPlaceholder(param)}
        className={param.type === 'object' || param.type === 'array' ? 'font-mono text-xs' : undefined}
        onChange={(event) => writeField(record, param, event.target.value)}
      />
    )
  }

  const renderRecordsTable = () => (
    <TableWrap data-testid={`${testId}-table-scroll`} className="min-h-0 flex-1 overflow-auto">
      <Table className="w-max min-w-full">
        <THead>
          <TR className="hover:bg-transparent">
            <TH className="sticky left-0 z-10 w-24 min-w-24 bg-surface px-3">记录</TH>
            {tableParameters.map((param) => (
              <TH key={param.name} className={cn('px-2', tableColumnClass(param))}>
                <div className="flex items-center gap-0.5">
                  <span className="font-mono">{param.name}</span>
                  {param.required ? <span className="text-danger-text">*</span> : null}
                  <ParamHelp name={param.name} text={parameterHint(param)} />
                </div>
              </TH>
            ))}
            <TH className="w-20 min-w-20 px-2"><span className="sr-only">操作</span></TH>
          </TR>
        </THead>
        <TBody>
          {records.map((record, recordIndex) => (
            <TR key={record.id} data-testid={`${testId}-row-${recordIndex + 1}`} className="hover:bg-transparent">
              <TD className="sticky left-0 bg-surface px-3 py-2 text-xs">
                <span className="block font-medium text-fg">记录 {recordIndex + 1}</span>
                <span className="text-2xs text-fg-3">第 {jsonlRecordLine(document, record.id)} 行</span>
              </TD>
              {tableParameters.map((param) => (
                <TD key={param.name} className="px-2 py-2">{renderTableControl(record, param, recordIndex)}</TD>
              ))}
              <TD className="px-2 py-2">
                <Button
                  size="sm"
                  variant="ghost"
                  className="size-8 px-0"
                  aria-label={`删除记录 ${recordIndex + 1}`}
                  data-testid={`${testId}-delete-row-${recordIndex + 1}`}
                  disabled={record.virtual === true}
                  onClick={() => deleteRecord(record, recordIndex)}
                >
                  <Trash2 aria-hidden />
                </Button>
              </TD>
            </TR>
          ))}
        </TBody>
      </Table>
    </TableWrap>
  )

  return (
    <div
      className={cn('overflow-hidden rounded-lg border border-line bg-surface', layout === 'table' && 'flex min-h-0 flex-1 flex-col')}
      data-testid={testId}
      data-layout={layout}
    >
      <textarea
        aria-label={`${ariaLabel} 输入 值`}
        data-testid={`${testId}-value`}
        placeholder={placeholder}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        className="sr-only"
        tabIndex={-1}
        spellCheck={false}
      />

      <div className="flex flex-wrap items-center gap-2 border-b border-line bg-surface-2 px-3 py-1.5">
        {layout === 'compact' ? (
          <Select
            aria-label={`${ariaLabel} 记录`}
            data-testid={`${testId}-record`}
            value={selected.id}
            onChange={(event) => setSelectedId(event.target.value)}
            className="w-auto min-w-36 flex-1 sm:flex-none"
          >
            {records.map((record, index) => (
              <option key={record.id} value={record.id}>
                记录 {index + 1} · 第 {jsonlRecordLine(document, record.id)} 行
              </option>
            ))}
          </Select>
        ) : (
          <span className="text-xs font-medium text-fg-2">共 {records.length} 组数据 · 每组一行</span>
        )}
        <Button
          size="sm"
          variant="ghost"
          icon={<Plus aria-hidden />}
          data-testid={`${testId}-add-record`}
          onClick={addRecord}
        >
          添加记录
        </Button>
        {layout === 'compact' ? (
          <Button
            size="sm"
            variant="ghost"
            icon={<Trash2 aria-hidden />}
            data-testid={`${testId}-remove-record`}
            disabled={selected.virtual === true}
            title={selected.virtual ? '尚未填写记录' : '删除当前记录'}
            onClick={() => deleteRecord(selected, selectedIndex)}
          >
            删除记录
          </Button>
        ) : tableAvailable.length > 0 ? (
          <Select
            aria-label={`${ariaLabel} 展开添加参数`}
            data-testid={`${testId}-table-add-field`}
            value=""
            onChange={(event) => {
              const name = event.target.value
              if (name) setTableFields((previous) => [...previous, name])
            }}
            className="ml-auto w-auto min-w-44"
          >
            <option value="">添加可选参数列…</option>
            {tableAvailable.map((param) => <option key={param.name} value={param.name}>{param.name}</option>)}
          </Select>
        ) : null}
      </div>

      {layout === 'table' ? renderRecordsTable() : (
      // `@container`：这一格的实际宽度取决于外壳侧栏 + 提交页右栏，不是视口——用视口断点（sm:）
      // 会在 1280 宽的机器上把两列塞进 ~560px，参数输入框只剩 106px。容器 ≥672px 才分两列。
      <div className="@container flex flex-col gap-2 p-3">
        <div className="grid items-start gap-x-3 gap-y-2 @2xl:grid-cols-2">
          {visible.map((param) => {
            const key = fieldKey(selected.id, param.name)
            const current = fieldText(selected, param)
            const issue = fieldIssue(selected, param)
            const draftError = validateFieldDraft(param, current)
            const error = draftError ?? issue?.message
            const id = `${testId}-${param.name}`
            const required = param.required === true
            const full = param.type === 'object' || param.type === 'array' || param.enum_source === 'model_catalog'
            const hint = parameterHint(param)

            const control = param.enum_source === 'model_catalog' ? (
              <ModelValueInput
                id={id}
                name={param.name}
                value={current}
                options={modelOptions}
                custom={customModels[key] ?? (current !== '' && !modelOptions.includes(current))}
                invalid={Boolean(error)}
                placeholder={param.example}
                onCustomChange={(custom) => {
                  setCustomModels((previous) => ({ ...previous, [key]: custom }))
                  if (!custom && current && !modelOptions.includes(current)) writeField(selected, param, '')
                }}
                onChange={(next) => writeField(selected, param, next)}
              />
            ) : param.type === 'boolean' ? (
              <Select
                id={id}
                data-testid={`${testId}-field-${param.name}`}
                aria-label={param.name}
                aria-invalid={Boolean(error) || undefined}
                value={current === 'true' || current === 'false' || current === '' ? current : '__invalid__'}
                onChange={(event) => writeField(selected, param, event.target.value)}
              >
                <option value="">请选择</option>
                {current !== '' && current !== 'true' && current !== 'false' ? (
                  <option value="__invalid__" disabled>当前值：{current}</option>
                ) : null}
                <option value="true">true</option>
                <option value="false">false</option>
              </Select>
            ) : param.type === 'object' || param.type === 'array' ? (
              <Textarea
                id={id}
                data-testid={`${testId}-field-${param.name}`}
                aria-label={param.name}
                aria-invalid={Boolean(error) || undefined}
                value={current}
                rows={2}
                className="min-h-14 resize-y font-mono text-xs leading-[20px]"
                placeholder={param.type === 'array' ? (param.example ?? '["value"]') : (param.example ?? '{"key":"value"}')}
                onChange={(event) => writeField(selected, param, event.target.value)}
                spellCheck={false}
              />
            ) : (
              <Input
                id={id}
                data-testid={`${testId}-field-${param.name}`}
                aria-label={param.name}
                aria-invalid={Boolean(error) || undefined}
                type={param.type === 'integer' || param.type === 'number' ? 'number' : 'text'}
                step={param.type === 'integer' ? 1 : param.type === 'number' ? 'any' : undefined}
                value={current}
                placeholder={paramPlaceholder(param)}
                onChange={(event) => writeField(selected, param, event.target.value)}
              />
            )

            return (
              <CompactParamField
                key={param.name}
                id={id}
                name={param.name}
                required={required}
                hint={hint}
                error={error}
                full={full}
                removeTestId={`${testId}-remove-${param.name}`}
                onRemove={required ? undefined : () => removeField(selected, param)}
              >
                {control}
              </CompactParamField>
            )
          })}
        </div>

        {available.length > 0 ? (
          <Select
            aria-label={`${ariaLabel} 添加参数`}
            data-testid={`${testId}-add-field`}
            value=""
            onChange={(event) => {
              const name = event.target.value
              if (!name) return
              setAddedFields((previous) => ({
                ...previous,
                [selected.id]: [...(previous[selected.id] ?? []), name],
              }))
            }}
            className="sm:max-w-md"
          >
            <option value="">添加可选参数…</option>
            {available.map((param) => (
              <option key={param.name} value={param.name}>{param.name}</option>
            ))}
          </Select>
        ) : null}

        {extras.length > 0 ? (
          <details className="border-t border-line-soft pt-2 text-xs">
            <summary className="cursor-pointer text-fg-2">未声明字段（{extras.length}）</summary>
            <pre className="mt-2 overflow-auto whitespace-pre-wrap break-all font-mono text-xs leading-[20px] text-fg-2">
              {stringifyLosslessJson(Object.fromEntries(extras), null, 2)}
            </pre>
            <p className="mt-1 text-fg-3">切换字段不会删除这些值；如需修改请使用原始 JSONL。</p>
          </details>
        ) : null}
      </div>
      )}
    </div>
  )
}

function ParamHelp({ name, text }: { name: string; text: string }) {
  // 说明是整段 markdown，塞进反色单行 tooltip（黑底）既难看又截行——保留浅色 Popover 面板
  // （与下拉浮层同一套 surface 视觉），只把**触发方式**从「点击开合」改成「悬停 / 聚焦即开」
  // （用户 2026-12-08）。
  //
  // 为什么是受控 Popover 而不是 Radix Tooltip：Tooltip 对 touch 是**忽略**的
  // （pointermove 直接 return，pointerdown / click 又会关掉），触屏上根本打不开；
  // 它还会在触发器失焦时关闭、并在祖先滚动时关闭——说明里的链接键盘 Tab 不过去、
  // 长表单里一滚就没。Popover 的点击开合原样保留（触屏可用、链接可 Tab），
  // 这里只额外加「鼠标悬停 / 键盘聚焦即开」，并用 150ms 宽限让指针能从按钮移进面板。
  const [open, setOpen] = useState(false)
  /** 点击打开 = 钉住：不再被鼠标移出关掉（再点一次 / Esc / 点外面才关） */
  const [pinned, setPinned] = useState(false)
  const closeTimer = useRef<number | null>(null)

  /**
   * 关闭后 Radix 会把焦点还给触发器——如果触发器上「聚焦即开」照常生效，就会立刻又弹开。
   * 所以关闭后**一次性**忽略触发器的下一次 focus（Radix 的还焦点），300ms 后兜底复位，
   * 免得真的没有还焦点事件时把后续的键盘聚焦也吞掉。
   */
  const suppressFocusOpenRef = useRef(false)

  const clearCloseTimer = () => {
    if (closeTimer.current !== null) {
      window.clearTimeout(closeTimer.current)
      closeTimer.current = null
    }
  }
  const suppressFocusOpen = () => {
    suppressFocusOpenRef.current = true
    window.setTimeout(() => {
      suppressFocusOpenRef.current = false
    }, 300)
  }
  const closeNow = () => {
    clearCloseTimer()
    setOpen(false)
    suppressFocusOpen()
  }
  const openNow = () => {
    clearCloseTimer()
    setOpen(true)
  }
  const closeSoon = () => {
    if (pinned) return
    clearCloseTimer()
    closeTimer.current = window.setTimeout(closeNow, 150)
  }
  useEffect(() => clearCloseTimer, [])

  return (
    <PopoverPrimitive.Root
      open={open}
      onOpenChange={(next) => {
        // 只接 Radix 的「关」请求（Esc / 点外面）；「开」由按钮自己管
        if (!next) closeNow()
      }}
    >
      {/* 用 Anchor + 自管按钮，不用 PopoverTrigger：Trigger 的点击是「开合切换」，
          而鼠标用户悬停时面板已经开了——再点一下反而把它关掉。触屏没有悬停，
          点一下才是打开。这里把语义定死：点击 = 打开并钉住，再点一次才关。 */}
      <PopoverPrimitive.Anchor asChild>
        <button
          type="button"
          aria-label={`查看参数 ${name} 说明`}
          aria-haspopup="dialog"
          aria-expanded={open}
          onClick={() => {
            clearCloseTimer()
            if (open && pinned) {
              closeNow()
              return
            }
            setPinned(true)
            setOpen(true)
          }}
          onPointerEnter={(event) => {
            if (event.pointerType === 'mouse') openNow()
          }}
          onPointerLeave={(event) => {
            if (event.pointerType === 'mouse') closeSoon()
          }}
          onFocus={() => {
            if (suppressFocusOpenRef.current) {
              suppressFocusOpenRef.current = false
              return
            }
            openNow()
          }}
          onBlur={closeSoon}
          className="inline-flex size-6 shrink-0 items-center justify-center rounded-sm text-fg-3 outline-none transition-colors hover:bg-line-soft hover:text-fg focus-visible:ring-2 focus-visible:ring-ring/50"
        >
          <CircleHelp className="size-3.5" aria-hidden />
        </button>
      </PopoverPrimitive.Anchor>
      <PopoverPrimitive.Portal>
        <PopoverPrimitive.Content
          side="top"
          align="start"
          sideOffset={6}
          aria-label={`参数 ${name} 说明`}
          data-testid="param-help-popover"
          // 指针移进面板 / 焦点进面板：取消关闭（读长文、复制、点链接都来得及）
          onPointerEnter={openNow}
          onPointerLeave={closeSoon}
          onFocus={openNow}
          className="z-50 w-96 max-w-[calc(100vw-2rem)] animate-fade-in rounded-md border border-line bg-surface p-3 shadow-md"
        >
          <div className="mb-1.5 font-mono text-2xs text-fg-3">{name}</div>
          {text ? (
            <MarkdownView compact source={text} />
          ) : (
            <p className="text-xs leading-[18px] text-fg-3">Runner 未提供参数说明</p>
          )}
        </PopoverPrimitive.Content>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  )
}

/** 参数名与控件同行；说明通过问号悬停面板展示，错误才占额外一行。 */
function CompactParamField({
  id,
  name,
  required,
  hint,
  error,
  full,
  removeTestId,
  onRemove,
  children,
}: {
  id: string
  name: string
  required: boolean
  hint: string
  error?: string
  full: boolean
  removeTestId: string
  onRemove?: () => void
  children: ReactNode
}) {
  return (
    <div className={cn('min-w-0', full && '@2xl:col-span-2')}>
      <div className="flex items-start gap-2">
        <div className="flex h-9 w-36 shrink-0 items-center gap-1">
          <Label htmlFor={id} className="flex min-w-0 flex-1 items-center gap-0.5 font-mono font-normal">
            <span className="truncate">{name}</span>
            {required ? <span className="shrink-0 text-danger-text">*</span> : null}
          </Label>
          <ParamHelp name={name} text={hint} />
        </div>
        <div className="min-w-0 flex-1">{children}</div>
        {onRemove ? (
          <Button
            size="sm"
            variant="ghost"
            className="mt-0.5 size-8 px-0"
            aria-label={`移除参数 ${name}`}
            title={`移除参数 ${name}`}
            data-testid={removeTestId}
            onClick={onRemove}
          >
            <Trash2 aria-hidden />
          </Button>
        ) : null}
      </div>
      {error ? <p role="alert" className="mt-1 pl-[8.5rem] text-xs text-danger-text">{error}</p> : null}
    </div>
  )
}

function ModelValueInput({
  id,
  name,
  label,
  value,
  options,
  custom,
  invalid,
  placeholder,
  onCustomChange,
  onChange,
}: {
  id: string
  name: string
  label?: string
  value: string
  options: string[]
  custom: boolean
  invalid: boolean
  placeholder?: string
  onCustomChange: (custom: boolean) => void
  onChange: (value: string) => void
}) {
  const hasOptions = options.length > 0
  return (
    <div className="flex flex-col gap-2">
      {hasOptions ? (
        <div className="flex flex-wrap items-center gap-2">
          <Select
            id={id}
            aria-label={`选择 ${label ?? name}`}
            aria-invalid={invalid || undefined}
            value={custom || !options.includes(value) ? '' : value}
            disabled={custom}
            onChange={(event) => onChange(event.target.value)}
            className="min-w-40 flex-1"
          >
            <option value="">选择已有模型…</option>
            {options.map((option) => <option key={option} value={option}>{option}</option>)}
          </Select>
          <label className="inline-flex items-center gap-1.5 text-xs text-fg-2">
            <input
              type="checkbox"
              checked={custom}
              onChange={(event) => onCustomChange(event.target.checked)}
              className="size-3.5 rounded-sm border-line"
            />
            自定义
          </label>
        </div>
      ) : null}
      {!hasOptions || custom ? (
        <Input
          id={hasOptions ? `${id}-custom` : id}
          aria-label={label ?? name}
          aria-invalid={invalid || undefined}
          value={value}
          placeholder={placeholder}
          onChange={(event) => onChange(event.target.value)}
        />
      ) : null}
    </div>
  )
}

function tableColumnClass(param: RunnerParameter): string {
  if (param.type === 'boolean') return 'w-32 min-w-32'
  if (param.type === 'integer' || param.type === 'number') return 'w-40 min-w-40'
  if (param.type === 'object' || param.type === 'array') return 'w-72 min-w-72'
  if (param.enum_source === 'model_catalog') return 'w-64 min-w-64'
  return 'w-56 min-w-56'
}

function validateFieldDraft(param: RunnerParameter, raw: string): string | undefined {
  if ((param.type === 'integer' || param.type === 'number') && raw.trim() !== '') {
    const numeric = raw.trim()
    if (!isNumber(numeric)) return '请输入有效数字'
    if (param.type === 'integer' && !isInteger(numeric)) return '请输入整数'
  }
  if ((param.type === 'object' || param.type === 'array') && raw !== '') {
    try {
      const value: unknown = parseLosslessJson(raw)
      const matches = param.type === 'array'
        ? Array.isArray(value)
        : value !== null && typeof value === 'object' && !Array.isArray(value) && !isLosslessNumber(value)
      if (!matches) return `请输入 JSON ${param.type === 'array' ? '数组' : '对象'}`
    } catch (error) {
      return `JSON 语法错误：${error instanceof Error ? error.message : String(error)}`
    }
  }
  return undefined
}

function parameterHint(param: RunnerParameter): string {
  // 完整 description（issue #233：「支持 90% 或 0.9」这类填写格式写在句子里，
  // 截成第一句就没人看得见了）。markdown 由 ParamHelp 里的 MarkdownView 渲染。
  const description = (param.description ?? '').trim()
  const parts: string[] = []
  if (description) parts.push(description)
  if (param.example != null && param.example !== '') parts.push(`例 ${param.example}`)
  if (param.default != null) parts.push(`缺省 ${formatDefault(param.default)}，不填写则不提交此字段`)
  return parts.join('\n\n')
}

/** placeholder 优先用 runner.yaml 的 example（`90%` / `[8,16,32]`），没有再回退「缺省 x」。 */
function paramPlaceholder(param: RunnerParameter): string {
  if (param.example != null && param.example !== '') return param.example
  return param.default == null ? '' : `缺省 ${formatDefault(param.default)}`
}

function formatDefault(value: unknown): string {
  return typeof value === 'string' ? value : JSON.stringify(value) ?? String(value)
}
