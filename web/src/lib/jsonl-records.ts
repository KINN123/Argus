import { isLosslessNumber, parse as parseLosslessJson, stringify as stringifyLosslessJson } from 'lossless-json'

/**
 * JSONL 原文 ↔ 结构化表单的**无损适配层**。
 *
 * 每条记录、注释和空行都保留原文与行尾；只有显式编辑过的记录才重新序列化。
 * 数字使用 lossless-json 保留原始 token，编辑任何字段都不会损坏同记录的 int64 / 高精度小数。
 * 空输入会由表单层补一条 virtual 记录用于展示必填字段，未编辑前不落进原文。
 */

export interface JsonlRecordNode {
  id: string
  kind: 'record'
  raw: string
  ending: string
  value: Record<string, unknown>
  dirty: boolean
  virtual?: boolean
}

export interface JsonlTriviaNode {
  id: string
  kind: 'trivia'
  raw: string
  ending: string
}

export type JsonlNode = JsonlRecordNode | JsonlTriviaNode

export interface JsonlDocument {
  nodes: JsonlNode[]
  eol: string
}

export type JsonlParseResult =
  | { ok: true; document: JsonlDocument }
  | { ok: false; line: number; message: string }

let nextNodeId = 0

function nodeId(prefix: string): string {
  nextNodeId += 1
  return `${prefix}-${nextNodeId}`
}

function emptyRecord(virtual = false): JsonlRecordNode {
  return { id: nodeId('record'), kind: 'record', raw: '', ending: '', value: {}, dirty: virtual === false, virtual }
}

function appendNode(document: JsonlDocument, node: JsonlNode): JsonlDocument {
  const nodes = [...document.nodes]
  const last = nodes[nodes.length - 1]
  if (last && last.ending === '') nodes[nodes.length - 1] = { ...last, ending: document.eol }
  nodes.push({ ...node, ending: '' })
  return { ...document, nodes }
}

/** 空输入/只有注释时也返回一条仅供表单展示的虚拟记录；序列化会跳过未编辑的虚拟记录。 */
export function ensureJsonlRecord(document: JsonlDocument): JsonlDocument {
  return document.nodes.some((node) => node.kind === 'record') ? document : appendNode(document, emptyRecord(true))
}

export function jsonlRecords(document: JsonlDocument): JsonlRecordNode[] {
  return document.nodes.filter((node): node is JsonlRecordNode => node.kind === 'record')
}

export function jsonlRecordLine(document: JsonlDocument, id: string): number {
  const index = document.nodes.findIndex((node) => node.id === id)
  return index < 0 ? 1 : index + 1
}

export function serializeJsonlDocument(document: JsonlDocument): string {
  return document.nodes
    .filter((node) => node.kind !== 'record' || !node.virtual)
    .map((node) => `${node.kind === 'record' && node.dirty ? stringifyLosslessJson(node.value) ?? node.raw : node.raw}${node.ending}`)
    .join('')
}

/** 逐行解析；空行与去空白后以 # 开头的行是 trivia，其他行必须是完整 JSON object。 */
export function parseJsonlDocument(text: string): JsonlParseResult {
  const document: JsonlDocument = { nodes: [], eol: text.includes('\r\n') ? '\r\n' : '\n' }
  let start = 0
  let line = 1

  while (start < text.length) {
    const newline = text.indexOf('\n', start)
    const end = newline < 0 ? text.length : newline
    let raw = text.slice(start, end)
    let ending = newline < 0 ? '' : '\n'
    if (ending && raw.endsWith('\r')) {
      raw = raw.slice(0, -1)
      ending = '\r\n'
    }

    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#')) {
      document.nodes.push({ id: nodeId('line'), kind: 'trivia', raw, ending })
    } else {
      try {
        const value: unknown = parseLosslessJson(trimmed)
        if (value === null || typeof value !== 'object' || Array.isArray(value) || isLosslessNumber(value)) {
          return { ok: false, line, message: '每行必须是一个 JSON 对象（一条记录）' }
        }
        document.nodes.push({
          id: nodeId('record'),
          kind: 'record',
          raw,
          ending,
          value: value as Record<string, unknown>,
          dirty: false,
        })
      } catch (error) {
        return { ok: false, line, message: `JSON 语法错误：${error instanceof Error ? error.message : String(error)}` }
      }
    }

    if (newline < 0) break
    start = newline + 1
    line += 1
  }

  return { ok: true, document }
}

/** 修改一条记录；只把这条标脏，其他记录、注释、空行与行尾原样保留。 */
export function updateJsonlRecord(document: JsonlDocument, id: string, value: Record<string, unknown>): JsonlDocument {
  return {
    ...document,
    nodes: document.nodes.map((node) =>
      node.kind === 'record' && node.id === id
        ? { ...node, value, dirty: true, virtual: false }
        : node,
    ),
  }
}

/** 新增记录是显式内容变更：若首条仍是虚拟占位，同时把它落成 {}，避免记录凭空消失。 */
export function addJsonlRecord(document: JsonlDocument): { document: JsonlDocument; id: string } {
  const materialized: JsonlDocument = {
    ...document,
    nodes: document.nodes.map((node) =>
      node.kind === 'record' && node.virtual ? { ...node, virtual: false, dirty: true } : node,
    ),
  }
  const record = emptyRecord()
  return { document: appendNode(materialized, record), id: record.id }
}

export function removeJsonlRecord(document: JsonlDocument, id: string): JsonlDocument {
  const next = { ...document, nodes: document.nodes.filter((node) => node.id !== id) }
  return ensureJsonlRecord(next)
}
