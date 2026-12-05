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

test('排队时打开「服务 Pod 日志」：Pod 出现后不刷新页面，页签自动出现并开始读日志', async ({ page }) => {
  await asOperator(page, QUEUED_RUN)
  // 把 /deploy 改成"稍后才产出 Pod"：首屏 pods 为空，置位后返回一个 Pod；日志端点跟着给出日志行。
  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as unknown as { mockApi: Record<string, (...args: any[]) => Promise<unknown>> }
    const w = window as unknown as { __podsReady?: boolean }
    w.__podsReady = false
    mod.mockApi.getTaskDeploy = async (taskId: string) => ({
      task_id: taskId,
      deploy: { phase: 'queued' },
      pods: w.__podsReady ? [{ name: 'genet-late-pod-0', ready: true, restarts: 0 }] : [],
    })
    mod.mockApi.getTaskDeployLogs = async (taskId: string) => ({
      task_id: taskId,
      pods: [{ name: 'genet-late-pod-0', ready: true, restarts: 0, containers: [{ name: '' }] }],
      entries: [{ pod: 'genet-late-pod-0', container: '', offset: 0, line_count: 1, text: 'late-pod-line-1' }],
      gaps: [],
      window: 'full',
      truncated: false,
      next_offset: 0,
    })
  })
  await openDeployPods(page)
  await expect(page.getByTestId('deploy-log-empty')).toContainText('部署排队中')
  await expect(page.getByTestId('deploy-log-pod-tab')).toHaveCount(0)

  // 部署就绪：不刷新页面，Pod 页签应在一个轮询周期内自己出现，随后开始读日志。
  await page.evaluate(() => {
    ;(window as unknown as { __podsReady: boolean }).__podsReady = true
  })
  await expect(page.getByTestId('deploy-log-pod-tab')).toHaveText('genet-late-pod-0', { timeout: 15_000 })
  await expect(page.getByTestId('deploy-log-line').first()).toHaveText('late-pod-line-1')
})

test('多容器 Pod：容器页签切换日志流，请求带 container 参数', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: Record<string, (...args: any[]) => Promise<unknown>>
    }
    const w = window as unknown as { __containersSeen: string[] }
    w.__containersSeen = []
    mod.mockApi.getTaskDeployLogs = async (taskId: string, query: { container?: string }) => {
      // 不带 container = 服务端取第一条流（router）
      const container = query.container ?? 'router'
      w.__containersSeen.push(query.container ?? '')
      return {
        task_id: taskId,
        pods: [{ name: 'genet-qwen3-32b-0', ready: true, restarts: 0, containers: [{ name: 'router' }, { name: 'vllm' }] }],
        entries: [{ pod: 'genet-qwen3-32b-0', container, offset: 0, line_count: 1, text: `line-from-${container}` }],
        gaps: [],
        window: 'full',
        truncated: false,
        next_offset: 0,
      }
    }
  })
  await openDeployPods(page)
  const tabs = page.getByTestId('deploy-log-container-tab')
  await expect(tabs).toHaveCount(2)
  await expect(page.getByTestId('deploy-log-line').first()).toHaveText('line-from-router')

  await tabs.filter({ hasText: 'vllm' }).click()
  await expect(page.getByTestId('deploy-log-line').first()).toHaveText('line-from-vllm')
  const seen = await page.evaluate(() => (window as unknown as { __containersSeen: string[] }).__containersSeen)
  expect(seen[0], '首屏不带 container，由服务端取第一条流').toBe('')
  expect(seen.at(-1), '切页签后按所选容器请求').toBe('vllm')
})

test('日志尚未落盘且采集器没有权限：横幅说明原因，文件名不再编造 .main.log，也不显示"最后更新"', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  // 现场（2026-12-05）：chart 的集群只读 Role 漏了 pods/log get，采集器一直开流失败。
  // 服务端按真实原因回应：collector_error + 快照里的容器拓扑（单容器 Pod = 默认容器）。
  const message =
    'Pod genet-denied-0 的日志文件尚未落盘：采集器没有读取 genet-infer 命名空间 Pod 日志的权限（pods/log get）。请给 argusd 的 ServiceAccount 授予该权限'
  await page.evaluate(async (msg: string) => {
    const mod = (await import('/src/api/mock.ts')) as unknown as { mockApi: Record<string, (...args: any[]) => Promise<unknown>> }
    mod.mockApi.getTaskDeploy = async (taskId: string) => ({
      task_id: taskId,
      deploy: { phase: 'ready' },
      // 部署方给的角色是 main：它不是容器名，前端不得据此拼出 <pod>.main.log
      pods: [{ name: 'genet-denied-0', ready: true, restarts: 0, role: 'main' }],
    })
    mod.mockApi.getTaskDeployLogs = async (taskId: string) => ({
      task_id: taskId,
      pods: [
        {
          name: 'genet-denied-0',
          ready: true,
          restarts: 0,
          size_bytes: 0,
          containers: [{ name: '', size_bytes: 0, log_error: 'pods "genet-denied-0" is forbidden' }],
        },
      ],
      entries: [],
      gaps: [],
      window: 'full',
      truncated: false,
      next_offset: 0,
      message: msg,
      collector_error: 'no permission to read pod logs in namespace genet-infer',
    })
  }, message)
  await openDeployPods(page)
  await expect(page.getByTestId('deploy-log-collector-error')).toContainText(message)
  await expect(page.getByText('genet-denied-0.log', { exact: true })).toBeVisible()
  await expect(page.getByText(/genet-denied-0\.main\.log/)).toHaveCount(0)
  // 没有日志行就没有"最后更新"：空响应不是一次刷新。
  await expect(page.getByTestId('deploy-log-last-updated')).toHaveCount(0)
})

test('日志尚未落盘且服务端没给容器清单：按默认容器显示 <pod>.log，不按角色猜', async ({ page }) => {
  await asOperator(page, LIVE_RUN)
  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as unknown as { mockApi: Record<string, (...args: any[]) => Promise<unknown>> }
    mod.mockApi.getTaskDeploy = async (taskId: string) => ({
      task_id: taskId,
      deploy: { phase: 'ready' },
      pods: [{ name: 'genet-pending-0', ready: true, restarts: 0, role: 'main' }],
    })
    mod.mockApi.getTaskDeployLogs = async (taskId: string) => ({
      task_id: taskId,
      pods: [],
      entries: [],
      gaps: [],
      window: 'full',
      truncated: false,
      next_offset: 0,
      message: 'Pod genet-pending-0 的日志文件尚未落盘：采集器还没写出这个 Pod 的日志（尚未解析到部署，或容器还没有输出），落盘后自动显示',
    })
  })
  await openDeployPods(page)
  // 运行中、采集器还没跟上：原因留在终端里，不出横幅。
  await expect(page.getByTestId('deploy-log-empty-entries')).toContainText('落盘后自动显示')
  await expect(page.getByTestId('deploy-log-collector-error')).toHaveCount(0)
  await expect(page.getByText('genet-pending-0.log', { exact: true })).toBeVisible()
  await expect(page.getByText(/genet-pending-0\.main\.log/)).toHaveCount(0)
})
