import { expect, test, type Page } from '@playwright/test'

/**
 * 导航与交互回归（2026-11-30 体验优化）：
 *
 *  ① 详情页深链 `?tab=`：直达执行细节、点回缺省页签 URL 变干净、后退回上一页签；
 *  ② 详情页深链 `?node=runner:N`：选中节点；终态失败任务默认落在失败的 runner；非法值静默清掉；
 *  ③ 详情页深链 `?attempt=`：切到历史 attempt（只读）；点回最新 = 缺省 → 参数删掉；非法值清掉；
 *  ④ 命令面板：Ctrl+K 打开、输入过滤、Enter 跳转、Task ID 直达、按名找 Runner 开抽屉、Esc 关闭焦点归还； *  ⑤ 命令面板的角色门禁：admin 多一个「管理台」，viewer / operator 没有；页头触发按钮也能打开；
 *  ⑥ 概览：页头「刷新」重拉列表并标出更新时间；`/` 聚焦页内查找、Esc 清空；
 *  ⑦ Task 行可点：点行内非交互单元格直接进详情；
 *  ⑧ 详情页头一键复制 Task ID；
 *  ⑨ 从执行细节打开文件再关闭：回到原来的页签与节点。
 *
 * 全部跑 mock（`VITE_USE_MOCK=1` 默认）。mock 种子：`t-20261105-0003` = 失败（seq 3 的 accuracy-dataset-a 失败），
 * `t-20261105-0008` = 运行中且有两个 attempt。
 */

test.describe.configure({ mode: 'serial' })

const FAILED = 't-20261105-0003'
const RETRIED = 't-20261105-0008'

async function asRole(page: Page, role = 'operator'): Promise<void> {
  await page.addInitScript((value) => window.localStorage.setItem('argus:mock-role', value), role)
}

/* ============================================================ ①②③ 详情页深链 */

test('① ?tab=detail 直达执行细节；点回缺省页签 URL 变干净；后退回上一页签', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })

  // 缺省：终态停在「结果」，URL 干净（分享 / 重试回跳依赖这一点）
  await page.goto(`/tasks/${FAILED}`)
  await expect(page).toHaveURL(new RegExp(`/tasks/${FAILED}$`))
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  // 点「执行细节」→ push（后退能回结果），参数进 URL
  await page.getByRole('tab', { name: '执行细节' }).click()
  await expect(page).toHaveURL(/tab=detail/)
  await expect(page.getByTestId('detail-overview')).toBeVisible()
  await expect(page.getByTestId('task-result-panel')).toHaveCount(0)
  await expect(page.getByRole('tab', { name: '执行细节' })).toHaveAttribute('aria-selected', 'true')

  // 点回「结果」= 缺省页签 → 参数删掉
  await page.getByRole('tab', { name: '结果' }).click()
  await expect(page).toHaveURL(new RegExp(`/tasks/${FAILED}$`))
  await expect(page.getByTestId('task-result-panel')).toBeVisible()

  // 后退：回到执行细节（URL 带参数，视图跟着走）
  await page.goBack()
  await expect(page).toHaveURL(/tab=detail/)
  await expect(page.getByTestId('detail-overview')).toBeVisible()

  // 直接打开深链：一次就落在执行细节
  await page.goto(`/tasks/${FAILED}?tab=detail`)
  await expect(page.getByTestId('detail-overview')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('task-result-panel')).toHaveCount(0)
})

test('② ?node=runner:N 选中节点；终态失败任务默认落在失败的 runner；非法值静默清掉', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })

  // 终态失败：执行细节里默认选中失败的 accuracy-dataset-a（seq 3），日志面板直接可见
  await page.goto(`/tasks/${FAILED}?tab=detail`)
  const failedNode = page.locator('[data-chain-node] button[data-status="failed"]').first()
  await expect(page.getByTestId('detail-overview')).toBeVisible({ timeout: 20_000 })
  await expect(failedNode).toHaveAttribute('aria-current', 'true')
  await expect(failedNode).toHaveAttribute('aria-label', /（失败）/)
  await expect(page.getByRole('log').first()).toBeVisible()
  // 缺省选择不写 URL
  await expect(page).not.toHaveURL(/node=/)

  // 点第一个节点 → URL 记录 node（replace，不堆历史）
  const firstNode = page.locator('[data-chain-node] button').first()
  await firstNode.click()
  await expect(page).toHaveURL(/node=runner%3A1/)
  await expect(firstNode).toHaveAttribute('aria-current', 'true')
  await expect(failedNode).not.toHaveAttribute('aria-current', 'true')

  // 深链直达某个节点
  await page.goto(`/tasks/${FAILED}?tab=detail&node=runner%3A4`)
  await expect(page.locator('[data-chain-node] button').nth(3)).toHaveAttribute('aria-current', 'true', { timeout: 20_000 })

  // 非法 node（不存在 / 不是 runner: 形态）→ 回退到缺省并把参数清掉
  await page.goto(`/tasks/${FAILED}?tab=detail&node=runner:99`)
  await expect(page.getByTestId('detail-overview')).toBeVisible({ timeout: 20_000 })
  await expect(failedNode).toHaveAttribute('aria-current', 'true')
  await expect(page).not.toHaveURL(/node=/)
})

