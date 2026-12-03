import { expect, test } from '@playwright/test'

/** 统一 Task 结果工作区：三格式结果、当前 Runner 文件、部署 Pod 日志与 TQDM。 */
test.describe.configure({ mode: 'serial' })

async function openTask(page: import('@playwright/test').Page, id: string) {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto(`/tasks/${id}`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })
}

test('旧报告链接回详情；成功 Task 默认打开有结果的 test Runner', async ({ page }) => {
  await openTask(page, 't-20261105-0006')
  await expect(page.getByTestId('runner-nav-3')).toHaveAttribute('aria-current', 'true')
  await expect(page.getByTestId('task-result-render')).toBeVisible()
  await expect(page.getByTestId('result-html-frame')).toBeVisible()
  await expect(page.getByRole('tab', { name: '执行细节' })).toHaveCount(0)
  await expect(page.getByText(/Attempt #/)).toHaveCount(0)

  await page.goto('/tasks/t-20261105-0006/report')
  await expect(page).toHaveURL(/\/tasks\/t-20261105-0006$/)
  await expect(page.getByTestId('task-result-panel')).toBeVisible()
})

test('HTML / CSV / JSON 三种 result 同处切换；JSON 指标可搜索', async ({ page }) => {
  await openTask(page, 't-20261105-0006')
  const formats = page.getByTestId('result-format')
  await expect(formats.getByRole('button', { name: 'HTML' })).toHaveAttribute('aria-pressed', 'true')
  await formats.getByRole('button', { name: 'CSV' }).click()
  await expect(page.getByText('gsm8k', { exact: true }).first()).toBeVisible()
  await expect(page.getByText('通用 CSV 预览最多渲染前 100 行；完整数据请下载。')).toBeVisible()

  await formats.getByRole('button', { name: 'JSON' }).click()
  await expect(page.getByTestId('metrics-table')).toBeVisible()
  await page.getByLabel('搜索指标').fill('mmlu')
  await expect(page.getByTestId('metrics-table')).toContainText('mmlu')
  await expect(page.getByTestId('metrics-table')).not.toContainText('latency')
})

test('文件只属于当前 Runner：路径简洁、可搜索下载，没有全部文件切换', async ({ page }) => {
  await openTask(page, 't-20261105-0006')
  await page.getByRole('tab', { name: /文件/ }).click()
  const files = page.getByTestId('runner-files')
  await expect(files).toBeVisible()
  await expect(files).not.toContainText('全部文件')
  await expect(files).toContainText('logs/stdout.log')
  await expect(files).not.toContainText('attempts/1/runners/3/')
  await page.getByLabel('搜索当前 Runner 文件').fill('result.csv')
  await expect(page.locator('tbody tr')).toHaveCount(1)
  const [download] = await Promise.all([page.waitForEvent('download'), page.getByTestId('artifact-download').click()])
  expect(download.suggestedFilename()).toBe('result.csv')
})

test('失败 Task 默认定位失败 Runner 日志；deploy 可看服务 Pod 日志', async ({ page }) => {
  await openTask(page, 't-20261105-0003')
  await expect(page.getByTestId('runner-nav-3')).toHaveAttribute('aria-current', 'true')
  await expect(page.getByTestId('runner-log-scroller')).toBeVisible()

  await page.getByTestId('runner-nav-1').click()
  await page.getByRole('tab', { name: '日志', exact: true }).click()
  const source = page.getByTestId('deploy-log-source')
  await expect(source).toBeVisible()
  await source.getByRole('button', { name: '服务 Pod 日志' }).click()
  await expect(page.getByTestId('deploy-log-pod-tab').first()).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('deploy-log-scroller')).toBeVisible()
})

test('TQDM 的 CR 刷新只保留最终进度，ANSI 不进入 DOM；宽行使用横向滚动', async ({ page }) => {
  await openTask(page, 't-20261105-0007')
  const progress = page.locator('[data-log-progress="tqdm"]')
  await expect(progress).toHaveCount(1)
  await expect(progress).toContainText('100%')
  await expect(progress).not.toContainText('12%')
  await expect(progress).not.toContainText('\u001b')
  await expect(progress).toHaveCSS('white-space', 'pre')

  const normalized = await page.evaluate(async () => {
    const mod = await import('/src/lib/log-text.ts')
    return mod.splitLogLines('1%|A|\r50%|B|\r100%|C|\r\nnext')
  })
  expect(normalized).toEqual(['100%|C|', 'next'])
})
