import { expect, test } from '@playwright/test'

/**
 * 日志「展开」= 固定视口弹窗（#203）。
 *
 * 回归的是用户报的问题：原来展开只取消内嵌高度上限（`min-h-[70vh]`），宽度不变、
 * 整页被日志撑长。现在展开换成和产物文件同款的 `Dialog size="xl"`：
 *  - 弹窗高度受视口约束，整页高度不随日志增长；
 *  - 日志在窗内独立滚动，跟随最新 / 上滚暂停在窗内仍生效；
 *  - Esc / × 关闭后回到原内嵌面板。
 */

test.describe.configure({ mode: 'serial' })

const LIVE_RUN = 't-20261105-0007'

async function asOperator(page: import('@playwright/test').Page, taskId: string): Promise<void> {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto(`/tasks/${taskId}`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })
}

test('① Runner 日志展开：弹窗受视口约束、窗内可滚动，Esc 关闭回到内嵌面板', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  await page.getByRole('tab', { name: '日志', exact: true }).click()

  const inline = page.getByTestId('runner-log-scroller')
  await expect(inline).toBeVisible({ timeout: 20_000 })
  const inlineBox = await inline.boundingBox()
  expect(inlineBox).not.toBeNull()
  const pageHeightBefore = await page.evaluate(() => document.documentElement.scrollHeight)

  await page.getByTestId('runner-log-expand').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()

  const viewport = page.viewportSize()
  expect(viewport).not.toBeNull()
  const box = await dialog.boundingBox()
  expect(box).not.toBeNull()

  // 大窗：高度贴着视口（100vh - 3rem 上限），宽度明显大于内嵌那一列
  expect(box!.height).toBeLessThanOrEqual(viewport!.height - 40)
  expect(box!.height).toBeGreaterThan(viewport!.height * 0.8)
  expect(box!.width).toBeGreaterThan(inlineBox!.width + 100)

  // 整页高度不因日志展开而增长（弹窗 fixed，背景锁滚动）
  const pageHeightAfter = await page.evaluate(() => document.documentElement.scrollHeight)
  expect(pageHeightAfter).toBeLessThanOrEqual(pageHeightBefore + 1)

  // 日志在弹窗内部滚动，而不是把弹窗撑高；打开即贴底
  const scroller = dialog.getByTestId('runner-log-scroller')
  await expect(scroller).toBeVisible()
  await expect
    .poll(() => scroller.evaluate((element) => element.scrollHeight - element.clientHeight))
    .toBeGreaterThan(0)
  await expect
    .poll(() => scroller.evaluate((element) => element.scrollHeight - element.scrollTop - element.clientHeight))
    .toBeLessThan(30)
  const scrollerBox = await scroller.boundingBox()
  expect(scrollerBox!.height).toBeLessThan(box!.height)

  // 跟随最新在窗内仍生效：上滚 → 暂停；再点回到底部 → 恢复
  await scroller.evaluate((element) => {
    element.scrollTop = 0
  })
  const paused = dialog.getByTestId('runner-log-follow-paused')
  await expect(paused).toBeVisible()
  await paused.click()
  await expect(paused).toBeHidden()

  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page.getByTestId('runner-log-scroller')).toBeVisible()
  await expect(page.getByTestId('runner-log-expand')).toBeVisible()
  // 焦点还给触发按钮，键盘用户不会掉到 body
  await expect(page.getByTestId('runner-log-expand')).toBeFocused()
})

test('② 服务 Pod 日志展开：Pod / 容器页签与下载留在窗内，× 关闭回内嵌面板', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  await page.getByTestId('runner-nav-1').click()
  await page.getByRole('tab', { name: '日志', exact: true }).click()
  await page.getByTestId('deploy-log-source').getByRole('button', { name: '服务 Pod 日志' }).click()
  await expect(page.getByTestId('deploy-log-scroller')).toBeVisible({ timeout: 20_000 })

  await page.getByTestId('deploy-log-expand').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()

  // 窗内保留操作：Pod 页签（多 Pod 不合并）与「下载 .log」
  await expect(dialog.getByTestId('deploy-log-pod-tab').first()).toBeVisible()
  await expect(dialog.getByTestId('download-deploy-log')).toBeVisible()

  const scroller = dialog.getByTestId('deploy-log-scroller')
  const scrollerBox = await scroller.boundingBox()
  expect(scrollerBox).not.toBeNull()

  const viewport = page.viewportSize()
  const box = await dialog.boundingBox()
  expect(box!.height).toBeLessThanOrEqual(viewport!.height - 40)
  // 终端本体被限制在弹窗内（不再无限拉高），剩余空间交给窗内滚动
  expect(scrollerBox!.height).toBeLessThan(box!.height)

  await dialog.getByRole('button', { name: '关闭' }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByTestId('deploy-log-scroller')).toBeVisible()
  await expect(page.getByTestId('deploy-log-expand')).toBeVisible()
  await expect(page.getByTestId('deploy-log-expand')).toBeFocused()
})
