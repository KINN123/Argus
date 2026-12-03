import { expect, test } from '@playwright/test'

test.describe.configure({ mode: 'serial' })

test('Runner 目录：可搜索、数量口径一致、角色与策略中文', async ({ page }) => {
  await page.goto('/runners')
  const search = page.getByLabel('搜索 Runner')
  await expect(search).toBeVisible({ timeout: 20_000 })
  await expect(page.getByText(/个可用/)).toBeVisible()
  await search.fill('aisbench-acc')
  await expect(page.locator('tbody tr')).toHaveCount(1)
  await expect(page.locator('tbody')).toContainText('测试')
  await expect(page.locator('tbody')).toContainText('继续后续')
  await expect(page.locator('tbody')).not.toContainText('abort_task')
})

test('提交页：局部输入校验与全量配置校验不再同名，precheck 有解释', async ({ page }) => {
  await page.goto('/submit')
  await expect(page.getByTestId('validate-task')).toHaveText('校验全部配置')
  await expect(page.getByRole('button', { name: '校验输入' }).first()).toBeVisible()
  await page.getByTestId('advanced-section').locator('summary').click()
  await expect(page.getByText('auto 会先确认服务可用，再执行测试；off 会跳过检查并直接测试。')).toBeVisible()
})

test('管理台：导航与执行环境使用统一中文', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'admin'))
  await page.goto('/admin')
  for (const label of ['执行环境', '集群', '共享挂载', '凭据引用', '审计日志']) {
    await expect(page.getByRole('tab', { name: label, exact: true })).toBeVisible()
  }
  await expect(page.getByText('执行环境（Execution Profiles）')).toBeVisible()
  await expect(page.getByRole('button', { name: '新建执行环境' })).toBeVisible()
})

test('集群：Volcano 不可用给人类说明，排队 Runner 不显示 seq', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/clusters')
  await page.evaluate(async () => {
    const mod = await import('/src/api/mock.ts') as unknown as { mockApi: { getQueueStatus: () => Promise<Record<string, unknown>> } }
    const original = mod.mockApi.getQueueStatus.bind(mod.mockApi)
    mod.mockApi.getQueueStatus = async () => {
      const data = await original()
      return { ...data, volcano: { available: false, detail: 'crd_missing', queues: [] } }
    }
    document.querySelector('[data-testid="clusters-refresh"]')?.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
  await expect(page.getByText('当前集群未安装或未启用 Volcano，无法读取调度队列；平台槽位信息仍然有效。')).toBeVisible({ timeout: 20_000 })
  await expect(page.locator('main')).not.toContainText('Volcano 快照不可用')
  await expect(page.locator('main')).not.toContainText(/seq \d+/)
})

test('文档与 API：新结果路径可见，旧 Attempt 只作为历史兼容', async ({ page }) => {
  await page.goto('/docs')
  await expect(page.locator('main')).toContainText('GET /tasks/{id}/attempts/{n}/runners/{seq}/logs')
  await expect(page.locator('main')).toContainText('当前 MCP 内部走历史兼容端点')
  await page.getByTestId('doc-toc-results').click()
  await expect(page.getByRole('heading', { name: '查看结果与日志' })).toBeVisible()
  await expect(page.locator('main')).toContainText('result/<Runner 名-短哈希>/result.*')
  await expect(page.locator('main')).toContainText('新 Task')
  await expect(page.locator('main')).not.toContainText('没有发布 `argus` CLI')

  await page.goto('/api')
  await expect(page.getByText('历史兼容（attempts）')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByText(/带 attempts 的端点仅用于历史记录兼容/)).toBeVisible()
})

test('概览：成功率有口径，资源池降级原因不重复', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByText('终态成功率')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByText('成功 / 已结束 Task')).toBeVisible()
  await page.evaluate(async () => {
    const mod = await import('/src/api/mock.ts') as unknown as { mockApi: { getPool: () => Promise<Record<string, unknown>> } }
    const original = mod.mockApi.getPool.bind(mod.mockApi)
    mod.mockApi.getPool = async () => {
      const data = await original() as Record<string, unknown> & { sources: Record<string, Record<string, unknown>> }
      return { ...data, sources: { ...data.sources, genet: { ...data.sources.genet, available: false, detail: 'unreachable' } } }
    }
    document.querySelector('[data-testid="overview-refresh"]')?.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
  await expect(page.getByTestId('pool-degraded')).toContainText('Genet 不可达', { timeout: 20_000 })
  await expect(page.getByTestId('pool-sources')).not.toContainText('不可达')
})