test('③ ?attempt=1 切到历史 attempt（只读）；点回最新 = 缺省 → 参数删掉；非法值清掉', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })

  // 运行中：默认最新 attempt（#2），不写 URL
  await page.goto(`/tasks/${RETRIED}`)
  const group = page.getByRole('group', { name: '切换 attempt' })
  await expect(group).toBeVisible({ timeout: 20_000 })
  await expect(group.getByRole('button', { name: /第 2 次/ })).toHaveAttribute('aria-pressed', 'true')
  await expect(page).not.toHaveURL(/attempt=/)

  // 深链到历史 attempt
  await page.goto(`/tasks/${RETRIED}?attempt=1`)
  const historical = group.getByRole('button', { name: /第 1 次/ })
  await expect(historical).toHaveAttribute('aria-pressed', 'true', { timeout: 20_000 })
  await expect(page.getByText('历史 attempt（只读）')).toBeVisible()

  // 点回最新 = 缺省 → 参数删掉
  await group.getByRole('button', { name: /第 2 次/ }).click()
  await expect(page).not.toHaveURL(/attempt=/)

  // 非法 attempt → 清掉
  await page.goto(`/tasks/${RETRIED}?attempt=99`)
  await expect(group).toBeVisible({ timeout: 20_000 })
  await expect(page).not.toHaveURL(/attempt=/)
})

/* ============================================================ ④⑤ 命令面板 */

test('④a 命令面板：Ctrl+K 打开、输入过滤、Enter 跳转、Esc 关闭并把焦点还回触发按钮', async ({ page }) => {
  test.setTimeout(60_000)
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })

  const dialog = page.getByRole('dialog', { name: '命令面板' })
  const input = page.getByTestId('command-menu-input')
  const trigger = page.getByTestId('command-menu-trigger')

  // Ctrl+K 打开，焦点在输入框；空查询给出 Task + 页面（当前页行带「当前页」标）
  await page.keyboard.press('Control+k')
  await expect(dialog).toBeVisible()
  await expect(input).toBeFocused()
  await expect(dialog.getByRole('option', { name: /概览/ }).first()).toBeVisible()
  await expect(dialog.getByRole('group', { name: 'Task' })).toBeVisible({ timeout: 10_000 })
  // operator：6 个页面（管理台只对 admin 出现）
  await expect(dialog.getByRole('group', { name: '页面' }).getByRole('option')).toHaveCount(6)

  // 输入过滤：只剩「集群与队列」这个页面，Enter 跳转，面板关闭，焦点回到页头触发按钮
  await input.fill('集群')
  await expect(dialog.getByRole('group', { name: '页面' }).getByRole('option')).toHaveCount(1)
  await expect(dialog.getByRole('option', { name: '集群与队列' })).toHaveAttribute('aria-selected', 'true')
  await input.press('Enter')
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL(/\/clusters$/)
  await expect(trigger).toBeFocused()

  // 再开：面板里的输入已清空；Esc 关闭不丢当前页
  await page.keyboard.press('Control+k')
  await expect(input).toHaveValue('')
  await expect(dialog).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL(/\/clusters$/)
})

