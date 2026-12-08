import { expect, test, type Page } from '@playwright/test'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import type { TaskManifest } from '../src/api/types'

async function openSubmit(page: Page): Promise<void> {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/submit')
  await expect(page.getByLabel('runner 1 Runner')).toContainText('aisbench', { timeout: 15_000 })
}

async function switchRaw(page: Page): Promise<void> {
  await page.getByTestId('input-mode-1').getByRole('button', { name: '原始 JSONL' }).click()
  await expect(page.getByTestId('jsonl-editor-1')).toBeVisible()
}

async function openRichSchemaSubmit(page: Page): Promise<void> {
  await openSubmit(page)
  await page.evaluate(async () => {
    const mock = (await import('/src/api/mock.ts')) as {
      mockApi: {
        listRunners: (query?: unknown) => Promise<Array<{ name: string; parameters: Array<Record<string, unknown>> }>>
      }
    }
    const original = mock.mockApi.listRunners.bind(mock.mockApi)
    mock.mockApi.listRunners = async (query) => {
      const items = await original(query)
      return items.map((runner) => runner.name === 'aisbench-acc'
        ? {
            ...runner,
            parameters: [
              { name: 'dataset', type: 'string', required: true },
              { name: 'enabled', type: 'boolean', required: true },
              { name: 'ratio', type: 'number', required: true, default: 0.5 },
              { name: 'config', type: 'object', required: true },
              { name: 'tags', type: 'array', required: true },
              { name: 'note', type: 'string', required: false },
            ],
          }
        : runner)
    }
  })
  await page.getByRole('link', { name: '概览' }).click()
  await page.getByRole('link', { name: '提交 Task' }).click()
  await page.getByTestId('input-mode-1').getByRole('button', { name: '结构化' }).click()
  await expect(page.getByTestId('runner-structured-input-1')).toBeVisible({ timeout: 15_000 })
}

