import { expect, test } from '@playwright/test'

test.describe.configure({ mode: 'serial' })
const LIVE_RUN = 't-20261105-0007'
const DONE_RUN = 't-20261105-0006'
const QUEUED_RUN = 't-20261105-0005'

async function asOperator(page: import('@playwright/test').Page, runId: string) {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto(`/tasks/${runId}`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })
}
async function openDeployPods(page: import('@playwright/test').Page) {
  await page.getByTestId('runner-nav-1').click()
  await page.getByRole('tab', { name: '日志', exact: true }).click()
  await page.getByTestId('deploy-log-source').getByRole('button', { name: '服务 Pod 日志' }).click()
}

test('Deploy 服务 Pod 日志：按当前 Pod 下载 <pod>.log', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  await openDeployPods(page)
  const button = page.getByTestId('download-deploy-log')
  await expect(button).toBeVisible({ timeout: 20_000 })
  const firstTab = page.getByTestId('deploy-log-pod-tab').first()
  const podName = (await firstTab.innerText()).split('\n')[0]!.trim()
  const [download] = await Promise.all([page.waitForEvent('download'), button.click()])
  expect(download.suggestedFilename()).toBe(`${podName}.log`)
  await expect(page.getByTestId('deploy-log-download-notice')).toContainText('已开始下载')
})

test('Runner 日志标记行保留 restart/gap 原文并分隔显示', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  const scroller = page.getByTestId('runner-log-scroller')
  await expect(scroller).toBeVisible({ timeout: 20_000 })
  const markers = scroller.getByTestId('log-marker')
  await expect(markers).toHaveCount(2)
  await expect(scroller.locator('[data-marker-tone="warn"]')).toHaveText('--- [container restarted #3 at 2026-11-05T06:44:11Z, previous exit: OOMKilled] ---')
  await expect(scroller.locator('[data-marker-tone="danger"]')).toHaveText('--- [log gap: 2026-11-05T06:44:12Z – 2026-11-05T06:46:30Z, collector restarted] ---')
})

test('部署执行信息含 Pods 拓扑；排队中为空态', async ({ page }) => {
  await asOperator(page, DONE_RUN)
  await page.getByTestId('runner-nav-1').click()
  await page.getByRole('tab', { name: '执行信息' }).click()
  const table = page.getByTestId('deploy-pods')
  await expect(table.getByText('decode-0', { exact: false })).toBeVisible({ timeout: 20_000 })
  await expect(table.locator('td', { hasText: '已就绪' })).toHaveCount(4)
  await expect(table.locator('tr', { hasText: 'decode-0' })).toContainText('1 次')

  await asOperator(page, QUEUED_RUN)
  await page.getByTestId('runner-nav-1').click()
  await page.getByRole('tab', { name: '执行信息' }).click()
  await expect(page.getByTestId('deploy-pods')).toContainText('暂无 Pod', { timeout: 5_000 })
})

test('当前 Runner 文件数量与接口一致，不混其它 Runner 或 Task 文件', async ({ page }) => {
  await asOperator(page, DONE_RUN)
  await page.getByRole('tab', { name: /文件/ }).click()
  await expect(page.getByTestId('runner-files')).toBeVisible({ timeout: 20_000 })
  const expected = await page.evaluate(async (runId) => {
    const mock = (await import('/src/api/mock.ts')) as unknown as { mockApi: { listRunnerArtifacts: (id: string, seq: number) => Promise<{ items: unknown[] }> } }
    return (await mock.mockApi.listRunnerArtifacts(runId, 3)).items.length
  }, DONE_RUN)
  await expect(page.getByTestId('artifact-download')).toHaveCount(expected)
  await expect(page.getByTestId('runner-files')).toContainText('stdout.log')
  await expect(page.getByTestId('runner-files')).not.toContainText('report.json')
  await expect(page.getByTestId('runner-files')).not.toContainText('全部文件')
})

test('落盘缺失：下载 404 显示还没落盘，不弹红色错误', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  await openDeployPods(page)
  await expect(page.getByTestId('download-deploy-log')).toBeVisible({ timeout: 20_000 })
  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as unknown as { mockApi: { downloadFile: (runId: string, path: string) => Promise<Blob> } }
    const client = (await import('/src/api/client.ts')) as unknown as { ApiClientError: new (status: number, body: Record<string, unknown>) => Error }
    mod.mockApi.downloadFile = async () => { throw new client.ApiClientError(404, { code: 'NOT_FOUND', message: 'not on disk', retryable: false }) }
  })
  await page.getByTestId('download-deploy-log').click()
  await expect(page.getByTestId('deploy-log-download-notice')).toHaveText('该 Pod 的日志还没落盘（可能刚创建）')
  await expect(page.getByTestId('deploy-log-download-error')).toHaveCount(0)
})
