import { expect, test } from '@playwright/test'

/**
 * 运行中 Task 的日志面板回归（P0：日志不刷新）：
 *  ① 运行中 Attempt 日志自动轮询，6 秒内 DOM 行数增加，并显示「最后更新 / 已追加」；
 *  ② 用户手动上滚 → 自动暂停跟随（出现「已暂停跟随 · 回到底部」），新内容不再抢滚动位置；
 *  ③ 结果视图有「打包下载 .zip」，点击真的触发下载，同时保留按文件下载；
 *  ④ 运行中 Deploy 日志面板也按游标追加；
 *  ⑤ 终态 Task 停止轮询并标注「Run 已结束，日志不再更新」。
 *
 * mock 里 `t-20261105-0007` 是一个不结束的演示 Task（runner 标记 sticky）：
 * Attempt / Deploy 日志在带 offset 的轮询请求里会长出新行，接近真实服务端的行为。
 */

test.describe.configure({ mode: 'serial' })

const LIVE_RUN = 't-20261105-0007'

/** 打开运行中 Task 的执行视图，点开第二个 runner（stream-watch，正在跑） */
async function openStreamingAttempt(page: import('@playwright/test').Page): Promise<void> {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto(`/tasks/${LIVE_RUN}`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('runner-nav-2')).toHaveAttribute('aria-current', 'true')
  await expect(page.getByRole('log').first()).toBeVisible({ timeout: 20_000 })
}

test('① 运行中 Task：日志面板自动轮询，6 秒内行数增加', async ({ page }) => {
  await openStreamingAttempt(page)

  const log = page.getByRole('log')
  const lines = log.getByTestId('runner-log-line')
  const before = await lines.count()
  expect(before, '首屏应该已经读到历史日志（mock 给了 40 行）').toBeGreaterThan(10)

  // 轮询间隔 3s：6 秒内必须至少追加一批（追加而不是整块替换）
  await expect.poll(() => lines.count(), { timeout: 6_000, intervals: [400] }).toBeGreaterThan(before)

  // 可观测状态：最后更新时间 + 已追加行数
  await expect(page.getByTestId('runner-log-last-updated')).toContainText('最后更新')
  await expect(page.getByTestId('runner-log-appended')).toContainText('已追加')
  await expect(page.getByTestId('runner-log-live')).toContainText('追加中')
})

test('② 手动上滚暂停跟随：出现「已暂停跟随 · 回到底部」，新内容不再自动滚到底', async ({ page }) => {
  await openStreamingAttempt(page)

  const scroller = page.getByTestId('runner-log-scroller')
  await expect(scroller).toBeVisible()

  // 上滚到顶：跟随应自动暂停
  await scroller.evaluate((element) => {
    element.scrollTop = 0
  })
  const paused = page.getByTestId('runner-log-follow-paused')
  await expect(paused).toBeVisible()
  await expect(paused).toContainText('已暂停跟随 · 回到底部')

  const topAfterPause = await scroller.evaluate((element) => element.scrollTop)
  // 等一轮轮询（3s）确认新行到达时没把视口抢回底部
  await page.waitForTimeout(3_600)
  const topLater = await scroller.evaluate((element) => element.scrollTop)
  expect(topLater, '暂停跟随后 scrollTop 不应被新内容改回底部').toBe(topAfterPause)

  // 点「回到底部」：恢复跟随并滚到最新
  await paused.click()
  await expect(paused).toBeHidden()
  await expect
    .poll(() => scroller.evaluate((element) => element.scrollHeight - element.scrollTop - element.clientHeight), {
      timeout: 3_000,
    })
    .toBeLessThan(30)
})

test('③ 结果视图：打包下载 .zip 存在且点击触发下载，按文件下载保留', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0006')
  await expect(page.getByTestId('task-result-verdict')).toBeVisible({ timeout: 20_000 })

  const bundle = page.getByTestId('download-bundle')
  await expect(bundle).toBeVisible()
  await expect(bundle).toContainText('打包下载')

  const [download] = await Promise.all([page.waitForEvent('download'), bundle.click()])
  expect(download.suggestedFilename()).toMatch(/\.zip$/)

  await page.getByRole('tab', { name: /文件/ }).click()
  await expect(page.getByTestId('artifact-download').first()).toBeVisible()
})

