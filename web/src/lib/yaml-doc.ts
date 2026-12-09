/**
 * YAML 原文 ↔ 结构化视图的**无损适配层**（D-90）。
 *
 * 对标 `lib/jsonl-records.ts`：那边一条记录一行、只重写被编辑的记录；YAML 是一整棵文档树，
 * 所以这里的口径是**打在 YAML AST 上的路径编辑**——语义、注释、锚点 / alias、merge key、键序
 * 都不丢，但不保证字节级格式（整份文档重新序列化会重排缩进与引号）。原文始终是唯一事实：
 * 结构化视图每次编辑都从原文重新解析，编辑结果再整体写回。
 *
 * 边界：
 * - 锚点共享的子树**禁止**结构化编辑（改一处会连带改掉其他引用）——返回错误让 UI 提示回原文模式；
 * - 顶层必须是映射（uc-stack values）；空文档按空映射处理（可以从零建角色）；
 * - 删除键 = 恢复继承（chart 默认值），`null` / `{}` / `[]` 是**显式值**，两者语义不同。
 */
import {
  isAlias,
  isMap,
  isScalar,
  isSeq,
  parseDocument,
  Scalar,
  type Document,
  type YAMLMap,
  type YAMLSeq,
} from 'yaml'

/** 指向文档内某个节点的路径：字符串 = 映射键，数字 = 序列下标。 */
export type YamlPath = Array<string | number>

/** 一次结构化编辑：`value === undefined` = 删除该键（恢复继承）。 */
export interface YamlChange {
  path: YamlPath
  value?: unknown
}

export type YamlParseResult =
  | { ok: true; doc: Document }
  | { ok: false; line: number; col: number; message: string }

export type YamlEditResult = { ok: true; text: string } | { ok: false; message: string }

/** uc-stack 的一个角色：`name` 是唯一结构必需键，其余字段开放。 */
export interface StackRole {
  name: string
  [key: string]: unknown
}

export interface StackView {
  /** 顶层值的 JS 投影（锚点 / merge key 已解析）。 */
  values: Record<string, unknown>
  /** 角色列表；`roles` 缺失 = 空列表（可以从零建）。 */
  roles: StackRole[]
  /** `roles` 存在但不是「具名映射列表」时的说明：有它就不渲染角色表单，只给提示。 */
  rolesError?: string
}

export type StackViewResult =
  | { ok: true; view: StackView }
  | { ok: false; line: number; col: number; message: string }

/** 解析原文。语法错误带行列号（与 `validateYamlInput` 同一口径），顶层非映射直接拒绝。 */
export function parseYamlDocument(source: string): YamlParseResult {
  let doc: Document
  try {
    // merge: true —— `<<: *anchor` 按 merge key 解析（读值时能看到合并结果）。
    doc = parseDocument(source, { merge: true })
  } catch (error) {
    return { ok: false, line: 1, col: 1, message: (error as Error).message }
  }
  const first = doc.errors[0]
  if (first) {
    const pos = first.linePos?.[0]
    return {
      ok: false,
      line: pos?.line ?? 1,
      col: pos?.col ?? 1,
      message: first.message.split('\n')[0] ?? first.message,
    }
  }
  if (doc.contents !== null && !isMap(doc.contents)) {
    return { ok: false, line: 1, col: 1, message: '顶层必须是 YAML 映射（roles / service / environment…）' }
  }
  return { ok: true, doc }
}

/** 从已解析文档派生结构化视图（只读，不改文档）。 */
export function stackViewFromDocument(doc: Document): StackView {
  const raw = (doc.toJS({ maxAliasCount: 100 }) ?? {}) as Record<string, unknown>
  const values = isPlainObject(raw) ? raw : {}
  const rolesRaw = values['roles']
  if (rolesRaw === undefined || rolesRaw === null) {
    return { values, roles: [] }
  }
  if (!Array.isArray(rolesRaw)) {
    return { values, roles: [], rolesError: 'roles 必须是列表（每个角色一个映射，含 name）' }
  }
  const roles: StackRole[] = []
  const seen = new Set<string>()
  for (const item of rolesRaw) {
    if (!isPlainObject(item) || typeof item['name'] !== 'string' || !item['name'].trim()) {
      return { values, roles: [], rolesError: 'roles 的每一项都必须是带非空 name 的映射' }
    }
    const name = item['name'] as string
    if (seen.has(name)) {
      return { values, roles: [], rolesError: `角色名重复：${name}` }
    }
    seen.add(name)
    roles.push(item as StackRole)
  }
  return { values, roles }
}