test('默认原始 JSONL；切到结构化后只展开必填，可选参数、抽屉添加和 dry-run 原文保持一致', async ({ page }) => {
  await openSubmit(page)
  // 默认视图是原始 JSONL（2026-12-05 决策）：提交原文是唯一事实，结构化是可选视图。
  await expect(page.getByTestId('jsonl-editor-1')).toBeVisible()
  await expect(page.getByTestId('input-validate-1')).toBeVisible()
  await page.getByTestId('input-mode-1').getByRole('button', { name: '结构化' }).click()
  const form = page.getByTestId('runner-structured-input-1')
  const raw = page.getByTestId('runner-structured-input-1-value')
  await expect(form).toBeVisible()
  await expect(page.getByTestId('input-validate-1')).toHaveCount(0)
  await expect(page.getByTestId('input-format-1')).toHaveCount(0)
  await expect(page.getByTestId('input-1-fill-example')).toHaveCount(0)
  await expect(page.getByTestId('input-expand-1')).toBeVisible()
  await expect(raw).toHaveValue('')
  await expect(form.getByTestId('runner-structured-input-1-remove-record')).toBeDisabled()
  await expect(form.getByTestId('runner-structured-input-1-field-dataset')).toHaveValue('')
  await expect(form.getByTestId('runner-structured-input-1-field-limit')).toHaveCount(0)
  const dataset = form.getByTestId('runner-structured-input-1-field-dataset')
  const datasetLabel = form.locator('label[for="runner-structured-input-1-dataset"]')
  await expect(form.getByText('数据集在容器内的绝对路径')).toHaveCount(0)
  const datasetHelp = form.getByRole('button', { name: '查看参数 dataset 说明' })
  // ? 帮助是**悬停 / 聚焦即开**的浅色面板（2026-12-08 从点击开合改过来；issue #233：说明含整段
  // markdown，反色单行 tooltip 装不下）——面板内容按 MarkdownView 渲染，toContainText 仍按纯文本匹配。
  await datasetHelp.hover()
  await expect(page.getByTestId('param-help-popover')).toContainText('数据集在容器内的绝对路径')
  await dataset.click()
  const labelBox = await datasetLabel.boundingBox()
  const inputBox = await dataset.boundingBox()
  expect(Math.abs((labelBox?.y ?? 0) + (labelBox?.height ?? 0) / 2 - (inputBox?.y ?? 0) - (inputBox?.height ?? 0) / 2)).toBeLessThanOrEqual(2)
  expect((await form.boundingBox())?.height ?? Number.POSITIVE_INFINITY).toBeLessThan(200)

  await form.getByTestId('runner-structured-input-1-add-field').selectOption('limit')
  await expect(form.getByTestId('runner-structured-input-1-field-limit')).toHaveValue('')
  const optionalBox = await form.getByTestId('runner-structured-input-1-field-limit').boundingBox()
  expect(Math.abs((optionalBox?.y ?? 0) - (inputBox?.y ?? 0))).toBeLessThanOrEqual(1)
  await expect(raw).toHaveValue('')
  await form.getByTestId('runner-structured-input-1-field-dataset').fill('/data/a')
  await form.getByTestId('runner-structured-input-1-field-limit').fill('0')
  expect(JSON.parse(await raw.inputValue())).toEqual({ dataset: '/data/a', limit: 0 })

  await form.getByTestId('runner-structured-input-1-remove-limit').click()
  expect(JSON.parse(await raw.inputValue())).toEqual({ dataset: '/data/a' })

  await page.locator('[data-testid="runner-runner-detail"]').first().click()
  await page.locator('[data-testid="drawer-copy-param"][data-param="limit"]').click()
  await page.getByRole('button', { name: '关闭' }).click()
  expect(JSON.parse(await raw.inputValue())).toEqual({ dataset: '/data/a', limit: 1 })
  await expect(form.getByTestId('runner-structured-input-1-field-limit')).toHaveValue('1')

  await page.evaluate(async () => {
    const mock = (await import('/src/api/mock.ts')) as {
      mockApi: { dryRun: (manifest: TaskManifest) => Promise<unknown> }
    }
    const original = mock.mockApi.dryRun.bind(mock.mockApi)
    const capture = window as Window & { __runnerDryRunInputs?: string[] }
    capture.__runnerDryRunInputs = []
    mock.mockApi.dryRun = async (manifest) => {
      capture.__runnerDryRunInputs?.push(manifest.task.runners?.[0]?.input ?? '')
      return original(manifest)
    }
  })
  await page.getByTestId('validate-task').click()
  await expect(page.getByText('dry-run 通过')).toBeVisible({ timeout: 15_000 })
  const structuredInput = await raw.inputValue()

  await switchRaw(page)
  await expect(page.getByTestId('input-validate-1')).toBeVisible()
  await expect(page.getByTestId('input-format-1')).toBeVisible()
  await expect(page.getByTestId('input-1-fill-example')).toBeVisible()
  await expect(page.getByLabel('runner 1 输入')).toHaveValue(structuredInput)
  await page.getByTestId('validate-task').click()
  await expect(page.getByText('dry-run 通过')).toBeVisible({ timeout: 15_000 })
  const captured = await page.evaluate(() => (window as Window & { __runnerDryRunInputs?: string[] }).__runnerDryRunInputs)
  expect(captured).toEqual([structuredInput, structuredInput])
})

