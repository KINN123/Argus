import { useCallback, useState } from 'react'
import { Library, Maximize2, Minimize2, Wand2 } from 'lucide-react'
import type { Runner } from '@/api/types'
import { DeployYamlInput } from '@/components/app/DeployYamlInput'
import { DeployYamlLibraryPicker } from '@/components/app/DeployYamlLibraryPicker'
import { StackValuesInput } from '@/components/app/StackValuesInput'
import { Button } from '@/components/ui/button'
import { Dialog } from '@/components/ui/dialog'
import { Segmented } from '@/components/ui/segmented'
import { useToast } from '@/components/ui/toast'
import type { YamlEditorError } from '@/components/ui/yaml-editor'
import { stackView } from '@/lib/yaml-doc'

export type StackInputMode = 'structured' | 'raw'

/**
 * 声明了 `input_view: uc-stack-v3` 的 deploy runner 的输入工作区（D-90）。
 *
 * 与 `RunnerInputEditor`（jsonl 双模式）同一套口径：**默认视图是原文 YAML**，结构化是可选切换，
 * 切换有解析护栏（原文解析失败 / 顶层不是映射 / `roles` 不是具名映射列表时禁止切入并提示），
 * 两种模式读写的是同一个 `deploy.input` 原文。
 *
 * 三个"从哪来"的入口都在工具栏上（不让人凭空手写）：
 *   - **从部署 YAML 库选择**（D-89）：平台沉淀的、已跑通的部署描述；
 *   - **填入示例**：`runner.yaml` 的 `placeholder`（实测跑通的那份 values）；
 *   - 结构化模式里的「怎么填」面板 + 字段示例值：同样来自 `runner.yaml` 的 `description` / `placeholder`。
 *
 * 展开时只保留弹窗内一份编辑器（工具栏也搬进弹窗，否则会被遮罩挡住点不到）。
 */
export function DeployStackInput({
  value,
  onChange,
  lintPos,
  position,
  errorMessage,
  runner,
}: {
  value: string
  onChange: (next: string) => void
  lintPos: YamlEditorError | null
  position: YamlEditorError | null
  errorMessage: string | null
  /** 该 deploy runner 的注册表条目：description / placeholder 是指引与示例的唯一来源 */
  runner?: Runner
}) {
  const toast = useToast()
  const [mode, setMode] = useState<StackInputMode>('raw')
  const [expanded, setExpanded] = useState(false)
  const [libraryOpen, setLibraryOpen] = useState(false)

  const backToRaw = useCallback(() => setMode('raw'), [])

  const changeMode = (next: StackInputMode) => {
    if (next === 'structured') {
      const parsed = stackView(value)
      if (!parsed.ok) {
        toast({
          title: '暂时无法切换为结构化',
          description: `第 ${parsed.line} 行第 ${parsed.col} 列：${parsed.message}。请先在原文 YAML 中修正。`,
          tone: 'warn',
        })
        return
      }
      if (parsed.view.rolesError) {
        toast({
          title: '暂时无法切换为结构化',
          description: `${parsed.view.rolesError}。请先在原文 YAML 中修正。`,
          tone: 'warn',
        })
        return
      }
    }
    setMode(next)
  }

  const fillExample = () => {
    const placeholder = runner?.placeholder
    if (!placeholder) return
    const previous = value
    onChange(placeholder)
    toast({
      title: '已填入示例',
      description: '来自 runner.yaml 的实测 values，可继续修改',
      tone: 'ok',
      durationMs: 7000,
      action: previous.trim() ? { label: '撤销', onClick: () => onChange(previous) } : undefined,
    })
  }

  const closeDialog = () => {
    setExpanded(false)
    window.requestAnimationFrame(() => {
      document.querySelector<HTMLButtonElement>('[data-testid="deploy-stack-expand"]')?.focus({ preventScroll: true })
    })
  }

  const toolbar = (inDialog: boolean) => {
    const prefix = inDialog ? 'expanded-' : ''
    return (
      <div className="flex flex-wrap items-center gap-1.5">
        <Segmented
          value={mode}
          onChange={changeMode}
          options={[
            { value: 'structured', label: '结构化' },
            { value: 'raw', label: '原文 YAML' },
          ]}
          ariaLabel={inDialog ? '展开 部署描述编辑模式' : '部署描述编辑模式'}
          testId={`${prefix}deploy-input-mode`}
        />
        <Button
          size="sm"
          variant="ghost"
          icon={<Library className="size-3" aria-hidden />}
          data-testid={`${prefix}deploy-open-library`}
          onClick={() => setLibraryOpen(true)}
        >
          从部署 YAML 库选择
        </Button>
        {runner?.placeholder ? (
          <Button
            size="sm"
            variant="ghost"
            icon={<Wand2 className="size-3" aria-hidden />}
            data-testid={`${prefix}deploy-stack-fill-example`}
            onClick={fillExample}
          >
            填入示例
          </Button>
        ) : null}
        {mode === 'structured' ? (
          <Button
            size="sm"
            variant="ghost"
            className="ml-auto"
            aria-label={inDialog ? '收起部署描述编辑器' : '展开部署描述编辑器'}
            data-testid={inDialog ? 'expanded-deploy-stack-collapse' : 'deploy-stack-expand'}
            icon={inDialog ? <Minimize2 aria-hidden /> : <Maximize2 aria-hidden />}
            onClick={inDialog ? closeDialog : () => setExpanded(true)}
          >
            {inDialog ? '收起' : '展开'}
          </Button>
        ) : null}
      </div>
    )
  }

  const picker = (
    <DeployYamlLibraryPicker
      open={libraryOpen}
      onClose={() => setLibraryOpen(false)}
      onSelect={(yaml, label) => {
        const previous = value
        onChange(yaml)
        toast({
          title: '已填入部署 YAML',
          description: `${label}（可继续修改后提交）`,
          tone: 'ok',
          durationMs: 7000,
          action: previous.trim() ? { label: '撤销', onClick: () => onChange(previous) } : undefined,
        })
      }}
    />
  )

  // 原文模式：编辑与展开都交给 DeployYamlInput（它自带大窗）。
  if (mode === 'raw') {
    return (
      <div className="flex flex-col gap-2">
        {toolbar(false)}
        <DeployYamlInput value={value} onChange={onChange} lintPos={lintPos} position={position} errorMessage={errorMessage} />
        {picker}
      </div>
    )
  }

  const structured = (
    <StackValuesInput
      value={value}
      onChange={onChange}
      testId={expanded ? 'expanded-stack-values-input' : 'stack-values-input'}
      ariaLabel={expanded ? '展开 部署描述结构化编辑' : '部署描述结构化编辑'}
      onInvalidValue={backToRaw}
      runnerDescription={runner?.description}
      runnerPlaceholder={runner?.placeholder}
    />
  )

  if (!expanded) {
    return (
      <div className="flex flex-col gap-2">
        {toolbar(false)}
        {structured}
        {picker}
      </div>
    )
  }

  return (
    <>
      <Dialog
        open
        onClose={closeDialog}
        size="xl"
        initialFocus="panel"
        title="deploy.input"
        description="部署描述 · 结构化编辑 · 内容实时同步到服务来源草稿"
      >
        <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-auto">
          {toolbar(true)}
          {structured}
        </div>
      </Dialog>
      {picker}
    </>
  )
}
