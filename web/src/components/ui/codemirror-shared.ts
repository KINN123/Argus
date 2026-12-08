import {
  Decoration,
  EditorView,
  GutterMarker,
  RangeSet,
  RangeSetBuilder,
  StateEffect,
  StateField,
  gutter,
  keymap,
} from '@uiw/react-codemirror'

/**
 * JSONL 与 YAML 两个编辑器的**共用 CodeMirror 管道**。
 *
 * 两个文件原本各抄了一份：诊断 StateField / Effect、gutter 圆点、行底与波浪线装饰、
 * Tab 缩进 keymap、整套 theme——只有 CSS 类前缀（`cm-jsonl-*` / `cm-yaml-*`）不同。
 * 抄两份已经漂移了四处（其中一处是硬编码色值绕过了 token 体系），所以收进这里按前缀生成。
 *
 * 刻意**不**抽成一个大组件：两个编辑器的工具条、页脚、自动增高与扩展（YAML 不开 lineWrapping、
 * bracketMatching 关掉）是有意不同的，强行合并只会得到一堆开关。
 */

/** 错误标注的坐标：行首（gutter 圆点 + 整行底色）+ 列级起止（波浪线） */
export interface EditorDiag {
  lineFrom: number
  from: number
  to: number
}

export type EditorPrefix = 'jsonl' | 'yaml'

/**
 * 一套 lint 样式的错误标注（不引 `@codemirror/lint`：它只是 `@uiw/react-codemirror` 的传递 peer，
 * 从 `src/` 直接 import 解析不到）。用 CM6 自带的 StateField + Decoration + gutter 复刻。
 */
export function createErrorMarkers(prefix: EditorPrefix) {
  /** 唯一的写入通道：`null` = 清掉标注 */
  const setDiag = StateEffect.define<EditorDiag | null>()

  const diagField = StateField.define<EditorDiag | null>({
    create: () => null,
    update(value, tr) {
      for (const effect of tr.effects) if (effect.is(setDiag)) return effect.value
      // 文档一改，旧坐标就作废：先清掉，等页面重新解析后再标（避免标到错行）
      return tr.docChanged ? null : value
    },
  })

  class ErrorDot extends GutterMarker {
    override toDOM(): Node {
      const dot = document.createElement('span')
      dot.className = `cm-${prefix}-error-dot`
      dot.textContent = '●'
      dot.setAttribute('aria-hidden', 'true')
      return dot
    }
  }

  /** 占位圆点：只用来撑出 gutter 宽度，本身是隐藏的（别让它被当成「有错误」） */
  class SpacerDot extends GutterMarker {
    override toDOM(): Node {
      const dot = document.createElement('span')
      dot.className = `cm-${prefix}-error-spacer`
      dot.textContent = '●'
      dot.setAttribute('aria-hidden', 'true')
      return dot
    }
  }

  const errorDot = new ErrorDot()
  const errorLineDeco = Decoration.line({ class: `cm-${prefix}-error-line` })
  const errorMarkDeco = Decoration.mark({ class: `cm-${prefix}-error-mark` })

  /** 行底 + 列级波浪线（两者都必须按 from 升序塞进 RangeSetBuilder） */
  const errorDecorations = EditorView.decorations.from(diagField, (diag) => {
    if (!diag) return Decoration.none
    const builder = new RangeSetBuilder<Decoration>()
    builder.add(diag.lineFrom, diag.lineFrom, errorLineDeco)
    if (diag.to > diag.from) builder.add(diag.from, diag.to, errorMarkDeco)
    return builder.finish()
  })

  const errorGutter = gutter({
    class: `cm-${prefix}-error-gutter`,
    markers: (view) => {
      const diag = view.state.field(diagField, false)
      return diag ? RangeSet.of([errorDot.range(diag.lineFrom)]) : RangeSet.empty
    },
    // 标注由 StateField 驱动：只有它变了才需要重画 gutter（否则每次输入都重排）
    lineMarkerChange: (update) => update.transactions.some((tr) => tr.effects.some((e) => e.is(setDiag))),
    initialSpacer: () => new SpacerDot(),
  })

  return { setDiag, diagField, errorDecorations, errorGutter }
}

const INDENT = '  '

/**
 * Tab 一律插 **2 个空格**（YAML 的缩进不允许 Tab；JSONL 里 Tab 同样不该出现在记录内）；
 * 有选区时整段右移。
 */
function insertIndent(view: EditorView): boolean {
  const { state } = view
  const changes: Array<{ from: number; to: number; insert: string }> = []
  for (const range of state.selection.ranges) {
    if (range.empty) {
      changes.push({ from: range.from, to: range.from, insert: INDENT })
      continue
    }
    for (let n = state.doc.lineAt(range.from).number; n <= state.doc.lineAt(range.to).number; n += 1) {
      const line = state.doc.line(n)
      changes.push({ from: line.from, to: line.from, insert: INDENT })
    }
  }
  if (changes.length === 0) return false
  view.dispatch({ changes, userEvent: 'input', scrollIntoView: true })
  return true
}

/** 两个编辑器共用的 Tab keymap（扩展是不可变的，可以共用同一个实例）。 */
export const tabKeymap = keymap.of([{ key: 'Tab', run: insertIndent }])

/**
 * 两个编辑器共用的外观；错误相关的类名按 prefix 生成。
 *
 * 颜色**只用 token**：YAML 那份以前把错误行底色写成硬编码的 `rgba(239, 68, 68, 0.08)`，
 * 绕过了 `ui-audit.mjs` 在查的"裸色值"纪律——现在统一走 `var(--color-danger-weak)`。
 */
export function createEditorTheme(prefix: EditorPrefix) {
  return EditorView.theme({
    '&': {
      height: '100%',
      fontSize: '12px',
      lineHeight: '1.7',
      backgroundColor: 'transparent',
      color: 'var(--color-fg)',
    },
    '&.cm-focused': { outline: 'none' },
    '.cm-scroller': { fontFamily: 'var(--font-mono)', overflow: 'auto' },
    '.cm-content': { padding: '8px 0', caretColor: 'var(--color-fg)' },
    '.cm-line': { padding: '0 10px' },
    '.cm-gutters': {
      backgroundColor: 'var(--color-surface-3)',
      color: 'var(--color-fg-3)',
      border: 'none',
      borderRight: '1px solid var(--color-line-soft)',
    },
    '.cm-lineNumbers .cm-gutterElement': { padding: '0 6px 0 8px', minWidth: '24px', fontSize: '12px' },
    [`.cm-${prefix}-error-gutter`]: { width: '14px' },
    [`.cm-${prefix}-error-gutter .cm-gutterElement`]: { display: 'grid', placeItems: 'center', padding: 0 },
    [`.cm-${prefix}-error-dot`]: { color: 'var(--color-danger)', fontSize: '9px', lineHeight: '1.7' },
    [`.cm-${prefix}-error-line`]: { backgroundColor: 'var(--color-danger-weak)' },
    [`.cm-${prefix}-error-mark`]: {
      textDecoration: 'underline wavy var(--color-danger)',
      textUnderlineOffset: '2px',
    },
    '.cm-placeholder': { color: 'var(--color-fg-3)' },
  })
}