test('六种参数类型写回真实 JSON 类型，并区分 false、0、空字符串与缺失', async ({ page }) => {
  await openRichSchemaSubmit(page)
  const form = page.getByTestId('runner-structured-input-1')
  const raw = form.getByTestId('runner-structured-input-1-value')
  await expect(form.getByTestId('runner-structured-input-1-field-note')).toHaveCount(0)
  await expect(raw).toHaveValue('')

  const dataset = form.getByTestId('runner-structured-input-1-field-dataset')
  await dataset.fill('/tmp/a')
  await dataset.fill('')
  await form.getByTestId('runner-structured-input-1-field-enabled').selectOption('false')
  await form.getByTestId('runner-structured-input-1-field-ratio').fill('0')
  await form.getByTestId('runner-structured-input-1-field-config').fill('{"x":1}')
  await form.getByTestId('runner-structured-input-1-field-tags').fill('[0,false]')
  await form.getByTestId('runner-structured-input-1-add-field').selectOption('note')
  const note = form.getByTestId('runner-structured-input-1-field-note')
  await note.fill('filled')
  await note.fill('')

  const value = JSON.parse(await raw.inputValue()) as Record<string, unknown>
  expect(value).toEqual({ dataset: '', enabled: false, ratio: 0, config: { x: 1 }, tags: [0, false], note: '' })
  expect(Object.hasOwn(value, 'note')).toBe(true)

  // 布尔“未填写”必须回到字段缺失，而不是写入空字符串。
  const enabled = form.getByTestId('runner-structured-input-1-field-enabled')
  await enabled.selectOption('')
  expect(Object.hasOwn(JSON.parse(await raw.inputValue()), 'enabled')).toBe(false)
  await expect(form.getByText('缺少必填字段 enabled')).toBeVisible()
  await enabled.selectOption('false')
  expect(JSON.parse(await raw.inputValue()).enabled).toBe(false)

  await form.getByTestId('runner-structured-input-1-field-ratio').fill('9007199254740993')
  expect(await raw.inputValue()).toContain('"ratio":9007199254740993')
  await form.getByTestId('runner-structured-input-1-field-ratio').fill('0')
  await form.getByTestId('runner-structured-input-1-field-config').fill('{"id":9007199254740993,"decimal":2.370,"big":2.3e+500}')
  expect(await raw.inputValue()).toContain('"config":{"id":9007199254740993,"decimal":2.370,"big":2.3e+500}')

  await form.getByTestId('runner-structured-input-1-field-config').fill('2.370')
  await expect(form.getByText('请输入 JSON 对象')).toBeVisible()
  expect(JSON.parse(await raw.inputValue()).config).toBe('2.370')

  await form.getByTestId('runner-structured-input-1-field-config').fill('{')
  await expect(form.getByText(/JSON 语法错误/).first()).toBeVisible()
  expect(JSON.parse(await raw.inputValue()).config).toBe('{')
  await form.getByTestId('runner-structured-input-1-field-config').fill('{"x":2}')
  expect(JSON.parse(await raw.inputValue()).config).toEqual({ x: 2 })

  // 主页面是内部滚动，fullPage 也截不全 Runner；单独保存完整卡片供密度评审。
  const captureDir = join(process.cwd(), '.data', 'ux-overhaul')
  mkdirSync(captureDir, { recursive: true })
  await page.getByTestId('runner-row-1').screenshot({ path: join(captureDir, 'runner-structured-compact.png') })

  await form.getByTestId('runner-structured-input-1-remove-note').click()
  expect(Object.hasOwn(JSON.parse(await raw.inputValue()), 'note')).toBe(false)
})

test('多记录新增、编辑、切换与删除保持执行顺序', async ({ page }) => {
  await openSubmit(page)
  await page.getByTestId('input-mode-1').getByRole('button', { name: '结构化' }).click()
  const form = page.getByTestId('runner-structured-input-1')
  const raw = form.getByTestId('runner-structured-input-1-value')
  await form.getByTestId('runner-structured-input-1-field-dataset').fill('/data/a')
  await form.getByTestId('runner-structured-input-1-add-record').click()
  await expect(form.getByTestId('runner-structured-input-1-record')).toContainText('记录 2')
  await form.getByTestId('runner-structured-input-1-field-dataset').fill('/data/b')
  await form.getByTestId('runner-structured-input-1-add-field').selectOption('limit')
  await form.getByTestId('runner-structured-input-1-field-limit').fill('0')
  expect(await raw.inputValue()).toBe('{"dataset":"/data/a"}\n{"dataset":"/data/b","limit":0}')

  await form.getByTestId('runner-structured-input-1-record').selectOption({ label: '记录 1 · 第 1 行' })
  await expect(form.getByTestId('runner-structured-input-1-field-dataset')).toHaveValue('/data/a')
  await form.getByTestId('runner-structured-input-1-remove-record').click()
  await expect(raw).toHaveValue('{"dataset":"/data/b","limit":0}')
  await expect(form.getByTestId('runner-structured-input-1-field-dataset')).toHaveValue('/data/b')
})

