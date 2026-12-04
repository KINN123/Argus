import { useState } from 'react'
import { AlignLeft, ListChecks, Maximize2, Minimize2, Wand2 } from 'lucide-react'
import type { Runner } from '@/api/types'
import { RunnerStructuredInput } from '@/components/app/RunnerStructuredInput'
import { Button } from '@/components/ui/button'
import { Dialog } from '@/components/ui/dialog'
import { JsonlEditor } from '@/components/ui/jsonl-editor'
import { Segmented } from '@/components/ui/segmented'
import { useToast } from '@/components/ui/toast'
import type { InputIssue } from '@/lib/input-validate'
import { parseJsonlDocument } from '@/lib/jsonl-records'
import { inputFormatLabel } from '@/lib/runner-format'

export type RunnerInputMode = 'structured' | 'raw'

/** 一个 Runner 的输入工作区：紧凑结构化、原始 JSONL，以及二者共享的展开弹窗。 */
export function RunnerInputEditor({
  runner,
  value,
  onChange,
  issues,
  serverError,
  modelOptions,
  index,
  draftName,
  mode,
  onModeChange,
  onValidate,
  onFormat,
  onFillExample,
}: {
  runner: Runner
  value: string
  onChange: (next: string) => void
  issues: InputIssue[]
  serverError?: string
  modelOptions: string[]
  index: number
  draftName: string
  mode: RunnerInputMode
  onModeChange: (mode: RunnerInputMode) => void
  onValidate: () => void
  onFormat: () => void
  onFillExample: () => void
}) {
  const toast = useToast()
  const [expanded, setExpanded] = useState(false)
  const supportsStructured = runner.input_format === 'jsonl' && runner.parameters.length > 0
  const parsed = supportsStructured ? parseJsonlDocument(value) : null
  const showStructured = supportsStructured && mode === 'structured' && parsed?.ok === true

  const closeDialog = () => {
    setExpanded(false)
    window.requestAnimationFrame(() => {
      document.querySelector<HTMLButtonElement>(`[data-testid="input-expand-${index}"]`)?.focus({ preventScroll: true })
    })
  }

  const changeMode = (next: RunnerInputMode) => {
    if (next === 'structured' && parsed && !parsed.ok) {
      toast({
        title: '暂时无法切换为结构化',
        description: `第 ${parsed.line} 行：${parsed.message}。请先在原始 JSONL 中修正。`,
        tone: 'warn',
      })
      return
    }
    onModeChange(next)
  }

  const panel = (inDialog: boolean) => {
    const prefix = inDialog ? 'expanded-' : ''
    const ariaPrefix = inDialog ? '展开 ' : ''
    const testId = (name: string) => `${prefix}${name}-${index}`
    const editor = showStructured ? (
      <RunnerStructuredInput
        value={value}
        onChange={onChange}
        parameters={runner.parameters}
        issues={issues}
        modelOptions={modelOptions}
        ariaLabel={`${ariaPrefix}runner ${index}`}
        testId={`${prefix}runner-structured-input-${index}`}
        placeholder={runner.placeholder?.split('\n')[0]}
        layout={inDialog ? 'table' : 'compact'}
        onInvalidValue={() => onModeChange('raw')}
      />
    ) : (
      <JsonlEditor
        value={value}
        onChange={(next) => {
          onModeChange('raw')
          onChange(next)
        }}
        rows={inDialog ? 14 : 4}
        aria-label={`${ariaPrefix}runner ${index} 输入`}
        testId={`${prefix}jsonl-editor-${index}`}
        placeholder={runner.placeholder?.split('\n')[0] ?? '{"dataset":"/data/gsm8k.jsonl","limit":200}'}
        title={`${draftName.trim() || `runner ${index}`} 的输入`}
        error={issues[0] ? { line: issues[0].line } : null}
        className={inDialog ? 'max-h-none' : undefined}
      />
    )

    return (
      <div className={inDialog ? 'flex min-h-0 flex-1 flex-col gap-3 overflow-hidden' : undefined}>
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-2xs text-fg-3">
            Runner 输入（{inputFormatLabel(runner.input_format)}） <span className="text-danger-text">*</span>
          </span>
          {supportsStructured ? (
            <Segmented
              value={showStructured ? 'structured' : 'raw'}
              onChange={changeMode}
              options={[
                { value: 'structured', label: '结构化' },
                { value: 'raw', label: '原始 JSONL' },
              ]}
              ariaLabel={`${ariaPrefix}runner ${index} 编辑模式`}
              testId={testId('input-mode')}
            />
          ) : null}
          {!showStructured ? (
            <>
              <Button
                size="sm"
                variant="ghost"
                data-testid={testId('input-validate')}
                icon={<ListChecks className="size-3" aria-hidden />}
                onClick={onValidate}
              >
                校验输入
              </Button>
              {runner.input_format === 'jsonl' ? (
                <Button
                  size="sm"
                  variant="ghost"
                  data-testid={testId('input-format')}
                  icon={<AlignLeft className="size-3" aria-hidden />}
                  onClick={onFormat}
                >
                  格式化
                </Button>
              ) : null}
              {runner.placeholder ? (
                <Button
                  size="sm"
                  variant="ghost"
                  data-testid={`${prefix}input-${index}-fill-example`}
                  icon={<Wand2 className="size-3" aria-hidden />}
                  onClick={onFillExample}
                >
                  填入示例
                </Button>
              ) : null}
            </>
          ) : null}
          <Button
            size="sm"
            variant="ghost"
            className="ml-auto"
            aria-label={inDialog ? `收起 runner ${index} 编辑器` : `展开 runner ${index} 编辑器`}
            data-testid={testId(inDialog ? 'input-collapse' : 'input-expand')}
            icon={inDialog ? <Minimize2 aria-hidden /> : <Maximize2 aria-hidden />}
            onClick={inDialog ? closeDialog : () => setExpanded(true)}
          >
            {inDialog ? '收起' : '展开'}
          </Button>
        </div>

        {inDialog && serverError ? <p role="alert" className="text-xs text-danger-text">{serverError}</p> : null}
        <div className={inDialog ? 'flex min-h-0 flex-1 flex-col' : 'mt-1'}>{editor}</div>

        {issues.length > 0 ? (
          <ul
            data-testid={testId('input-issues')}
            role="alert"
            className="flex max-h-40 flex-col gap-0.5 overflow-auto rounded-md border border-danger/25 bg-danger-weak px-2.5 py-1.5"
          >
            {issues.slice(0, 8).map((issue, issueIndex) => (
              <li key={`${issue.line}-${issue.field ?? issue.kind}-${issueIndex}`}>
                <span className="text-left text-2xs leading-[16px] text-danger-text">
                  第 {issue.line} 行
                  {issue.field ? <code className="mx-1 font-mono">{issue.field}</code> : null}· {issue.message}
                </span>
              </li>
            ))}
            {issues.length > 8 ? <li className="text-2xs text-danger-text">还有 {issues.length - 8} 条…</li> : null}
          </ul>
        ) : null}
      </div>
    )
  }

  if (!expanded) return panel(false)

  return (
    <Dialog
      open
      onClose={closeDialog}
      size="xl"
      initialFocus="panel"
      title={`${draftName.trim() || `Runner ${index}`} · 输入编辑`}
      description={`${runner.name} · ${showStructured ? '结构化表格，一条记录一行' : '原始 JSONL'} · 编辑内容实时同步到提交原文`}
    >
      {panel(true)}
    </Dialog>
  )
}
