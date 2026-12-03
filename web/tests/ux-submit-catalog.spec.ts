import { expect, test } from '@playwright/test'

/**
 * #208：Runner 目录还没到时点「提交 Task」会被误判成外接模式
 * （`deployRunnerName === null` → 走 service 三元组 → `task.service.url 必填`），
 * 全量回归 `ux-timeout ②` 因此在 CI 偶发红（同一页面第二次直接提交，没等目录）。
 *
 * 现在提交按钮在目录初始化前禁用，目录到达后才放行。
 */

test('Runner 目录加载完成前禁用提交，不会误判为外接模式', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/')
  await expect(page.getByRole('link', { name: '提交 Task' }).first()).toBeVisible({ timeout: 20_000 })

  // 让目录晚到 1.5s，模拟 CI 上「页面已可点、目录还在飞」的窗口
  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: { listRunners: () => Promise<unknown> }
    }
    const original = mod.mockApi.listRunners.bind(mod.mockApi)
    mod.mockApi.listRunners = async () => {
      await new Promise((resolve) => setTimeout(resolve, 1500))
      return original()
    }
  })

  await page.getByRole('link', { name: '提交 Task' }).first().click()
  const submit = page.getByTestId('submit-task')
  await expect(submit).toBeDisabled()
  await expect(page.getByText('Runner 目录加载中…', { exact: true })).toBeVisible()

  await expect(submit).toBeEnabled({ timeout: 10_000 })
  await submit.click()
  await expect(page).toHaveURL(/\/tasks\/t-\d+/, { timeout: 20_000 })
})