test('原文与结构化无损往返；编辑只规范化当前记录，非法原文拒绝切换', async ({ page }) => {
  await openSubmit(page)
  await switchRaw(page)
  const source = '# 保留注释\n\n{"dataset":"/data/a","unknown":{"x":1,"id":9007199254740993},"limit":0}\n{"dataset":"/data/b","note":""}\n'
  await page.getByLabel('runner 1 输入').fill(source)

  await page.getByTestId('input-mode-1').getByRole('button', { name: '结构化' }).click()
  const form = page.getByTestId('runner-structured-input-1')
  await expect(form).toBeVisible()
  await expect(form.getByText('未声明字段（1）')).toBeVisible()
  await page.getByTestId('input-mode-1').getByRole('button', { name: '原始 JSONL' }).click()
  await expect(page.getByLabel('runner 1 输入')).toHaveValue(source)

  await page.getByTestId('input-mode-1').getByRole('button', { name: '结构化' }).click()
  await form.getByTestId('runner-structured-input-1-field-dataset').fill('/changed')
  await page.getByTestId('input-mode-1').getByRole('button', { name: '原始 JSONL' }).click()
  await expect(page.getByLabel('runner 1 输入')).toHaveValue(
    '# 保留注释\n\n{"dataset":"/changed","unknown":{"x":1,"id":9007199254740993},"limit":0}\n{"dataset":"/data/b","note":""}\n',
  )

  const invalid = '{"dataset":\n"/data/a"}'
  await page.getByLabel('runner 1 输入').fill(invalid)
  await page.getByTestId('input-mode-1').getByRole('button', { name: '结构化' }).click()
  await expect(page.getByText('暂时无法切换为结构化')).toBeVisible()
  await expect(page.getByTestId('jsonl-editor-1')).toBeVisible()
  await expect(page.getByLabel('runner 1 输入')).toHaveValue(invalid)
})

test('原始 JSONL 软换行：无横向溢出，行号/错误仍按逻辑行且高度随视觉内容增长', async ({ page }) => {
  await openSubmit(page)
  await switchRaw(page)
  const editor = page.getByTestId('jsonl-editor-1')
  const initialHeight = (await editor.boundingBox())?.height ?? 0
  const source = `{"dataset":"/data/${'x'.repeat(260)}"}\n{"dataset":`
  await page.getByLabel('runner 1 输入').fill(source)
  await expect(editor).toHaveAttribute('data-jsonl-error', '2')
  await expect.poll(async () => (await editor.boundingBox())?.height ?? 0).toBeGreaterThan(initialHeight)

  const content = editor.locator('.cm-content')
  await expect(content).toHaveClass(/cm-lineWrapping/)
  expect(['pre-wrap', 'break-spaces']).toContain(await content.evaluate((el) => getComputedStyle(el).whiteSpace))
  expect(await editor.locator('.cm-scroller').evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true)
  // CodeMirror 额外保留一个 visibility:hidden 的宽度 spacer，不是可见行号。
  const numbers = editor.locator('.cm-lineNumbers .cm-gutterElement:visible')
  await expect(numbers).toHaveCount(2)
  await expect(numbers.nth(0)).toHaveText('1')
  await expect(numbers.nth(1)).toHaveText('2')
  await expect(editor.locator('.cm-jsonl-error-dot')).toBeVisible()

  const heights = {
    line: (await editor.locator('.cm-line').first().boundingBox())?.height ?? 0,
    gutter: (await numbers.first().boundingBox())?.height ?? 0,
  }
  expect(Math.abs(heights.line - heights.gutter)).toBeLessThanOrEqual(1)
  await expect(page.getByLabel('runner 1 输入')).toHaveValue(source)
})

