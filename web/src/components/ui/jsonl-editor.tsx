import { useEffect, useMemo, useRef, useState } from 'react'
import CodeMirror, { EditorView } from '@uiw/react-codemirror'
import { json } from '@codemirror/lang-json'
import { Check, Copy, FileJson } from 'lucide-react'
import { cn, copyText } from '@/lib/utils'
import { createEditorTheme, createErrorMarkers, tabKeymap } from '@/components/ui/codemirror-shared'
import { editorAutoHeight, editorAutoHeightFromContent, editorContentLines, useEditorAutoGrow } from '@/lib/editor-autogrow'

/**
 * JSONL 编辑器 —— 与 YamlEditor 同一套 CodeMirror 6 架构（用户 2026-11-12：
 * jsonl 输入框样式/校验体验对齐 YAML）。
 *
 * 与 textarea 的差别：真语法高亮（@codemirror/lang-json）+ 行号 + 软换行 +
 * 错误行标注（红波浪 / gutter 圆点 / 整行淡红底 + 自动滚过去）。
 *
 * `error` 由页面层的 jsonl 校验（lib/input-validate，D-67）给出：取**第一条 issue 的
 * 行号**（跨行 JSON / 语法 / required / type 都有行号），多字段错误仍由页面下方的
 * 行内错误列表完整展示。
 *
 * 表单/测试镜像：渲染一个 `sr-only` 的受控 textarea（同 aria-label 之外的独立 label），
 * 同步 value——`toHaveValue` / 提交序列化都读它；编辑交互在 CodeMirror 里做。
 *
 * 刻意不引 `@codemirror/lint`（与 yaml-editor 同理：只是传递 peer，直接 import 解析不到），
 * 用 CM6 自带 StateField + Decoration + gutter 复刻 lint 呈现，不新增运行时依赖。
 */

export interface JsonlEditorError {
  /** 1-based 行号（issue.line） */
  line: number
}

export interface JsonlEditorProps {
  value: string
  onChange: (next: string) => void
  rows?: number
  'aria-label'?: string
  className?: string
  placeholder?: string
  showLineNumbers?: boolean
  /** 顶部工具条标题（缺省用 aria-label） */
  title?: string
  /** 底部提示行右侧文案 */
  hint?: string
  /** 校验错误位置（第一条 issue 的行号）：给了就标行并滚过去 */
  error?: JsonlEditorError | null
  /** 隐藏镜像 textarea 的可访问名（默认 `${ariaLabel} 值`）；页面测试用它做 toHaveValue */
  mirrorLabel?: string
  /** 根节点 data-testid（同页多个编辑器时定位用） */
  testId?: string
}

/* ================================================================ 错误标注 / 编辑手感 / 外观（与 yaml-editor 共用） */

const { setDiag: setJsonlDiag, diagField: jsonlDiagField, errorDecorations: jsonlErrorDecorations, errorGutter: jsonlErrorGutter } =
  createErrorMarkers('jsonl')
const JSONL_KEYMAP = tabKeymap
const JSONL_THEME = createEditorTheme('jsonl')

/* ================================================================ 组件 */

