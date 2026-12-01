import { expect, test, type Page } from '@playwright/test'

/**
 * RUNNER_TIMEOUT 的「谁设的时限」要能一眼看清（#160，用户反馈：给了 600s 被杀，
 * 以为是平台限制；不设限跑 1800s 又是别的超时）。
 *  ① 结果视图：explain 写明到点的时限（10m）与平台上界（24h），不编数字；
 *  ② 提交页：高级配置里有「runner 超时」输入，填了进提交体并在详情页冻结为执行记录的时限；
 *     留空 = 平台默认（mock 里 14400）。
 */

const TIMEOUT_TASK = 't-20261105-0009'

/** 提交后 mock 要 ~1.2s 才建 attempt/runners；**不能 goto**（mock 是内存态，刷新即丢），
 *  在同一页面里切到「执行细节」、等管道出 3 个节点、点第 3 个（测试 runner）。 */
async function openSubmittedTestRunner(page: Page): Promise<ReturnType<Page['getByTestId']>> {
  await expect(page).toHaveURL(/\/tasks\/t-\d+/, { timeout: 20_000 })
  await page.getByRole('tab', { name: '执行细节' }).click()
  const chain = page.locator('ol[aria-label="runner 管道时间线"]')
  await expect(chain.locator('[data-chain-node]')).toHaveCount(4, { timeout: 20_000 })
  // 管道：deploy(1) → precheck(2) → 测试 runner(3) → clean(4)；注入行用平台上限，只有用户 runner 用提交值
  await chain.locator('[data-chain-node]').nth(2).locator('button').first().click()
  const detail = page.getByTestId('runner-detail')
  await expect(detail).toBeVisible({ timeout: 20_000 })
  await detail.locator('summary', { hasText: '更多信息' }).click()
  return detail
}

test('① #160 结果视图：超时失败写明到点的时限与平台上界', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto(`/tasks/${TIMEOUT_TASK}`)

  const verdict = page.getByTestId('task-result-verdict')
  await expect(verdict).toBeVisible({ timeout: 20_000 })
  await expect(verdict).toContainText('失败')
  // 到点的时限是用户提交的 600s（10m），平台上界 24h，来源 watchdog——三个事实都要在
  await expect(verdict).toContainText('10m')
  await expect(verdict).toContainText('24h')
  await expect(verdict).toContainText('平台 watchdog')
  await expect(verdict).toContainText('timeout_seconds 或平台默认')
})

test('② #160 提交页：runner 超时输入进提交体并在详情页冻结；留空 = 平台默认', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/submit')

  const section = page.getByTestId('advanced-section')
  await expect(section).toBeVisible({ timeout: 20_000 })
  await section.locator('summary').click()

  const field = page.getByTestId('timeout-field')
  await expect(field).toBeVisible()
  await expect(field).toContainText('留空用平台默认')
  const input = field.getByRole('spinbutton', { name: 'runner 超时（秒）' })
  await expect(input).toHaveAttribute('placeholder', '留空 = 平台默认 4h')
  await input.fill('600')
  // 人读换算进 hint
  await expect(field).toContainText('10m')

  // 服务来源默认 Genet + 一行默认测试 runner：直接提交 → 详情页看冻结的时限
  // 管道：deploy(1) → precheck(2) → 测试 runner(3)；注入行用平台上限，只有用户 runner 用提交值
  await page.getByTestId('submit-task').click()
  const detail = await openSubmittedTestRunner(page)
  await expect(detail).toContainText('10m')

  // 回到提交页，留空提交 → 平台默认 4h
  await page.goto('/submit')
  await expect(page.getByTestId('submit-task')).toBeVisible({ timeout: 20_000 })
  await page.getByTestId('submit-task').click()
  const detail2 = await openSubmittedTestRunner(page)
  await expect(detail2).toContainText('4h')
})