test('④ 运行中 Task：Deploy 日志面板也按游标追加', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto(`/tasks/${LIVE_RUN}`)
  await page.getByTestId('runner-nav-1').click()
  await page.getByRole('tab', { name: '日志', exact: true }).click()
  await page.getByTestId('deploy-log-source').getByRole('button', { name: '服务 Pod 日志' }).click()
  await expect(page.getByTestId('deploy-log-scroller')).toBeVisible({ timeout: 20_000 })

  const lines = page.getByTestId('deploy-log-line')
  // 先等首批行真的渲染出来再取基线：`goto` 之后立刻 count 偶尔是 0（面板还在拉首屏），
  // 那条 `expect(before).toBeGreaterThan(0)` 就会偶发变红——是取基线的时机问题，不是轮询没工作。
  await expect.poll(() => lines.count(), { timeout: 20_000, intervals: [300] }).toBeGreaterThan(0)
  const before = await lines.count()
  expect(before).toBeGreaterThan(0)
  await expect.poll(() => lines.count(), { timeout: 6_000, intervals: [400] }).toBeGreaterThan(before)
  await expect(page.getByTestId('deploy-log-last-updated')).toContainText('最后更新')
  await expect(page.getByTestId('deploy-log-appended')).toContainText('已追加')
})

test('⑤ 终态 Task：停止轮询并在面板标注「Run 已结束，日志不再更新」', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0003')
  await expect(page.getByTestId('runner-log-ended')).toHaveText('Task 已结束，日志不再更新', { timeout: 20_000 })
  // 终态不会再追加：等一轮轮询间隔后计数仍不出现
  await page.waitForTimeout(3_400)
  await expect(page.getByTestId('runner-log-appended')).toHaveCount(0)
})

/**
 * #206：日志端点单次 ≤64 KiB，终态必须续读到 EOF。以前首屏只读第一块，
 * 长日志会静默少掉大半。这里用 mock 重写 getRunnerLogs，按 64 KiB 分页返回。
 */
async function mockPagedLog(page: import('@playwright/test').Page, text: string): Promise<void> {
  await page.evaluate(async (payload) => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: {
        getRunnerLogs: (taskId: string, seq: number, opts?: { offset?: number }) => Promise<{
          text: string
          offset: number
          coverage: null
        }>
      }
    }
    mod.mockApi.getRunnerLogs = async (_taskId, _seq, opts = {}) => {
      const offset = Math.max(0, opts.offset ?? 0)
      const chunk = payload.slice(offset, offset + 65_536)
      return { text: chunk, offset: offset + chunk.length, coverage: null }
    }
  }, text)
}

test('⑥ 终态长日志自动续读到 EOF：不再停在 64 KiB', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0006')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  // 3000 行 × ~45 字符 ≈ 135 KB，需要 3 个 64 KiB 分页
  const lines = Array.from(
    { length: 3000 },
    (_, index) => `[00:00:${String(index % 60).padStart(2, '0')}] line ${index + 1} input_len=${index * 7} tokens/s=1200`,
  )
  await mockPagedLog(page, lines.join('\n'))

  await page.getByRole('tab', { name: '日志', exact: true }).click()
  await expect(page.getByTestId('runner-log-line')).toHaveCount(3000, { timeout: 20_000 })
  await expect(page.getByTestId('runner-log-truncated')).toHaveCount(0)
})

test('⑦ 超过 2 MB：只加载前 2 MB 并明确提示完整文件入口', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0006')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  // 每块一行（64 KiB），2 MB 需要 32 块；只渲染几十行，避免测试本身被 DOM 拖慢
  await mockPagedLog(page, `${'x'.repeat(65_535)}\n`.repeat(34))

  await page.getByRole('tab', { name: '日志', exact: true }).click()
  await expect(page.getByTestId('runner-log-truncated')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('runner-log-truncated')).toContainText('前 2 MB')
  await expect(page.getByTestId('runner-log-truncated').getByRole('link', { name: '打开完整日志' })).toBeVisible()
})

test('⑧ 回车进度刷新按终端语义折叠，并明确提示折叠次数', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0006')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  await mockPagedLog(page, 'progress 10%\rprogress 50%\rprogress 100%\nnext line')
  await page.getByRole('tab', { name: '日志', exact: true }).click()

  await expect(page.getByTestId('runner-log-line')).toHaveCount(2)
  await expect(page.getByTestId('runner-log-folded')).toContainText('折叠 2 次')
  await expect(page.getByTestId('runner-log-folded')).toContainText('下载仍是原始文件')
})


