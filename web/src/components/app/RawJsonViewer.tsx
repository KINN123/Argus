import CodeMirror, { EditorView } from '@uiw/react-codemirror'
import { json } from '@codemirror/lang-json'

/**
 * 只读 JSON 预览（PoolPanel 抽屉里的「Genet 原始 JSON」）。
 *
 * 单独成文件是为了让 CodeMirror 能被 `lazy()` 拆出去：它连同 lang-json 约 424KB（138KB gz），
 * 而全站唯一的用处就是这块折叠区——静态 import 会把它拖进概览页的关键路径。
 */

/** 模块级常量：`basicSetup` 是内联对象时每次渲染都会让 CodeMirror 整套重配 */
const BASIC_SETUP = { lineNumbers: true, foldGutter: true, highlightActiveLine: false } as const
const EXTENSIONS = [json(), EditorView.lineWrapping]

export default function RawJsonViewer({ value }: { value: string }) {
  return (
    <CodeMirror
      value={value}
      readOnly
      editable={false}
      extensions={EXTENSIONS}
      theme="light"
      basicSetup={BASIC_SETUP}
      height="280px"
    />
  )
}
