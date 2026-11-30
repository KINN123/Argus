import { expect, test } from '@playwright/test'

/** 文件查看始终留在 Task 上下文：URL 可分享，关闭回到同一 Task。 */
test.describe.configure({ mode: 'serial' })

test.beforeEach(async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
})

test('直接打开文件 URL：Task 详情背景 + 大弹窗，Esc 返回 Task', async ({ page }) => {
  const path = 'attempts/1/runners/1/logs/genet-qwen3-32b-router-0.log'
  await page.goto(`/tasks/t-20261105-0006/file?path=${encodeURIComponent(path)}&attempt=1&seq=1`)

  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  await expect(dialog).toContainText(path)
  await expect(dialog).toContainText('attempt #1')
  await expect(dialog).toContainText('seq 1')
  await expect(page.getByTestId('task-result-verdict')).toBeAttached()
  const box = await dialog.boundingBox()
  expect(box?.width).toBeGreaterThan(1000)

  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL(/\/tasks\/t-20261105-0006$/)
})

test('失败日志主动作打开弹窗；关闭按钮回到原 Task', async ({ page }) => {
  await page.goto('/tasks/t-20261105-0003')
  await page.getByTestId('result-primary-action').click()

  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  await expect(page).toHaveURL(/\/file\?path=attempts%2F1%2Frunners%2F3%2Flogs%2Fstdout\.log/)
  await expect(dialog).toContainText('stdout.log')

  await page.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL(/\/tasks\/t-20261105-0003$/)
  await expect(page.getByTestId('result-primary-action')).toBeVisible()
})

/**
 * 回归（2026-11-30 用户报障「失败 Task 的 runner 日志只能看一屏、无法滑动」）：
 * 弹窗里的日志区必须吃满可用高度，且超长时由**它自己**滚动——
 * 之前 `stretch` 只给滚动区加了 `flex-1`，父链不是 flex，滚动区高度等于内容高度，
 * 被弹窗 `overflow-hidden` 裁掉，既看不全也滚不动。
 */
test('日志弹窗：日志区吃满高度，长日志可滚动', async ({ page }) => {
  await page.goto('/tasks/t-20261105-0003/file?path=attempts%2F1%2Frunners%2F3%2Flogs%2Fstdout.log&attempt=1&seq=3')

  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  const scroller = page.getByTestId('artifact-preview-scroller')
  await expect(scroller).toBeVisible()

  // ① 吃满：日志区高度应接近弹窗高度的一半以上（stretch 契约），而不是几条日志的内容高度
  const dialogBox = await dialog.boundingBox()
  const shortBox = await scroller.boundingBox()
  expect(shortBox?.height ?? 0).toBeGreaterThan((dialogBox?.height ?? 0) * 0.5)

  // ② 长日志由日志区自己滚动（注入 200 行模拟真实失败日志）
  await scroller.evaluate((el) => {
    for (let i = 0; i < 200; i += 1) {
      const line = document.createElement('div')
      line.textContent = `[synthetic] line ${i}`
      el.appendChild(line)
    }
  })
  const metrics = await scroller.evaluate((el) => {
    el.scrollTop = el.scrollHeight
    return { after: el.scrollTop, scrollHeight: el.scrollHeight, clientHeight: el.clientHeight }
  })
  expect(metrics.scrollHeight).toBeGreaterThan(metrics.clientHeight)
  // 能滚到底：滚动区自己是滚动容器，而不是把高度撑给外层再被裁掉
  expect(metrics.after).toBeGreaterThanOrEqual(metrics.scrollHeight - metrics.clientHeight - 1)
})

test('缺少 path：在 Task 上显示可恢复错误，不进入孤立页面', async ({ page }) => {
  await page.goto('/tasks/t-20261105-0006/file')
  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  await expect(dialog).toContainText('缺少 path')
  await dialog.getByRole('button', { name: '返回 Task 详情' }).click()
  await expect(page).toHaveURL(/\/tasks\/t-20261105-0006$/)
})
