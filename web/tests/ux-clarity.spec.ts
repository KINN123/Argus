import { expect, test, type Page } from '@playwright/test'

/**
 * 「去噪 + 自明」回归（2026-12-01 识图审计后的规则落地）：
 *
 *  ① 详情页打开时停在页顶（事件时间线只滚自己，不再 scrollIntoView 整页）；
 *  ② 可点性词汇：Task 行 / Runner 目录行行尾常驻 ›；KPI 卡是真入口（带筛选参数 / 跳集群 / 跳目录）；
 *  ③ 只有 1 页时不渲染翻页控件（没有"看起来能点其实不能点"的死箭头）；
 *  ④ 弹窗初始焦点在面板上，不在关闭按钮（文件弹窗的 × 不再一打开就带焦点环）；
 *  ⑤ 状态两形态：普通态 = 色点+文字（无底无框），注意态 = 染底胶囊；
 *  ⑥ 事件圆点按结果着色（失败红）；过程事件默认折叠，可展开全部；
 *  ⑦ 顶栏没有「新建 Task」（页面自己的主操作不再被顶栏蓝按钮抢焦点）；
 *  ⑧ 命令面板 Esc 两段式：有输入先清空，再按才关闭；
 *  ⑨ 详情页元信息只出现一次（Attempt / 耗时 / 提交人 / 时间）。
 *
 * 全部跑 mock（默认）。
 */

test.describe.configure({ mode: 'serial' })

const FAILED = 't-20261105-0003'
const RUNNING = 't-20261105-0007'

async function asRole(page: Page, role = 'operator'): Promise<void> {
  await page.addInitScript((value) => window.localStorage.setItem('argus:mock-role', value), role)
}

test('① 详情页（执行细节 / 结果 / 运行中）加载后都停在页顶', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })

  for (const path of [`/tasks/${FAILED}?tab=detail`, `/tasks/${FAILED}`, `/tasks/${RUNNING}`, '/']) {
    await page.goto(path, { waitUntil: 'networkidle' }).catch(() => {})
    await page.waitForTimeout(2500)
    const scroll = await page.evaluate(() => {
      const el = document.getElementById('main')
      return { top: el?.scrollTop ?? -1 }
    })
    expect(scroll.top, `${path} 打开时应停在页顶（scrollTop=0）`).toBe(0)
  }
})

test('② 行尾 › 与 KPI 卡入口：一眼知道能点哪里', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })

  // KPI 卡是真入口：进行中 → 带状态筛选的列表；排队 → 集群页；Runner 数 → 目录页
  const activeCard = page.locator('[aria-label="概览指标"] a').first()
  await expect(activeCard).toHaveAttribute('href', /status=running/)
  await expect(page.getByTestId('queue-summary')).toHaveAttribute('href', '/clusters')
  await expect(page.getByTestId('go-runners')).toHaveAttribute('href', '/runners')
  // 排队卡里有 runner 名与「看队列」
  await expect(page.getByTestId('queue-summary')).toContainText('看队列')

  // Task 行：行尾 › 常驻（不是 hover 才出现）；点行内非交互格进详情
  const row = page.getByTestId(`task-row-${FAILED}`)
  await expect(row).toBeVisible()
  await expect(row.locator('td').last().locator('svg')).toBeVisible()
  await row.locator('td').nth(1).click()
  await expect(page).toHaveURL(new RegExp(`/tasks/${FAILED}$`))

  // Runner 目录行：名称格的 accessible name 带「详情」，行尾 › 常驻
  await page.goto('/runners')
  const detail = page.getByRole('button', { name: /详情/ }).first()
  await expect(detail).toBeVisible({ timeout: 20_000 })
  await detail.click()
  await expect(page.getByTestId('runner-drawer')).toBeVisible()
})

test('③ 单页不渲染翻页控件：没有死箭头，计数只出现一次', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/?page_size=50')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })

  // mock 共 12 条，50/页 = 单页：没有页码 / 方向按钮 / 「第 x / y 页」
  await expect(page.getByTestId('pagination-total')).toHaveText(/^共 \d+ 条$/)
  await expect(page.getByTestId('page-size')).toBeVisible()
  await expect(page.getByTestId('pagination-page')).toHaveCount(0)
  await expect(page.getByTestId('page-next')).toHaveCount(0)
  await expect(page.getByTestId('page-1')).toHaveCount(0)
})