export function JsonlEditor({
  value,
  onChange,
  rows = 4,
  className,
  placeholder,
  showLineNumbers = true,
  'aria-label': ariaLabel,
  title,
  hint,
  error = null,
  mirrorLabel,
  testId,
}: JsonlEditorProps) {
  const viewRef = useRef<EditorView | null>(null)
  const [mounted, setMounted] = useState(false)
  const boxRef = useRef<HTMLDivElement | null>(null)
  // 软换行后按 CodeMirror 实际内容高度增长；尚未测量时先沿用逻辑行估算。
  const [measured, setMeasured] = useState<{ content: number; chrome: number } | null>(null)
  const autoHeight = useMemo(() => {
    if (measured) return editorAutoHeightFromContent(rows, measured.content, measured.chrome)
    return editorAutoHeight(rows, editorContentLines(value, rows))
  }, [measured, rows, value])
  useEditorAutoGrow(boxRef, autoHeight)
  const [cursor, setCursor] = useState({ line: 1, col: 1 })
  const [copied, setCopied] = useState(false)

  const syncMeasuredHeight = (view: EditorView) => {
    const box = boxRef.current
    const content = Math.ceil(view.contentHeight)
    const chrome = box ? Math.max(0, Math.ceil(box.offsetHeight - view.dom.offsetHeight)) : 0
    setMeasured((previous) =>
      previous?.content === content && previous.chrome === chrome ? previous : { content, chrome },
    )
  }

  const extensions = useMemo(
    () => [
      json(),
      EditorView.lineWrapping,
      JSONL_KEYMAP,
      jsonlDiagField,
      jsonlErrorDecorations,
      jsonlErrorGutter,
      JSONL_THEME,
      EditorView.updateListener.of((update) => {
        if (update.docChanged || update.geometryChanged) syncMeasuredHeight(update.view)
        if (!update.selectionSet && !update.docChanged) return
        const head = update.state.selection.main.head
        const line = update.state.doc.lineAt(head)
        setCursor({ line: line.number, col: head - line.from + 1 })
      }),
      // 刻意**不**给 CodeMirror 内容加 aria-label：可访问名由下面那个 sr-only 镜像 textarea 承担
      // （表单序列化与用例的 toHaveValue/fill 都读它）。两个都叫「runner 1 输入」会让
      // getByLabel 命中两个元素，也会给读屏用户两个同名控件——要改得连镜像一起 aria-hidden，
      // 那是独立的一件事（会牵动一批用例的定位方式）。
      EditorView.contentAttributes.of({
        ...(error ? { 'aria-invalid': 'true' } : {}),
      }),
    ],
    [ariaLabel, error],
  )

  // 第一条错误的行号 → 标行 + 滚过去（列级细节交给页面下方的行内错误列表）
  useEffect(() => {
    const view = viewRef.current
    if (!mounted || !view) return
    if (!error) {
      view.dispatch({ effects: setJsonlDiag.of(null) })
      return
    }
    const doc = view.state.doc
    const lineNo = Math.min(Math.max(1, Math.round(error.line)), doc.lines)
    const line = doc.line(lineNo)
    view.dispatch({
      effects: [setJsonlDiag.of({ lineFrom: line.from, from: line.from, to: line.to }), EditorView.scrollIntoView(line.from, { y: 'center' })],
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
        'resize-y min-h-28 max-h-[70vh]',
        'transition-[border-color,box-shadow] duration-150 focus-within:shadow-[0_0_0_3px_var(--color-ring)]',
        error ? 'border-danger focus-within:border-danger' : 'border-line focus-within:border-primary',
        className,
      )}
      ref={boxRef}
      data-testid={testId ?? 'jsonl-editor'}
      data-jsonl-error={error ? `${error.line}` : undefined}
    >
      {/* 隐藏镜像：表单/测试的 value 通道（toHaveValue 读这里；编辑交互在 CodeMirror） */}
      <textarea
        aria-label={mirrorLabel ?? `${ariaLabel ?? 'JSONL'} 值`}
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        className="sr-only"
        tabIndex={-1}
        spellCheck={false}
      />

      <div className="flex shrink-0 items-center gap-2 border-b border-line bg-surface-2 px-3 py-1.5">
        <FileJson className="size-3.5 shrink-0 text-fg-3" aria-hidden />
        <span className="truncate font-mono text-xs font-medium text-fg">{title ?? ariaLabel ?? 'JSONL'}</span>
        <span className="ml-auto shrink-0 text-2xs tabular-nums text-fg-3" data-testid="jsonl-editor-cursor">
          第 {cursor.line} 行，第 {cursor.col} 列
        </span>
        <button
          type="button"
          onClick={() => void copyValue()}
          aria-label={copied ? '已复制' : '复制'}
          className="inline-flex size-8 shrink-0 items-center justify-center rounded-sm text-fg-3 transition-colors hover:bg-muted hover:text-fg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
        >
          {copied ? <Check className="size-3.5 text-success-text" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
        </button>
      </div>

      <div className="min-h-0 flex-1">
        <CodeMirror
          value={value}
          onChange={(next) => onChange(next)}
          height="100%"
          style={{ height: '100%' }}
          className="h-full"
          placeholder={placeholder}
          theme="light"
          indentWithTab={false}
          basicSetup={{
            lineNumbers: showLineNumbers,
            foldGutter: false,
            highlightActiveLine: false,
            highlightActiveLineGutter: false,
            autocompletion: false,
            bracketMatching: true,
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
          {error ? <span className="text-danger-text">JSONL 校验失败：第 {error.line} 行</span> : null}
          {hint ? <span className="ml-auto truncate text-fg-3">{hint}</span> : null}
        </div>
      ) : null}
    </div>
  )
}