test('窄屏结构化表单可换行布局，记录与模式操作不产生页面横向溢出', async ({ page }) => {
  await openSubmit(page)
  await page.setViewportSize({ width: 600, height: 900 })
  await page.getByTestId('input-mode-1').getByRole('button', { name: '结构化' }).click()
  const form = page.getByTestId('runner-structured-input-1')
  await expect(form).toBeVisible()
  await form.getByTestId('runner-structured-input-1-field-dataset').fill('/data/mobile')
  await form.getByTestId('runner-structured-input-1-add-field').selectOption('limit')
  await form.getByTestId('runner-structured-input-1-field-limit').fill('2')
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  await switchRaw(page)
  await expect(page.getByLabel('runner 1 输入')).toHaveValue('{"dataset":"/data/mobile","limit":2}')
})

test('展开编辑器默认原始 JSONL，可输入后切回一条记录一行的结构化表格', async ({ page }) => {
  await openSubmit(page)
  await page.getByTestId('input-expand-1').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  // 展开与内嵌视图同一种模式：默认原始 JSONL，原文工具直接可用。
  await expect(page.getByTestId('expanded-jsonl-editor-1')).toBeVisible()
  await expect(page.getByTestId('expanded-input-validate-1')).toBeVisible()
  await expect(page.getByTestId('expanded-input-format-1')).toBeVisible()
  await expect(page.getByTestId('expanded-input-1-fill-example')).toBeVisible()

  const rawText = '{"dataset":"/data/a","limit":2}\n{"dataset":"/data/b"}'
  await page.getByLabel('展开 runner 1 输入').fill(rawText)
  await expect(page.getByTestId('expanded-jsonl-editor-1')).toBeVisible()

  await page.getByTestId('expanded-input-mode-1').getByRole('button', { name: '结构化' }).click()
  const table = page.getByTestId('expanded-runner-structured-input-1')
  await expect(table.locator('tbody tr')).toHaveCount(2)
  await table.getByTestId('expanded-runner-structured-input-1-row-1-field-dataset').fill('/changed')
  await page.getByRole('button', { name: '收起 runner 1 编辑器' }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByTestId('input-expand-1')).toBeFocused()
  await expect(page.getByTestId('runner-structured-input-1-value')).toHaveValue(
    '{"dataset":"/changed","limit":2}\n{"dataset":"/data/b"}',
  )
})

test('展开表格列宽受控且可横向滚动；添加可选列并逐行编辑后同步原文', async ({ page }) => {
  await openRichSchemaSubmit(page)
  await page.setViewportSize({ width: 1100, height: 900 })
  await page.getByTestId('input-expand-1').click()
  const form = page.getByTestId('expanded-runner-structured-input-1')
  await expect(form).toBeVisible()
  const scroller = form.getByTestId('expanded-runner-structured-input-1-table-scroll')
  await expect.poll(() => scroller.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true)
  await expect(form.locator('tbody tr')).toHaveCount(1)

  await form.getByTestId('expanded-runner-structured-input-1-table-add-field').selectOption('note')
  await form.getByTestId('expanded-runner-structured-input-1-row-1-field-note').fill('first')
  await form.getByTestId('expanded-runner-structured-input-1-add-record').click()
  await expect(form.locator('tbody tr')).toHaveCount(2)
  await form.getByTestId('expanded-runner-structured-input-1-row-2-field-note').fill('second')

  const captureDir = join(process.cwd(), '.data', 'ux-overhaul')
  mkdirSync(captureDir, { recursive: true })
  await scroller.evaluate((el) => { el.scrollLeft = 0 })
  await page.getByRole('dialog').screenshot({ path: join(captureDir, 'runner-input-expanded.png') })

  await scroller.evaluate((el) => { el.scrollLeft = el.scrollWidth })
  expect(await scroller.evaluate((el) => el.scrollLeft)).toBeGreaterThan(0)
  await page.getByRole('button', { name: '关闭' }).click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(page.getByTestId('runner-structured-input-1-value')).toHaveValue('{"note":"first"}\n{"note":"second"}')
})