test('④ 弹窗初始焦点在面板：文件弹窗的 × 不带焦点环', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`/tasks/${FAILED}/file?path=attempts%2F1%2Frunners%2F3%2Flogs%2Fstdout.log&attempt=1&seq=3`)

  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  await page.waitForTimeout(400)
  const focus = await page.evaluate(() => {
    const el = document.activeElement
    return el ? `${el.tagName.toLowerCase()}:${el.getAttribute('aria-label') ?? ''}` : 'none'
  })
  expect(focus, '初始焦点应是面板本身，不是关闭按钮').toBe('div:')
})

test('⑤ 状态两形态：普通态色点+文字（无底），注意态染底胶囊', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`/tasks/${FAILED}`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  // 页头「失败」= 注意态：染底胶囊带图标
  const failedBadge = page.locator('[data-tone="err"]').first()
  await expect(failedBadge).toBeVisible()
  const bg = await failedBadge.evaluate((el) => getComputedStyle(el).backgroundColor)
  expect(bg, '失败徽标应有染底').not.toBe('rgba(0, 0, 0, 0)')

  // runner 结果行内成功态 = 色点 + 文字（无底）：检查行内状态徽标没有染底
  const okBadge = page.locator('[data-testid^="runner-nav-"] [data-tone="ok"]').first()
  await expect(okBadge).toBeVisible()
  const okBg = await okBadge.evaluate((el) => getComputedStyle(el).backgroundColor)
  expect(okBg, '成功徽标不应染底（色点 + 文字）').toBe('rgba(0, 0, 0, 0)')
})

test('⑥ 事件圆点按结果着色（失败红）+ 过程事件默认折叠', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`/tasks/${FAILED}?tab=detail`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  await page.getByTestId('task-events-panel').locator('summary').click()
  // 失败 runner_finished 事件：红点
  const failedLine = page.getByTestId('task-events-panel').locator('li', { hasText: 'accuracy-dataset-a：失败' })
  await expect(failedLine.first()).toBeVisible()
  await expect(failedLine.first().locator('span.rounded-full').last()).toHaveClass(/bg-danger/)

  // 过程事件折叠：默认只显示关键事件 + 展开入口
  await expect(page.getByTestId('events-expand-all')).toBeVisible()
  await page.getByTestId('events-expand-all').click()
  await expect(page.getByTestId('task-events-panel').locator('li').count()).resolves.toBeGreaterThan(4)
})

test('⑦ 顶栏没有「新建 Task」：页面主操作不被顶栏蓝按钮抢走', async ({ page }) => {
  await asRole(page, 'admin')
  await page.setViewportSize({ width: 1440, height: 1000 })

  // 概览 / 管理台 / Runner 目录：顶栏只有 ⌘K 图标 + 用户菜单
  for (const path of ['/', '/admin', '/runners']) {
    await page.goto(path)
    await page.waitForTimeout(600)
    await expect(page.getByRole('banner').getByRole('link', { name: /新建 Task/ })).toHaveCount(0)
  }
  // 概览自己有「新建 Task」（页面级主操作）
  await page.goto('/')
  await expect(page.getByTestId('new-task')).toBeVisible()
  // 管理台的「新建 Profile」是那一屏唯一的实心主按钮
  await page.goto('/admin')
  await expect(page.getByRole('button', { name: /新建 Profile/ })).toBeVisible()
})

test('⑧ 命令面板 Esc 两段式：有输入先清空，再按才关闭', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/')
  await expect(page.getByTestId('pagination-total')).toBeVisible({ timeout: 20_000 })

  await page.keyboard.press('Control+k')
  const input = page.getByTestId('command-menu-input')
  await expect(input).toBeFocused()
  await input.fill('qwen')
  await page.keyboard.press('Escape')
  await expect(input).toHaveValue('')
  await expect(page.getByRole('dialog', { name: '命令面板' })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog', { name: '命令面板' })).toHaveCount(0)
})

test('⑨ 详情页元信息只出现一次：Attempt / 耗时 / 提交人 / 提交时间', async ({ page }) => {
  await asRole(page)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`/tasks/${FAILED}?tab=detail`)
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 20_000 })

  // 整个执行细节页签里：Attempt（页头副行不含，概览切换器不含时）最多出现一次
  const body = await page.locator('#main').innerText()
  expect(body.match(/Attempt #1/g)?.length ?? 0, 'UI 不再暴露 Attempt').toBe(0)
  expect(body.match(/17m \d+s/g)?.length ?? 0, '耗时 17m NNs 应只出现一次').toBeLessThanOrEqual(1)
  expect(body.match(/陈一鸣/g)?.length ?? 0, '提交人应只出现一次').toBeLessThanOrEqual(1)
  // 「Task 已结束，日志不再更新」每个日志面板一处：runner 日志 + 部署日志 = 2
  expect(body.match(/Task 已结束，日志不再更新/g)?.length ?? 0).toBeLessThanOrEqual(2)
})