test('④b 命令面板：Task ID 直达、按名找 Runner 开抽屉、没有匹配时的空态', async ({ page }) => {
  test.setTimeout(60_000)
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })

  const dialog = page.getByRole('dialog', { name: '命令面板' })
  const input = page.getByTestId('command-menu-input')

  // Task ID 直达（输入里带了 ID 就给"打开 Task"，排在 Task 组最前）
  await page.keyboard.press('Control+k')
  await input.fill(FAILED)
  const openTask = dialog.getByRole('option', { name: /打开 Task/ })
  await expect(openTask).toBeVisible()
  await expect(openTask).toContainText(FAILED)
  await openTask.click()
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL(new RegExp(`/tasks/${FAILED}$`))
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  // 按名找 Runner：选中 = 打开目录页的详情抽屉
  await page.keyboard.press('Control+k')
  await input.fill('aisbench')
  const runnerGroup = dialog.getByRole('group', { name: 'Runner' })
  await expect(runnerGroup.getByRole('option').first()).toBeVisible({ timeout: 10_000 })
  expect(await runnerGroup.getByRole('option').count()).toBeGreaterThan(1)
  await runnerGroup.getByRole('option').first().click()
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL(/\/runners\?open=aisbench/)
  await expect(page.getByRole('dialog')).toContainText('aisbench', { timeout: 15_000 })

  // 抽屉 Esc 关掉后，命令面板照样能再开（已有别的模态时不抢，模态关了就不拦）
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await page.keyboard.press('Control+k')
  await input.fill('zzz-不存在的词')
  await expect(page.getByTestId('command-menu-empty')).toBeVisible()
})

test('⑤ 命令面板的角色门禁：admin 多一个「管理台」，viewer / operator 没有；页头触发按钮也能打开', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })

  // admin：7 个页面，含管理台
  await asRole(page, 'admin')
  await page.goto('/')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })
  await page.getByTestId('command-menu-trigger').click()
  const dialog = page.getByRole('dialog', { name: '命令面板' })
  await expect(dialog).toBeVisible()
  const pages = dialog.getByRole('group', { name: '页面' }).getByRole('option')
  await expect(pages).toHaveCount(7)
  await expect(dialog.getByRole('option', { name: '管理台' })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)

  // viewer：6 个页面，没有管理台（前端只是前置提示，权威仍是服务端 403）
  await asRole(page, 'viewer')
  await page.goto('/')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })
  await page.getByTestId('command-menu-trigger').click()
  await expect(dialog).toBeVisible()
  await expect(pages).toHaveCount(6)
  await expect(dialog.getByRole('option', { name: '管理台' })).toHaveCount(0)
  await expect(dialog.getByRole('option', { name: '提交 Task' })).toBeVisible()
})

/* ============================================================ ⑥⑦ 概览 */

test('⑥ 概览：页头「刷新」重拉列表并标出更新时间；/ 聚焦页内查找、Esc 清空', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByTestId('overview-updated')).toContainText('更新于')

  // mock 模式不发 HTTP：给 mockApi.listTasks 包一层探针（与 layout.spec 同一手法）。
  // 按页面实际加载的模块 URL 导入（dev server 热更新过 mock.ts 时 URL 带 ?t= 时间戳，
  // 直接 import 裸路径会拿到第二个模块实例，探针就数不到调用）。
  await page.evaluate(async () => {
    const loaded = performance
      .getEntriesByType('resource')
      .map((entry) => entry.name)
      .find((name) => /\/src\/api\/mock\.ts/.test(name))
    const mod = (await import(loaded ?? '/src/api/mock.ts')) as unknown as {
      mockApi: { listTasks: (...args: unknown[]) => Promise<unknown> }
    }
    const w = window as unknown as { __listCalls: number }
    w.__listCalls = 0
    const original = mod.mockApi.listTasks.bind(mod.mockApi)
    mod.mockApi.listTasks = (...args: unknown[]) => {
      w.__listCalls += 1
      return original(...args)
    }
  })
  const calls = () => page.evaluate(() => (window as unknown as { __listCalls: number }).__listCalls)
  const before = await calls()
  await page.getByTestId('overview-refresh').click()
  await expect.poll(calls).toBeGreaterThan(before)

  // `/` 聚焦页内查找（焦点在刷新按钮上也能触发），输入写回 URL，Esc 清空
  const search = page.getByLabel('搜索名称 / ID')
  await page.keyboard.press('/')
  await expect(search).toBeFocused()
  await page.keyboard.type('qwen3')
  await expect(page).toHaveURL(/q=qwen3/)
  await page.keyboard.press('Escape')
  await expect(page).not.toHaveURL(/q=/)
  await expect(search).toHaveValue('')
})

