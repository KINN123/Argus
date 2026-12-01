import { expect, test } from '@playwright/test'

/**
 * runner 未就绪时的日志区（#178，用户 2026-12-01）：
 * Pod 还没起来 / 还没写日志，不是错误，是「等」。此前渲染成红色 ErrorState「没有日志」；
 * 现在是黄色等待态，并把 Pod 的定位信息（名字 / 命名空间 / 卡在哪 / 事件）一并给出。
 */

const RUNNING_WITH_QUEUED = 't-20261105-0004' // perf-sweep 是 queued（slot_waiting）

test.beforeEach(async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
})

test('① #178 queued runner：日志区是黄色等待态，不是红色错误', async ({ page }) => {
  await page.goto(`/tasks/${RUNNING_WITH_QUEUED}?tab=detail&node=runner%3A3`)
  const pending = page.getByTestId('runner-log-pending')
  await expect(pending).toBeVisible({ timeout: 20_000 })
  // 不是 ErrorState（它有 role=alert + 「重试」按钮）
  await expect(pending).toHaveAttribute('role', 'status')
  await expect(pending.getByRole('button', { name: /重试/ })).toHaveCount(0)
  // 标题说的是「在等什么」而不是「出错」；正文说明会自动刷新
  await expect(pending).toContainText('Pod Pending')
  await expect(pending).toContainText('面板会自动刷新')
  await expect(pending).not.toContainText('失败')
  await expect(pending).not.toContainText('NOT_FOUND')
})

test('② #178 等待态带 Pod 定位信息与阻塞原因', async ({ page }) => {
  await page.goto(`/tasks/${RUNNING_WITH_QUEUED}?tab=detail&node=runner%3A3`)
  const pending = page.getByTestId('runner-log-pending')
  await expect(pending).toBeVisible({ timeout: 20_000 })
  await expect(pending).toContainText('Pending')
  // 阻塞原因被翻译成人话 + 保留原始 reason
  await expect(pending).toContainText('调度不上')
  await expect(pending).toContainText('Unschedulable')
  // Pod 定位信息：名字 / 命名空间 / 等了多久 / 容器在干什么（dl 的 dt/dd 分开渲染，按词断言）
  await expect(pending).toContainText('argus-t-20261105-0004-1-3-mock')
  await expect(pending).toContainText('命名空间')
  await expect(pending).toContainText('argus')
  await expect(pending).toContainText('已等待')
  await expect(pending).toContainText('ContainerCreating')
  // 最近事件（Warning 优先）
  const events = page.getByTestId('runner-log-pending-events')
  await expect(events).toBeVisible()
  await expect(events).toContainText('FailedScheduling')
})

test('③ #178 已就绪的 runner 不显示等待态，日志照常', async ({ page }) => {
  // seq 2 是 running（有日志）
  await page.goto(`/tasks/${RUNNING_WITH_QUEUED}?tab=detail&node=runner%3A2`)
  await expect(page.getByRole('log').first()).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('runner-log-pending')).toHaveCount(0)
})