/** 原文 → 视图。解析失败 / 顶层非映射时返回失败（供切换护栏使用）。 */
export function stackView(source: string): StackViewResult {
  const parsed = parseYamlDocument(source)
  if (!parsed.ok) return parsed
  return { ok: true, view: stackViewFromDocument(parsed.doc) }
}

/**
 * 把一批编辑打到原文上并返回新原文。
 * 任何一条编辑落在锚点共享的子树上就**整体失败**（不部分写入），让 UI 提示回原文模式。
 */
export function editYamlDocument(source: string, changes: YamlChange[]): YamlEditResult {
  const parsed = parseYamlDocument(source)
  if (!parsed.ok) {
    return { ok: false, message: `原文无法解析：第 ${parsed.line} 行第 ${parsed.col} 列 ${parsed.message}` }
  }
  const doc = parsed.doc
  if (doc.contents === null) {
    doc.contents = createNode(doc, {}) as Document['contents']
  }
  for (const change of changes) {
    if (change.path.length === 0) {
      return { ok: false, message: '不允许替换整份文档' }
    }
    const located = locate(doc, change.path)
    if (located.alias) {
      return {
        ok: false,
        message: `${formatPath(change.path)} 落在 YAML 锚点 &${located.alias} 共享的节点上，结构化编辑会连带改掉其他引用；请到原文模式修改`,
      }
    }
    if (change.value === undefined) {
      if (located.parent && located.key !== undefined) removeAt(located.parent, located.key)
      continue
    }
    const target = ensureParent(doc, change.path)
    if (!target.ok) return { ok: false, message: target.message }
    writeAt(doc, target.parent, target.key, change.value)
  }
  return { ok: true, text: doc.toString({ lineWidth: 0 }) }
}

/** 路径的可读形态：`roles[0].http.ports`。 */
export function formatPath(path: YamlPath): string {
  let out = ''
  for (const seg of path) {
    if (typeof seg === 'number') out += `[${seg}]`
    else out += out ? `.${seg}` : seg
  }
  return out
}

// ---- 内部：AST 遍历 ----------------------------------------------------------

type Located =
  | { parent: YAMLMap | YAMLSeq; key: string | number; alias?: undefined }
  | { parent?: undefined; key?: undefined; alias: string }
  | { parent?: undefined; key?: undefined; alias?: undefined }

/** 只读定位：找到 path 的父集合与末段键；途中遇到 alias 或缺失就分别报告。 */
function locate(doc: Document, path: YamlPath): Located {
  let cur: unknown = doc.contents
  for (let i = 0; i < path.length - 1; i += 1) {
    if (isAlias(cur)) return { alias: cur.source }
    const seg = path[i]
    if (isMap(cur)) {
      if (typeof seg !== 'string') return {}
      const pair = findPair(cur, seg)
      if (!pair) return {}
      cur = pair.value
      continue
    }
    if (isSeq(cur)) {
      if (typeof seg !== 'number') return {}
      cur = cur.items[seg]
      continue
    }
    return {}
  }
  if (isAlias(cur)) return { alias: cur.source }
  const key = path[path.length - 1]
  if (isMap(cur) && typeof key === 'string') return { parent: cur, key }
  if (isSeq(cur) && typeof key === 'number') return { parent: cur, key }
  return {}
}

type ParentResult =
  | { ok: true; parent: YAMLMap | YAMLSeq; key: string | number }
  | { ok: false; message: string }