test('⑦ Task 行可点：点行内非交互单元格直接进详情', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  const row = page.getByTestId(`task-row-${FAILED}`)
  await expect(row).toBeVisible({ timeout: 20_000 })

  // 状态格不是链接 / 按钮 → 整行热区生效
  await row.locator('td').nth(1).click()
  await expect(page).toHaveURL(new RegExp(`/tasks/${FAILED}$`))
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })
})

/* ============================================================ ⑧⑨ 详情页头 / 文件弹窗 */

test('⑧ 详情页头：标题是 Task 名、ID 一键复制', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`/tasks/${FAILED}`)

  // 标题 = Task 名（与列表"名称主行 + ID 副行"同一口径）
  await expect(page.getByTestId('task-title')).toHaveText('qwen3-32b-daily', { timeout: 20_000 })
  await expect(page.getByTestId('task-id')).toHaveText(FAILED)
  await expect(page.getByTestId('task-title')).toBeVisible()

  // 复制：按钮反馈 + 剪贴板内容
  await expect(page.getByTestId('copy-task-id')).not.toHaveAttribute('data-copied')
  await page.getByTestId('copy-task-id').click()
  await expect(page.getByTestId('copy-task-id')).toHaveAttribute('data-copied', 'true')
  const clipboard = await page.evaluate(() => navigator.clipboard.readText())
  expect(clipboard).toBe(FAILED)
})

test('⑨ 从执行细节打开文件再关闭：回到原来的页签与节点', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`/tasks/${FAILED}?tab=detail&node=runner%3A3`)
  await expect(page.getByRole('log').first()).toBeVisible({ timeout: 20_000 })

  // runner 面板里的日志引用可点进查看器（#176：弹窗 URL 带上 tab/node，关闭后不跳回默认页签）
  await page.getByTestId('runner-log-link').click()
  await expect(page).toHaveURL(/\/file\?.*path=/)
  await expect(page).toHaveURL(/tab=detail/)
  await expect(page).toHaveURL(/node=runner%3A3/)
  const viewer = page.getByRole('dialog')
  await expect(viewer).toBeVisible()

  // Esc 关闭：站内打开 → 回到打开前的 URL（页签 / 节点都在），不用重新找
  await page.keyboard.press('Escape')
  await expect(viewer).toHaveCount(0)
  await expect(page).toHaveURL(/tab=detail/)
  await expect(page).toHaveURL(/node=runner%3A3/)
  await expect(page.getByRole('log').first()).toBeVisible({ timeout: 20_000 })
})

test('⑩ #176 关闭文件弹窗后页内状态不丢：产物分组展开态与滚动位置保留', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  // 结果页签：产物清单在这里，默认三组折叠
  await page.goto(`/tasks/${FAILED}?tab=result`)
  const resultPanel = page.getByTestId('task-result-panel')
  await expect(resultPanel).toBeVisible({ timeout: 20_000 })
  // 等产物清单到达（分组 summary 出现）
  const groups = resultPanel.locator('[data-testid^="artifact-group-"] summary')
  await expect(groups.first()).toBeVisible({ timeout: 20_000 })

  // 展开「runner 日志」分组，滚到它那里（详情页的滚动容器是 <main id="main">，不是 window）
  const testsGroup = page.getByTestId('artifact-group-tests')
  const groupContent = testsGroup.locator('[data-testid="artifact-view"]').first()
  await expect(groupContent).toBeHidden() // 默认折叠
  await testsGroup.locator('summary').click()
  await expect(groupContent).toBeVisible()
  await testsGroup.scrollIntoViewIfNeeded()
  const main = page.locator('main#main')
  await main.evaluate((el) => el.scrollBy(0, 120))
  const scrollBefore = await main.evaluate((el) => el.scrollTop)
  expect(scrollBefore).toBeGreaterThan(0)

  // 从展开的分组里打开一个文件
  await groupContent.click()
  await expect(page.getByRole('dialog')).toBeVisible({ timeout: 15_000 })
  // 弹窗 URL 带上了页签
  await expect(page).toHaveURL(/tab=result/)

  // 关闭：分组仍展开（内容可见）、滚动位置不回顶（TaskDetailPage 在两条路由间复用同一实例）
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(page.getByTestId('task-result-panel')).toBeVisible()
  await expect(groupContent).toBeVisible()
  const scrollAfter = await main.evaluate((el) => el.scrollTop)
  // 允许几像素的布局抖动，但不许回到页顶
  expect(Math.abs(scrollAfter - scrollBefore)).toBeLessThan(40)
})
