import { expect, test } from '@playwright/test'
import { editYamlDocument, parseYamlDocument, stackView } from '../src/lib/yaml-doc'

/**
 * YAML 无损适配层（D-90）的单测。
 *
 * 口径：语义、注释、锚点 / alias、merge key、键序不丢；**字节级格式不保证**。
 * 与 jsonl-records 的差别就在这里，所以下面断言的是"内容还在"，不是"字节相同"。
 */

const SOURCE = `# 部署描述
environment:
  queue: genet-exclusive   # 队列不存在 Pod 永久 Pending
roles:
  - name: engine
    image: registry.example.com/flash_stor/vllm-ascend:v1
    replicas: 1
    http:
      ports: [8000]
    files:
      /uc-stack/engine.sh: |
        #!/usr/bin/env bash
        exec vllm serve "$MODEL_PATH"
service:
  role: engine
  type: ClusterIP
  port: 80
`

test('解析：注释与未知字段都在；视图派生出角色列表', () => {
  const parsed = parseYamlDocument(SOURCE)
  expect(parsed.ok).toBe(true)
  const view = stackView(SOURCE)
  expect(view.ok).toBe(true)
  if (!view.ok) return
  expect(view.view.roles.map((role) => role.name)).toEqual(['engine'])
  expect(view.view.roles[0]?.['image']).toBe('registry.example.com/flash_stor/vllm-ascend:v1')
  expect(view.view.values['service']).toEqual({ role: 'engine', type: 'ClusterIP', port: 80 })
})

test('编辑：改一个叶子不丢注释、其他键与块标量正文', () => {
  const result = editYamlDocument(SOURCE, [{ path: ['roles', 0, 'replicas'], value: 2 }])
  expect(result.ok).toBe(true)
  if (!result.ok) return
  expect(result.text).toContain('# 部署描述')
  expect(result.text).toContain('# 队列不存在 Pod 永久 Pending')
  expect(result.text).toContain('replicas: 2')
  expect(result.text).toContain('exec vllm serve "$MODEL_PATH"')
  const view = stackView(result.text)
  expect(view.ok && view.view.roles[0]?.['replicas']).toBe(2)
})

test('编辑：删除键 = 恢复继承；写 null 是显式值', () => {
  const removed = editYamlDocument(SOURCE, [{ path: ['service', 'port'], value: undefined }])
  expect(removed.ok).toBe(true)
  if (!removed.ok) return
  expect(stackView(removed.text).ok && (stackView(removed.text) as { ok: true; view: { values: Record<string, unknown> } }).view.values['service']).toEqual({
    role: 'engine',
    type: 'ClusterIP',
  })

  const explicitNull = editYamlDocument(SOURCE, [{ path: ['service', 'port'], value: null }])
  expect(explicitNull.ok).toBe(true)
  if (!explicitNull.ok) return
  const view = stackView(explicitNull.text)
  expect(view.ok && (view.view.values['service'] as Record<string, unknown>)['port']).toBeNull()
})

test('编辑：缺失的中间层按需补出来（映射 / 列表）', () => {
  const result = editYamlDocument('roles: []\n', [
    { path: ['roles', 0], value: { name: 'engine' } },
    { path: ['roles', 0, 'http', 'ports', 0], value: 8000 },
  ])
  expect(result.ok).toBe(true)
  if (!result.ok) return
  const view = stackView(result.text)
  expect(view.ok).toBe(true)
  if (!view.ok) return
  expect(view.view.roles[0]?.['http']).toEqual({ ports: [8000] })
})

test('编辑：多行字符串写成块标量，不被折成一行', () => {
  const result = editYamlDocument('roles: []\n', [
    { path: ['roles', 0], value: { name: 'engine' } },
    { path: ['roles', 0, 'files', '/uc-stack/engine.sh'], value: '#!/usr/bin/env bash\nset -euo pipefail\nexec vllm serve\n' },
  ])
  expect(result.ok).toBe(true)
  if (!result.ok) return
  expect(result.text).toContain('/uc-stack/engine.sh: |')
  expect(result.text).toContain('exec vllm serve')
})

test('护栏：语法错误带行列号；顶层非映射拒绝；roles 不是具名列表拒绝', () => {
  const broken = stackView('roles:\n  - name: engine\n   image: x\n')
  expect(broken.ok).toBe(false)
  if (broken.ok) return
  expect(broken.line).toBeGreaterThan(0)
  expect(broken.message.length).toBeGreaterThan(0)

  expect(stackView('- a\n- b\n').ok).toBe(false)

  const notList = stackView('roles:\n  engine:\n    image: x\n')
  expect(notList.ok).toBe(true)
  if (!notList.ok) return
  expect(notList.view.rolesError).toContain('roles 必须是列表')

  const noName = stackView('roles:\n  - image: x\n')
  expect(noName.ok).toBe(true)
  if (!noName.ok) return
  expect(noName.view.rolesError).toContain('name')
})

test('护栏：锚点共享的子树拒绝结构化编辑（不部分写入）', () => {
  const anchored = `common: &modelWeights
  name: models
  mountPath: /mnt/model
roles:
  - name: engine
    storage:
      - *modelWeights
`
  const result = editYamlDocument(anchored, [{ path: ['roles', 0, 'storage', 0, 'mountPath'], value: '/mnt/other' }])
  expect(result.ok).toBe(false)
  if (result.ok) return
  expect(result.message).toContain('锚点')
})

test('空文档按空映射处理（可以从零建角色）', () => {
  const view = stackView('')
  expect(view.ok).toBe(true)
  if (!view.ok) return
  expect(view.view.roles).toEqual([])
  const result = editYamlDocument('', [{ path: ['roles', 0], value: { name: 'engine' } }])
  expect(result.ok).toBe(true)
  if (!result.ok) return
  expect(stackView(result.text).ok && (stackView(result.text) as { ok: true; view: { roles: Array<{ name: string }> } }).view.roles[0]?.name).toBe('engine')
})

test('交换列表两项：一次提交里发两条 change，结果是交换而不是覆盖', () => {
  const result = editYamlDocument('gang: [a, b]\n', [
    { path: ['gang', 0], value: 'b' },
    { path: ['gang', 1], value: 'a' },
  ])
  expect(result.ok).toBe(true)
  if (!result.ok) return
  const view = stackView(result.text)
  expect(view.ok && view.view.values['gang']).toEqual(['b', 'a'])
})
