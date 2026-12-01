import { expect, test } from '@playwright/test'

/**
 * 手动跳过单个 runner（D-84，用户 2026-12-01：运行中的也能跳）。
 *  ① 按钮只在非终态 + 非 clean 上出现；二次确认后 runner → skipped，后面的照常推进
 *  ② 已终态 / clean 没有按钮；viewer 置灰
 */

const RUNNING = 't-20261105-0004' // precheck(succeeded) → smoke-acc(running) → perf-sweep(queued)

test.beforeEach(async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
})

test('① #177 跳过 queued runner：二次确认 → skipped，下一条推进', async ({ page }) => {
  await page.goto(`/tasks/${RUNNING}?tab=detail&node=runner%3A3`) // perf-sweep(queued)
  const detail = page.getByTestId('runner-detail')
  await expect(detail).toBeVisible({ timeout: 20_000 })

  const skipBtn = detail.getByTestId('skip-runner')
  await expect(skipBtn).toBeVisible()
  await expect(skipBtn).toBeEnabled()
  await skipBtn.click()

  const dialog = page.getByRole('dialog').filter({ hasText: '跳过 #3' })
  await expect(dialog).toBeVisible()
  await expect(dialog).toContainText('跳过 #3')
  await expect(dialog).toContainText('后面的 runner 照常执行')
  await dialog.getByRole('button', { name: '确认跳过' }).click()

  await expect(dialog).toHaveCount(0)
  // 节点变 skipped（管道时间线里该节点状态）
  const chain = page.locator('ol[aria-label="runner 管道时间线"]')
  await expect(chain.locator('[data-chain-node]').nth(2)).toContainText('手动跳过', { timeout: 10_000 })
  // 已终态 → 按钮消失
  await expect(detail.getByTestId('skip-runner')).toHaveCount(0)
})

test('② #177 已成功的 runner 没有「跳过」', async ({ page }) => {
  await page.goto(`/tasks/${RUNNING}?tab=detail&node=runner%3A1`) // precheck(succeeded)
  const detail = page.getByTestId('runner-detail')
  await expect(detail).toBeVisible({ timeout: 20_000 })
  await expect(detail.getByTestId('skip-runner')).toHaveCount(0)
})

test('③ #177 viewer：按钮置灰并说明原因', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'viewer'))
  await page.goto(`/tasks/${RUNNING}?tab=detail&node=runner%3A3`)
  const detail = page.getByTestId('runner-detail')
  const skipBtn = detail.getByTestId('skip-runner')
  await expect(skipBtn).toBeVisible({ timeout: 20_000 })
  await expect(skipBtn).toBeDisabled()
  await expect(skipBtn).toHaveAttribute('title', /只读|viewer|权限|角色/)
})
