import { expect, test } from '@playwright/test'

/**
 * #210：CSV 预览曾用 `break-all` 折数字，并用 `h-full` 让表格在弹窗里长到 2300px，
 * 横向滚动条被裁到视口外——`cc` 列被压成 46px、7.7631 折成 4 行，右侧列看起来"没渲染"。
 *
 * 这里用 29 列 + 30 行的确定性 fixture 回归：
 *  - 数字列单行（行高 < 45px，修复前 71px）；
 *  - 弹窗内表格宽高都受限，横向 / 纵向滚动可达；
 *  - 表格下方有列数 / 行数 / 横向滚动提示。
 */

const HEADERS = [
  'group', 'point', 'phase', 'model_name', 'current_time', 'input_len', 'output_len', 'total_req',
  'max_cc', 'cc', 'rr', 'repeat_rate', 'TTFT avg', 'TTFT P90', 'TPOT avg', 'TPOT SLO_P90', 'E2E_time',
  'output_throughput', 'single_output_throughput', 'E2E_throughput', 'single_E2E_throughput', 'qps', 'qpm',
  'input_token_throughput', 'prefill_token_throughput', 'E2EL avg', 'E2EL P90', 'hit_rate_hbm', 'hit_rate_external',
]

test('CSV 预览：数字列不折行、多列可横向滚动并有列数提示', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0006')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  await page.evaluate(async (headers) => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: { downloadFile: (taskId: string, path: string) => Promise<Blob> }
    }
    const rows = Array.from({ length: 30 }, (_, row) =>
      headers.map((header) => {
        if (header === 'current_time') return '2026-11-30 15:58:03'
        if (header === 'cc') return (7.7631 + row / 10).toFixed(4)
        return String(8 * (row % 4) + 1)
      }),
    )
    const csv = [headers.join(','), ...rows.map((row) => row.join(','))].join('\n')
    const original = mod.mockApi.downloadFile.bind(mod.mockApi)
    mod.mockApi.downloadFile = async (taskId, path) =>
      path.endsWith('.csv') ? new Blob([csv], { type: 'text/csv' }) : original(taskId, path)
  }, HEADERS)

  await page.getByRole('tab', { name: /文件/ }).click()
  await page.getByLabel('搜索当前 Runner 文件').fill('result.csv')
  await page.getByTestId('artifact-view').first().click()
  await expect(page.getByTestId('artifact-csv-table')).toBeVisible({ timeout: 20_000 })

  const metrics = await page.evaluate(() => {
    const root = document.querySelector('[data-testid="artifact-csv-table"]') as HTMLElement
    const wrap = root.querySelector('div') as HTMLElement
    const heads = [...root.querySelectorAll('th')]
    const ccIndex = heads.findIndex((head) => head.textContent === 'cc')
    const ccCell = root.querySelector(`tbody tr td:nth-child(${ccIndex + 1})`) as HTMLElement | null
    return {
      columns: heads.length - 1,
      ccCellHeight: ccCell?.getBoundingClientRect().height ?? -1,
      wrapClientW: wrap.clientWidth,
      wrapScrollW: wrap.scrollWidth,
      wrapClientH: wrap.clientHeight,
      wrapScrollH: wrap.scrollHeight,
      summary: document.querySelector('[data-testid="artifact-csv-summary"]')?.textContent ?? '',
    }
  })

  expect(metrics.columns).toBe(29)
  // break-all 修复前 cc 列只有 ~14px 内容宽，7.7631 折 4 行 → 行高 71px
  expect(metrics.ccCellHeight).toBeLessThan(45)
  // 弹窗内高度受限：表格自身纵向滚动；宽度溢出时横向滚动可达
  expect(metrics.wrapScrollH).toBeGreaterThan(metrics.wrapClientH)
  expect(metrics.wrapScrollW).toBeGreaterThan(metrics.wrapClientW)
  expect(metrics.summary).toContain('29 列')
  expect(metrics.summary).toContain('横向滚动')
})

test('结果视图 CSV：数字列同样不折行，有列数与横向滚动提示', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0006')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  await page.evaluate(async (headers) => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: { downloadFile: (taskId: string, path: string) => Promise<Blob> }
    }
    const rows = Array.from({ length: 30 }, (_, row) =>
      headers.map((header) => {
        if (header === 'current_time') return '2026-11-30 15:58:03'
        if (header === 'cc') return (7.7631 + row / 10).toFixed(4)
        return String(8 * (row % 4) + 1)
      }),
    )
    const csv = [headers.join(','), ...rows.map((row) => row.join(','))].join('\n')
    const original = mod.mockApi.downloadFile.bind(mod.mockApi)
    mod.mockApi.downloadFile = async (taskId, path) =>
      path.endsWith('.csv') ? new Blob([csv], { type: 'text/csv' }) : original(taskId, path)
  }, HEADERS)

  await page.getByTestId('result-format').getByRole('button', { name: 'CSV' }).click()
  await expect(page.getByTestId('result-csv-summary')).toBeVisible({ timeout: 20_000 })

  const metrics = await page.evaluate(() => {
    const summary = document.querySelector('[data-testid="result-csv-summary"]') as HTMLElement
    const table = summary.parentElement?.querySelector('table') as HTMLTableElement
    const wrap = table.parentElement as HTMLElement
    const heads = [...table.querySelectorAll('th')]
    const ccIndex = heads.findIndex((head) => head.textContent === 'cc')
    const ccCell = table.querySelector(`tbody tr td:nth-child(${ccIndex + 1})`) as HTMLElement | null
    return {
      columns: heads.length - 1,
      ccCellHeight: ccCell?.getBoundingClientRect().height ?? -1,
      wrapClientW: wrap.clientWidth,
      wrapScrollW: wrap.scrollWidth,
      summary: summary.textContent ?? '',
    }
  })

  expect(metrics.columns).toBe(29)
  expect(metrics.ccCellHeight).toBeLessThan(45)
  expect(metrics.wrapScrollW).toBeGreaterThan(metrics.wrapClientW)
  expect(metrics.summary).toContain('29 列')
  expect(metrics.summary).toContain('横向滚动')
})

