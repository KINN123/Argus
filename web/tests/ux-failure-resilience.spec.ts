import { expect, test, type Page } from '@playwright/test'

/**
 * 失败兜底的回归（对应 `fix/failure-resilience`）：
 *  1. 渲染抛错 / lazy chunk 加载失败 → 错误边界，**不是白屏**；
 *  2. 首次加载失败 → 给错误条，**不谎报空态**（「还没有登记集群」）；
 *  3. 刷新失败 → **保留上一份数据**（概览 KPI 不退回 0 / —）。
 *
 * 全部跑 mock（`VITE_USE_MOCK` 默认 1，见 playwright.config.ts）。
 * 第 2/3 条靠覆盖 `mockApi` 的方法制造失败：必须先让 app 启动（模块已加载），
 * 再**客户端导航**过去——`page.goto` 会整页重载，模块实例连同补丁一起没了。
 */

test.describe.configure({ mode: 'serial' })

// 这些用例依赖 Vite dev server 的运行时模块路径：`import('/src/api/mock.ts')` 与拦截
// `/src/pages/*.tsx`。对着已构建的 dist（PLAYWRIGHT_BASE_URL 的 embed 形态）跑时路径不存在，
// 所以先探一下——不要用环境变量判断，那样会把"本地用 dev server 跑"的情况也误跳过。
test.beforeEach(async ({ request }) => {
  const probe = await request.get('/src/api/mock.ts').catch(() => null)
  test.skip(!probe || !probe.ok(), '依赖 Vite dev server 的运行时模块路径（/src/...）')
})

/** 覆盖 mockApi 的某个方法，让它抛错（模拟一次失败的请求） */
async function failMock(page: Page, method: 'listClusters' | 'getDashboardStats'): Promise<void> {
  await page.evaluate(async (name) => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: Record<string, () => Promise<unknown>>
    }
    mod.mockApi[name] = async () => {
      throw new Error('模拟请求失败')
    }
  }, method)
}

test('① lazy chunk 加载失败：出错误边界而不是白屏', async ({ page }) => {
  // 发版后哈希失效 / CDN 抖动 / 离线都会走到这里：动态 import 被拒
  await page.route('**/src/pages/ClustersPage.tsx*', (route) => route.abort())
  await page.goto('/clusters')

  await expect(page.getByTestId('render-error-boundary')).toBeVisible()
  await expect(page.getByRole('button', { name: '重新加载页面' })).toBeVisible()
  // 外壳不连坐：侧栏仍然在，用户还能点去别的页
  await expect(page.locator('[data-slot="sidebar"]')).toBeVisible()
})

test('② 集群页首次加载失败：给错误条，不谎报「还没有登记集群」', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/')
  await expect(page.getByTestId('overview-refresh')).toBeVisible()

  await failMock(page, 'listClusters')
  await page.getByRole('link', { name: '集群与队列' }).click()

  await expect(page.locator('main [role="alert"]').first()).toBeVisible()
  await expect(page.getByText('还没有登记集群')).toHaveCount(0)
})

test('③ 概览刷新失败：保留上一份 KPI，不退回 0 / —', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/')
  const kpis = page.locator('section[aria-label="概览指标"]')
  await expect(kpis).toBeVisible()
  // 必须等真实数字到位再打补丁：骨架屏阶段文本里没有「—」，断言会假通过，
  // 补丁就会抢在首次加载之前生效，变成「首次加载失败」而不是「刷新失败」
  await expect(kpis).toContainText(/\d/)
  await expect(kpis).not.toContainText('—')
  const before = await kpis.innerText()

  await failMock(page, 'getDashboardStats')
  await page.getByTestId('overview-refresh').click()

  // 错误条出现，但 KPI 仍是刷新前那份数据
  await expect(page.locator('main [role="alert"]').first()).toBeVisible()
  await expect(kpis).not.toContainText('—')
  expect(await kpis.innerText()).toBe(before)
})

test('④ 换了查询（deps 变化）后失败：不保留上一个查询的数据', async ({ page }) => {
  // 回归：useAsync 出错保留旧数据后，deps 变化（这里=换 Runner）时曾把上一个 Runner 的
  // 结果文件留在新 Runner 的结果页签里，还带着指向不存在文件的链接。
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0003')

  // 先找一个确实有结果的 Runner（行内文案「有结果」），否则这条用例没有意义
  const withResult = page.locator('[data-testid^="runner-nav-"]', { hasText: '有结果' }).first()
  await expect(withResult).toBeVisible({ timeout: 20_000 })
  const goodSeq = Number((await withResult.getAttribute('data-testid'))!.replace('runner-nav-', ''))
  await withResult.click()
  await page.getByRole('tab', { name: '结果' }).click()
  await expect(page.locator('[data-testid="task-result-render"]')).toBeVisible({ timeout: 20_000 })

  // 让**其它** Runner 的 artifacts 请求失败
  await page.evaluate(async (good) => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: { listRunnerArtifacts: (taskId: string, seq: number) => Promise<unknown> }
    }
    const original = mod.mockApi.listRunnerArtifacts.bind(mod.mockApi)
    mod.mockApi.listRunnerArtifacts = async (taskId, seq) => {
      if (seq !== good) throw new Error('模拟请求失败')
      return original(taskId, seq)
    }
  }, goodSeq)

  // 换到另一个 Runner：deps 变了，失败时不能留着上一个 Runner 的结果
  const others = page.locator('[data-testid^="runner-nav-"]')
  const count = await others.count()
  for (let i = 0; i < count; i += 1) {
    const nav = others.nth(i)
    const seq = Number((await nav.getAttribute('data-testid'))!.replace('runner-nav-', ''))
    if (seq !== goodSeq) {
      await nav.click()
      break
    }
  }

  await expect(page.locator('main [role="alert"]').first()).toBeVisible()
  // 换 Runner 后页签可能回到默认：再点一次「结果」
  await page.getByRole('tab', { name: '结果' }).click()
  // 结果区必须是空的（"没有结果文件"），而不是上一个 Runner 的 result.html / csv
  await expect(page.getByText('没有结果文件')).toBeVisible()
  await expect(page.locator('[data-testid="result-html-frame"]')).toHaveCount(0)
})
