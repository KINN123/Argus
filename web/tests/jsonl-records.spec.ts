import { expect, test } from '@playwright/test'
import {
  addJsonlRecord,
  ensureJsonlRecord,
  jsonlRecords,
  parseJsonlDocument,
  removeJsonlRecord,
  serializeJsonlDocument,
  updateJsonlRecord,
} from '../src/lib/jsonl-records'
import { formatJsonl, validateJsonlInput } from '../src/lib/input-validate'

test('JSONL 文档：未编辑时逐字节保留 CRLF、注释、空行、未知字段和尾随换行', () => {
  const text = '# 保留注释\r\n\r\n{"dataset":"/a","unknown":{"x":1}}\r\n{"dataset":"/b","note":""}\r\n'
  const parsed = parseJsonlDocument(text)
  expect(parsed.ok).toBe(true)
  if (!parsed.ok) return
  expect(serializeJsonlDocument(parsed.document)).toBe(text)
  expect(formatJsonl(text).keptInvalid).toBe(0)
  expect(validateJsonlInput(text, [])).toEqual([])
})

test('JSONL 文档：只序列化被编辑记录，其他记录与注释原文不变', () => {
  const text = '# groups\r\n{"dataset":"/a", "limit": 1}\r\n\r\n{"dataset":"/b","enabled":false}\r\n'
  const parsed = parseJsonlDocument(text)
  expect(parsed.ok).toBe(true)
  if (!parsed.ok) return
  const second = jsonlRecords(parsed.document)[1]!
  const next = updateJsonlRecord(parsed.document, second.id, { ...second.value, limit: 0 })
  expect(serializeJsonlDocument(next)).toBe(
    '# groups\r\n{"dataset":"/a", "limit": 1}\r\n\r\n{"dataset":"/b","enabled":false,"limit":0}\r\n',
  )
})

test('JSONL 文档：编辑一个字段不改变同记录未编辑的 int64、高精度小数和超大指数', () => {
  const text = '{"dataset":"/a","unknown":9007199254740993,"nested":{"decimal":2.370,"big":2.3e+500}}'
  const parsed = parseJsonlDocument(text)
  expect(parsed.ok).toBe(true)
  if (!parsed.ok) return
  const record = jsonlRecords(parsed.document)[0]!
  const next = updateJsonlRecord(parsed.document, record.id, { ...record.value, dataset: '/changed' })
  expect(serializeJsonlDocument(next)).toBe(
    '{"dataset":"/changed","unknown":9007199254740993,"nested":{"decimal":2.370,"big":2.3e+500}}',
  )
})

test('JSONL 文档：空输入的虚拟必填表单不落原文，实际编辑才生成记录', () => {
  const parsed = parseJsonlDocument('')
  expect(parsed.ok).toBe(true)
  if (!parsed.ok) return
  const document = ensureJsonlRecord(parsed.document)
  const record = jsonlRecords(document)[0]!
  expect(record.virtual).toBe(true)
  expect(serializeJsonlDocument(document)).toBe('')

  const edited = updateJsonlRecord(document, record.id, { dataset: '', enabled: false, limit: 0 })
  expect(serializeJsonlDocument(edited)).toBe('{"dataset":"","enabled":false,"limit":0}')
})

test('JSONL 文档：新增/删除记录保序，删除最后一条后只保留 trivia', () => {
  const parsed = parseJsonlDocument('# c\n{"n":1}\n{"n":2}')
  expect(parsed.ok).toBe(true)
  if (!parsed.ok) return
  const added = addJsonlRecord(parsed.document)
  expect(serializeJsonlDocument(added.document)).toBe('# c\n{"n":1}\n{"n":2}\n{}')
  expect(jsonlRecords(added.document).map((record) => serializeJsonlDocument({ ...added.document, nodes: [record] }))).toEqual([
    '{"n":1}\n',
    '{"n":2}\n',
    '{}',
  ])

  const second = jsonlRecords(added.document)[1]!
  const removed = removeJsonlRecord(added.document, second.id)
  expect(serializeJsonlDocument(removed)).toBe('# c\n{"n":1}\n{}')

  const withoutFirst = removeJsonlRecord(removed, jsonlRecords(removed)[0]!.id)
  const withoutRecords = removeJsonlRecord(withoutFirst, jsonlRecords(withoutFirst)[0]!.id)
  expect(serializeJsonlDocument(withoutRecords)).toBe('# c\n')
})

test('JSONL 文档：非法 JSON、顶层数组和跨行对象均拒绝静默结构化', () => {
  expect(parseJsonlDocument('{"a":1,\n"b":2}').ok).toBe(false)
  expect(parseJsonlDocument('[{"a":1}]').ok).toBe(false)
  expect(parseJsonlDocument('2.370').ok).toBe(false)
  expect(parseJsonlDocument('null').ok).toBe(false)
})
