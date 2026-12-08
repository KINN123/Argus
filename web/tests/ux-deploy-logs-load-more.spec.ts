import { expect, test } from '@playwright/test'

/**
 * 「加载更多」的回归（数据丢失）：轮询下一拍不能把刚加载的行冲掉。
 *
 * 原因：`loadMore` 以前只 `setData`、不更新 `dataRef`，而轮询的合并逻辑读的是 `dataRef.current`——
 * 于是点完「加载更多」，下一拍（3s）会用旧快照重建 data，刚加载的那一页消失，而游标已经前进，
 * 不会再拉回来。现在 `loadMore` 与轮询走同一条提交路径（`putData`）。
 *
 * 做法：覆盖 `mockApi.getTaskDeployLogs`，按 `offset` 分页（0 → PAGE1 且 truncated，1 → PAGE2，
 * 之后空），这样「加载更多」与随后的轮询都能被观察到。
 */

const LIVE_RUN = 't-20261105-0007'

test('加载更多：轮询下一拍不会把刚加载的行冲掉', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto(`/tasks/${LIVE_RUN}`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  // 面板还没挂载时打补丁（mock 模块已随 app 启动加载）
  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: {
        getTaskDeployLogs: (
          taskId: string,
          query: Record<string, unknown>,
        ) => Promise<Record<string, unknown>>
      }
    }
    const original = mod.mockApi.getTaskDeployLogs.bind(mod.mockApi)
    mod.mockApi.getTaskDeployLogs = async (taskId, query) => {
      const base = await original(taskId, query)
      const pod = String(query.pod ?? 'decode-0')
      const offset = Number(query.offset ?? 0)
      const entry = (at: number, text: string) => ({ pod, container: '', offset: at, line_count: 1, text })
      if (offset === 0) {
        return { ...base, entries: [entry(0, 'PAGE1-MARKER')], truncated: true, next_offset: 1 }
      }
      if (offset === 1) {
        return { ...base, entries: [entry(1, 'PAGE2-MARKER')], truncated: false, next_offset: 2 }
      }
      // 之后的轮询：没有新行（合并逻辑仍然要跑——修复前它会把 PAGE2 冲掉）
      return { ...base, entries: [], truncated: false, next_offset: offset }
    }
  })

  await page.getByTestId('runner-nav-1').click()
  await page.getByRole('tab', { name: '日志', exact: true }).click()
  await page.getByTestId('deploy-log-source').getByRole('button', { name: '服务 Pod 日志' }).click()

  const scroller = page.getByTestId('deploy-log-scroller')
  await expect(scroller).toContainText('PAGE1-MARKER', { timeout: 20_000 })
  await page.getByTestId('deploy-log-load-more').click()
  await expect(scroller).toContainText('PAGE2-MARKER')

  // 等一轮轮询（LOG_POLL_INTERVAL_MS = 3s）：修复前这一步会把 PAGE2 冲掉
  await page.waitForTimeout(6_000)
  await expect(scroller).toContainText('PAGE1-MARKER')
  await expect(scroller).toContainText('PAGE2-MARKER')
})
