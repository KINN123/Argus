import { useEffect, useMemo, useRef, useState } from 'react'
import CodeMirror, { EditorView } from '@uiw/react-codemirror'
import { yaml } from '@codemirror/lang-yaml'
import { Check, Copy, FileCode, Maximize2 } from 'lucide-react'
import { cn, copyText } from '@/lib/utils'
import { editorAutoHeight, editorAutoHeightFromContent, editorContentLines, useEditorAutoGrow } from '@/lib/editor-autogrow'
import { createEditorTheme, createErrorMarkers, tabKeymap } from '@/components/ui/codemirror-shared'

/**
 * YAML 编辑器 —— **CodeMirror 6**（`@uiw/react-codemirror` + `@codemirror/lang-yaml`）。
 *
 * 为什么换掉手搓的「透明 textarea 叠高亮 pre」：
 *  - 那套只能靠正则上色，**报错没法标到行**；用户看到「YAML 解析失败」却不知道该改第几行；
 *  - 长值（超长 model 名）在 textarea 里要手动横滚两层，容易错位。
 *
 * 现在：真语法高亮 + 行号 + 横向滚动（默认就有，**不要**开 lineWrapping）；
 * 解析失败时把 `line`/`col` 标成 lint 样的错误：红色波浪线 + 左侧 gutter 圆点 + 整行淡红底，
 * 并把编辑器滚到该行（`EditorView.scrollIntoView`）。
 *
 * 对外 API 与旧实现兼容：`value` / `onChange` / `rows`（高度）/ `aria-label` / `showLineNumbers`
 * / `placeholder` / `className` 全保留，页面不用改；新增可选 `error`（行号来源见页面里的 `yaml` `LinePos`）。
 *
 * 说明（刻意不引第三个包）：`@codemirror/lint` 目前只是 `@uiw/react-codemirror` 的传递 peer
 * （`package.json` 没有直接声明），从 `src/` 直接 `import` 解析不到；本文件用 CM6 自带的
 * `StateField + Decoration + gutter` 复刻同一套「lint error」呈现，不新增依赖。
 */

export interface YamlEditorError {
  /** 1-based 行号（`yaml` 包 `LinePos.line`） */
  line: number
  /** 1-based 列号（`yaml` 包 `LinePos.col`） */
  col: number
}

export interface YamlEditorProps {
  value: string
  /** 只读视图（部署 YAML 库的版本查看）下可以不传 */
  onChange?: (next: string) => void
  rows?: number
  'aria-label'?: string
  className?: string
  placeholder?: string
  /** 左侧行号（默认开） */
  showLineNumbers?: boolean
  /** 顶部工具条标题（缺省用 aria-label）；样式对齐 shadcn `InputGroup`：`block-start` 工具条 + `block-end` 提示条 */
  title?: string
  /** 底部提示行右侧文案（例如「2 空格缩进 · Ctrl/⌘+Enter 提交」） */
  hint?: string
  /** YAML 解析错误位置：给了就把该行/该列标成错误并滚过去 */
  error?: YamlEditorError | null
  /** 可选展开动作；由调用方决定弹窗内容，避免编辑器内部复制状态。 */
  onExpand?: () => void
  /** 只读：语法高亮 + 行号 + 复制照旧，但不可编辑（库里的 yaml 版本查看用） */
  readOnly?: boolean
  /** 根节点 data-testid（同页多个编辑器时定位用） */
  testId?: string
}

/* ================================================================ 错误标注 / 编辑手感 / 外观（与 jsonl-editor 共用） */

const { setDiag: setYamlDiag, diagField: yamlDiagField, errorDecorations: yamlErrorDecorations, errorGutter: yamlErrorGutter } =
  createErrorMarkers('yaml')
const YAML_KEYMAP = tabKeymap
const YAML_THEME = createEditorTheme('yaml')

/* ================================================================ 组件 */

