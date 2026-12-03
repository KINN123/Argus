import { expect, test } from '@playwright/test'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'

const OUT_DIR = join(process.cwd(), '.data', 'layout')
test.describe.configure({ mode: 'serial' })

test('终态 Task：统一工作区包含结论、Runner、结果、文件与事件', async ({ page }) => {
  mkdirSync(OUT_DIR, { recursive: true })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'admin'))
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/tasks/t-20261105-0003')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('task-result-verdict')).toContainText('失败')
  await expect(page.getByTestId('runner-nav-3')).toHaveAttribute('aria-current', 'true')
  await expect(page.getByTestId('runner-log-scroller')).toBeVisible()
  await expect(page.getByTestId('task-events-panel')).toContainText('执行事件')
  await expect(page.getByRole('tab', { name: '执行细节' })).toHaveCount(0)

  await page.getByRole('tab', { name: '结果', exact: true }).click()
  await expect(page.getByText('没有结果文件', { exact: true })).toBeVisible()
  await page.getByRole('tab', { name: /文件/ }).click()
  await expect(page.getByTestId('runner-files')).toContainText('stdout.log')
  await page.screenshot({ path: join(OUT_DIR, '08-run-result-1440.png'), fullPage: true })
})

test('运行中 Task：活动 Runner 日志与事件在同一工作区', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'admin'))
  await page.goto('/tasks/t-20261105-0005')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('task-result-verdict')).toBeVisible()
  await expect(page.getByRole('tab', { name: '日志', exact: true })).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByTestId('task-events-panel')).toBeVisible()
})

test('Runner 导航随真实执行记录渲染，单节点也可读', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'admin'))
  await page.goto('/tasks/t-20261105-0002')
  const nodes = page.locator('[data-chain-node]')
  await expect(nodes.first()).toBeVisible({ timeout: 20_000 })
  expect(await nodes.count()).toBeGreaterThan(1)

  await page.evaluate(async () => {
    const mock = (await import('/src/api/mock.ts')) as { mockApi: { getTask: (id: string) => Promise<Record<string, unknown>> } }
    const original = mock.mockApi.getTask.bind(mock.mockApi)
    mock.mockApi.getTask = async (id: string) => {
      const task = await original(id)
      if (id !== 't-20261105-0002') return task
      const runners = (task.runners as unknown[]) ?? []
      return { ...task, runners: runners.slice(0, 1), runner_counts: { total: 1, succeeded: 1 } }
    }
  })
  await page.getByRole('link', { name: '概览' }).first().click()
  await page.locator('tbody a[href="/tasks/t-20261105-0002"]').first().click()
  await expect(page.locator('[data-chain-node]')).toHaveCount(1)
  await expect(page.getByTestId('runner-workspace-panel')).toBeVisible()
})
