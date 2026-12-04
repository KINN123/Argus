import { useState } from 'react'
import { Dialog } from '@/components/ui/dialog'
import { YamlEditor, type YamlEditorError } from '@/components/ui/yaml-editor'

/** 服务部署 YAML：与 Runner 输入一样可展开编辑，展开时只保留弹窗内一份编辑器。 */
export function DeployYamlInput({
  value,
  onChange,
  lintPos,
  position,
  errorMessage,
}: {
  value: string
  onChange: (next: string) => void
  lintPos: YamlEditorError | null
  position: YamlEditorError | null
  errorMessage: string | null
}) {
  const [expanded, setExpanded] = useState(false)

  const closeDialog = () => {
    setExpanded(false)
    window.requestAnimationFrame(() => {
      document.querySelector<HTMLButtonElement>('[data-testid="yaml-editor-expand"]')?.focus({ preventScroll: true })
    })
  }

  const editor = (inDialog: boolean) => (
    <>
      <YamlEditor
        value={value}
        onChange={onChange}
        rows={inDialog ? 14 : 4}
        aria-label="部署描述 YAML"
        title="deploy.input"
        error={lintPos}
        className={inDialog ? 'max-h-none' : undefined}
        onExpand={inDialog ? undefined : () => setExpanded(true)}
      />
      {errorMessage && value.trim() ? (
        <p data-testid="deploy-yaml-error" data-state="error" role="alert" className="text-xs text-danger-text">
          {position ? `第 ${position.line} 行第 ${position.col} 列：` : ''}
          {errorMessage}
        </p>
      ) : null}
    </>
  )

  if (!expanded) return <div className="flex flex-col gap-2">{editor(false)}</div>

  return (
    <Dialog
      open
      onClose={closeDialog}
      size="xl"
      initialFocus="panel"
      title="deploy.input"
      description="部署描述 YAML · 展开编辑 · 内容实时同步到服务来源草稿"
    >
      <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-hidden">{editor(true)}</div>
    </Dialog>
  )
}