/** 定位父集合，缺失的中间层按下一段的类型补出来（映射 / 序列）。 */
function ensureParent(doc: Document, path: YamlPath): ParentResult {
  let cur: unknown = doc.contents
  for (let i = 0; i < path.length - 1; i += 1) {
    if (isAlias(cur)) {
      return { ok: false, message: `${formatPath(path.slice(0, i + 1))} 是 YAML 锚点共享节点，请到原文模式修改` }
    }
    const seg = path[i]
    const nextIsIndex = typeof path[i + 1] === 'number'
    if (isMap(cur)) {
      if (typeof seg !== 'string') {
        return { ok: false, message: `${formatPath(path.slice(0, i + 1))} 是映射，不能用下标访问` }
      }
      const pair = findPair(cur, seg)
      if (!pair) {
        cur.flow = false // 新建的中间层要能放块集合 / 块标量
        cur.set(seg, createNode(doc, nextIsIndex ? [] : {}))
      }
      cur = findPair(cur, seg)?.value
      continue
    }
    if (isSeq(cur)) {
      if (typeof seg !== 'number') {
        return { ok: false, message: `${formatPath(path.slice(0, i + 1))} 是列表，不能用键访问` }
      }
      if (seg < 0 || seg > cur.items.length) {
        return { ok: false, message: `${formatPath(path.slice(0, i + 1))} 超出列表范围` }
      }
      if (seg === cur.items.length) cur.add(createNode(doc, nextIsIndex ? [] : {}))
      cur = cur.items[seg]
      continue
    }
    return { ok: false, message: `${formatPath(path.slice(0, i + 1))} 不是映射或列表，无法写入` }
  }
  const key = path[path.length - 1]
  if (isMap(cur) && typeof key === 'string') return { ok: true, parent: cur, key }
  if (isSeq(cur) && typeof key === 'number') return { ok: true, parent: cur, key }
  return { ok: false, message: `${formatPath(path)} 的父节点不是映射或列表，无法写入` }
}

function writeAt(doc: Document, parent: YAMLMap | YAMLSeq, key: string | number, value: unknown): void {
  // flow 集合里放不下块标量 / 块集合（YAML 语法限制）：写入这类值时把父集合转成 block。
  // 纯标量（数字 / 短字符串）不动父集合的既有风格，`ports: [8000]` 仍是 flow。
  const needsBlock =
    (typeof value === 'string' && value.includes('\n')) || (typeof value === 'object' && value !== null)
  if (needsBlock && parent.flow === true) parent.flow = false
  const node = createNode(doc, value)
  if (isSeq(parent) && typeof key === 'number') {
    if (key >= parent.items.length) parent.add(node)
    else parent.items[key] = node
    return
  }
  if (isMap(parent) && typeof key === 'string') {
    parent.set(key, node)
  }
}

/**
 * 新建节点并固定输出风格。
 *
 * `Document.createNode` 建的集合默认 `flow` 未定义，直接序列化会变成 flow 风格
 * （`{name: engine}`），而且 flow 集合里**不允许**块标量——多行脚本会被退化成双引号字符串。
 * 所以集合一律 `flow = false`，多行字符串一律块标量（`|`，正文不折行）。
 */
function createNode(doc: Document, value: unknown) {
  const node = doc.createNode(value)
  if (isMap(node) || isSeq(node)) {
    ;(node as YAMLMap | YAMLSeq).flow = false
  } else if (isScalar(node) && typeof value === 'string' && value.includes('\n')) {
    ;(node as Scalar).type = Scalar.BLOCK_LITERAL
  }
  return node
}

function removeAt(parent: YAMLMap | YAMLSeq, key: string | number): void {
  if (isSeq(parent) && typeof key === 'number') {
    if (key >= 0 && key < parent.items.length) parent.items.splice(key, 1)
    return
  }
  if (isMap(parent) && typeof key === 'string') parent.delete(key)
}

function findPair(map: YAMLMap, key: string): { value: unknown } | undefined {
  for (const pair of map.items) {
    const pairKey = pair.key
    if (isScalar(pairKey) ? pairKey.value === key : pairKey === key) return pair
  }
  return undefined
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}