export function YamlEditor({
  value,
  onChange,
  rows = 7,
  className,
  placeholder,
  showLineNumbers = true,
  'aria-label': ariaLabel,
  title,
  hint,
  error = null,
  onExpand,
  readOnly = false,
  testId,
}: YamlEditorProps) {
  const viewRef = useRef<EditorView | null>(null)
  const [mounted, setMounted] = useState(false)
  const boxRef = useRef<HTMLDivElement | null>(null)
  // 高度随内容自动长（封顶半屏），用户拖过就以用户为准 —— 机制见 lib/editor-autogrow
  // （原实现只在挂载时设一次基准高度；用户 2026-11-13：默认框太低，希望随内容长高）
  // 与 jsonl-editor 同一套：优先用 CodeMirror 实测的内容高度，没测到再按逻辑行估算
  // （以前这里只估算，两边对不齐）。
  const [measured, setMeasured] = useState<{ content: number; chrome: number } | null>(null)
  const autoHeight = useMemo(() => {
    if (measured) return editorAutoHeightFromContent(rows, measured.content, measured.chrome)
    return editorAutoHeight(rows, editorContentLines(value, rows))
  }, [measured, rows, value])
  useEditorAutoGrow(boxRef, autoHeight)

  const syncMeasuredHeight = (view: EditorView) => {
    const box = boxRef.current
    const content = Math.ceil(view.contentHeight)
    const chrome = box ? Math.max(0, Math.ceil(box.offsetHeight - view.dom.offsetHeight)) : 0
    setMeasured((previous) =>
      previous?.content === content && previous.chrome === chrome ? previous : { content, chrome },
    )
  }
  // 底部提示条要显示的光标位置（1-based），与 CodeMirror 的 selection 同步
  const [cursor, setCursor] = useState({ line: 1, col: 1 })
  // 复制按钮的「已复制」反馈
  const [copied, setCopied] = useState(false)

  const extensions = useMemo(
    () => [
      yaml(),
      YAML_KEYMAP,
      yamlDiagField,
      yamlErrorDecorations,
      yamlErrorGutter,
      YAML_THEME,
      // 光标位置 → 底部提示条（只在这个编辑器里用，不影响别处的 CM 实例）
      EditorView.updateListener.of((update) => {
        if (update.docChanged || update.geometryChanged) syncMeasuredHeight(update.view)
        if (!update.selectionSet && !update.docChanged) return
        const head = update.state.selection.main.head
        const line = update.state.doc.lineAt(head)
        setCursor({ line: line.number, col: head - line.from + 1 })
      }),
      EditorView.contentAttributes.of({
        'aria-label': ariaLabel ?? 'YAML',
        ...(error ? { 'aria-invalid': 'true' } : {}),
      }),
    ],
    [ariaLabel, error],
  )

  // 解析错误 → 标行 + 滚过去（错误位置由页面的 `yaml` LinePos 给出）
  useEffect(() => {
    const view = viewRef.current
    if (!mounted || !view) return
    if (!error) {
      view.dispatch({ effects: setYamlDiag.of(null) })
      return
    }
    const doc = view.state.doc
    const lineNo = Math.min(Math.max(1, Math.round(error.line)), doc.lines)
    const line = doc.line(lineNo)
    const col = Math.min(Math.max(1, Math.round(error.col)), line.length + 1)
    // 列可能落在行尾之后（例如缺收尾括号：报错指向文末）
    let from = Math.min(line.from + col - 1, doc.length)
    let to = Math.min(Math.max(from + 1, line.to), doc.length)
    if (to <= from) {
      // 标不出一段就退回整行：至少让人看见是哪一行错了
      from = line.from
      to = line.to
    }
    view.dispatch({
      effects: [setYamlDiag.of({ lineFrom: line.from, from, to }), EditorView.scrollIntoView(line.from, { y: 'center' })],
    })
  }, [error, value, mounted])

  const copyValue = async () => {
    // 共享 copyText（带 execCommand 兜底）：http 站点 / 权限被拒时不再静默失败
    const ok = await copyText(value)
    if (!ok) return
    setCopied(true)
    window.setTimeout(() => setCopied(false), 1500)
  }

  return (
    <div
      className={cn(
        'relative flex flex-col overflow-hidden rounded-lg border bg-surface',
        // 用户拖拽改高度：`resize-y` 是 CSS 原生把手，`min-h` 兜住拖太小、`max-h` 防止拖到遮住页面
        'resize-y min-h-28 max-h-[70vh]',
        'transition-[border-color,box-shadow] duration-150 focus-within:shadow-[0_0_0_3px_var(--color-ring)]',
        error ? 'border-danger focus-within:border-danger' : 'border-line focus-within:border-primary',
        className,
      )}
      ref={boxRef}
      data-testid={testId ?? 'yaml-editor'}
      data-yaml-error={error ? `${error.line}:${error.col}` : undefined}
    >
      {/* block-start 工具条（对齐 shadcn InputGroup block-start）：文件名 + 光标位置 + 复制 */}
      <div className="flex shrink-0 items-center gap-2 border-b border-line bg-surface-2 px-3 py-1.5">
        <FileCode className="size-3.5 shrink-0 text-fg-3" aria-hidden />
        <span className="truncate font-mono text-xs font-medium text-fg">{title ?? ariaLabel ?? 'YAML'}</span>
        <span className="ml-auto shrink-0 text-2xs tabular-nums text-fg-3" data-testid="yaml-editor-cursor">
          第 {cursor.line} 行，第 {cursor.col} 列
        </span>
        {onExpand ? (
          <button
            type="button"
            onClick={onExpand}
            aria-label="展开 YAML 编辑器"
            data-testid="yaml-editor-expand"
            className="inline-flex size-8 shrink-0 items-center justify-center rounded-sm text-fg-3 transition-colors hover:bg-muted hover:text-fg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
          >
            <Maximize2 className="size-3.5" aria-hidden />
          </button>
        ) : null}
        <button
          type="button"
          onClick={() => void copyValue()}
          aria-label={copied ? '已复制 YAML' : '复制 YAML'}
          className="inline-flex size-8 shrink-0 items-center justify-center rounded-sm text-fg-3 transition-colors hover:bg-muted hover:text-fg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
        >
          {copied ? <Check className="size-3.5 text-success-text" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
        </button>
      </div>

      {/* 编辑区：撑满工具条之间的空间（`min-h-0` 才能让 flex 子项正常收缩） */}
      <div className="min-h-0 flex-1">
      <CodeMirror
        value={value}
        onChange={(next) => onChange?.(next)}
          height="100%"
          style={{ height: '100%' }}
        className="h-full"
        placeholder={placeholder}
        theme="light"
        editable={!readOnly}
        readOnly={readOnly}
        // 默认的 indentWithTab 会插 "\t"（YAML 里是非法缩进），改用上面的 YAML_KEYMAP
        indentWithTab={false}
        basicSetup={{
          lineNumbers: showLineNumbers,
          foldGutter: false,
          highlightActiveLine: false,
          highlightActiveLineGutter: false,
          autocompletion: false,
          bracketMatching: false,
          closeBrackets: false,
          highlightSelectionMatches: false,
          searchKeymap: false,
        }}
        extensions={extensions}
          onCreateEditor={(view) => {
            viewRef.current = view
            setMounted(true)
            window.requestAnimationFrame(() => syncMeasuredHeight(view))
          }}
        />
      </div>

      {error || hint ? (
        <div className="flex shrink-0 items-center gap-2 border-t border-line bg-surface-2 px-3 py-1.5 text-2xs">
          {error ? <span className="text-danger-text">YAML 解析失败：第 {error.line} 行，第 {error.col} 列</span> : null}
          {hint ? <span className="ml-auto truncate text-fg-3">{hint}</span> : null}
        </div>
      ) : null}
    </div>
  )
}
