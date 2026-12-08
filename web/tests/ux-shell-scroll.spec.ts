import { expect, test, type Page } from '@playwright/test'

/**
 * #261：外壳容器必须**滚不动**。
 *
 * `sidebar-wrapper` / `sidebar-inset` 用 `overflow-hidden` 时仍是滚动容器（只是不让用户滚），
 * 页面里任何 `scrollIntoView()`（加 Runner、跳字段、错误摘要）都会把它们一起滚走——整个 `main`
 * 被顶到负坐标：底部露出大片空白、sticky 的「提交检查」被裁到视口外，极端情况点不到「提交 Task」。
 * 现在两层都是 `overflow-clip`（不创建滚动容器），`main` 是全页唯一的滚动容器；这条用例把它钉死。
 *
 * 全部跑 mock（`VITE_USE_MOCK` 默认 1，见 playwright.config.ts），不连真后端。
 */

test.describe.configure({ mode: 'serial' })

/** 打开提交页并等 Runner 目录到位（否则提交按钮一直被 catalogLoading 拦住） */
async function openSubmit(page: Page): Promise<void> {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/submit')
  await expect(page.getByLabel('runner 1 Runner')).toContainText('aisbench', { timeout: 15_000 })
}

type ShellGeometry = {
  vh: number
  insetScrollTop: number
  wrapperScrollTop: number
  mainTop: number
  mainBottom: number
  footerTop: number
  footerHeight: number
  submitTop: number
  submitBottom: number
  blankBelowMain: number
  detailsOpen: boolean | null
}

function measure(page: Page): Promise<ShellGeometry> {
  return page.evaluate(() => {
    const inset = document.querySelector('[data-slot="sidebar-inset"]') as HTMLElement
    const wrapper = document.querySelector('[data-slot="sidebar-wrapper"]') as HTMLElement
    const main = document.getElementById('main') as HTMLElement
    const footer = document.querySelector('[data-testid="submit-footer"]') as HTMLElement
    const submit = document.querySelector('[data-testid="submit-task"]') as HTMLElement
    const mainRect = main.getBoundingClientRect()
    const footerRect = footer.getBoundingClientRect()
    const submitRect = submit.getBoundingClientRect()
    const details = footer.querySelector('details')
    return {
      vh: window.innerHeight,
      insetScrollTop: Math.round(inset.scrollTop),
      wrapperScrollTop: Math.round(wrapper.scrollTop),
      mainTop: Math.round(mainRect.top),
      mainBottom: Math.round(mainRect.bottom),
      footerTop: Math.round(footerRect.top),
      footerHeight: Math.round(footerRect.height),
      submitTop: Math.round(submitRect.top),
      submitBottom: Math.round(submitRect.bottom),
      blankBelowMain: Math.round(window.innerHeight - mainRect.bottom),
      detailsOpen: details ? details.open : null,
    }
  })
}

test('① 连续加 Runner 后外壳不位移，提交区完整可见（#261）', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await openSubmit(page)

  const before = await measure(page)
  expect(before.insetScrollTop, '初始外壳不该有滚动位移').toBe(0)
  expect(before.wrapperScrollTop, '初始外壳不该有滚动位移').toBe(0)

  // addRunner 里的 row.scrollIntoView({block:'center'}) 正是把外壳顶走的那个动作
  for (let i = 0; i < 5; i += 1) {
    await page.getByTestId('add-runner').click()
    await page.waitForTimeout(250)
  }
  await page.waitForTimeout(500) // smooth 滚动落定

  const after = await measure(page)
  expect(after.insetScrollTop, 'sidebar-inset 被 scrollIntoView 滚走了').toBe(0)
  expect(after.wrapperScrollTop, 'sidebar-wrapper 被 scrollIntoView 滚走了').toBe(0)
  expect(after.mainTop, 'main 必须仍贴在页头下方，不能被顶到负坐标').toBe(before.mainTop)
  expect(after.blankBelowMain, '外壳下方不该露出空白画布').toBeLessThanOrEqual(0)

  // 提交检查区：整块在视口内（xl 两列时贴 main 顶部 sticky），提交按钮点得到
  expect(after.footerTop, '提交检查区顶部被裁到视口外').toBeGreaterThanOrEqual(after.mainTop)
  expect(after.submitTop).toBeGreaterThanOrEqual(0)
  expect(after.submitBottom, '提交按钮掉出视口').toBeLessThanOrEqual(after.vh)

  // 滚到底 / 滚到中间，sticky 的提交区都还在
  for (const position of ['bottom', 'middle'] as const) {
    await page.evaluate((where) => {
      const main = document.getElementById('main') as HTMLElement
      main.scrollTop = where === 'bottom' ? main.scrollHeight : Math.round((main.scrollHeight - main.clientHeight) / 2)
    }, position)
    await page.waitForTimeout(300)
    const scrolled = await measure(page)
    expect(scrolled.insetScrollTop, `${position}：外壳不该位移`).toBe(0)
    expect(scrolled.mainTop, `${position}：main 位置不变`).toBe(before.mainTop)
    expect(scrolled.submitTop, `${position}：提交按钮在视口内`).toBeGreaterThanOrEqual(0)
    expect(scrolled.submitBottom, `${position}：提交按钮在视口内`).toBeLessThanOrEqual(scrolled.vh)
  }
})

test('② 窄屏提交区是紧凑动作条，检查明细折叠但可达（#261）', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await openSubmit(page)

  for (let i = 0; i < 3; i += 1) {
    await page.getByTestId('add-runner').click()
    await page.waitForTimeout(250)
  }
  await page.evaluate(() => {
    const main = document.getElementById('main') as HTMLElement
    main.scrollTop = Math.round((main.scrollHeight - main.clientHeight) / 2)
  })
  await page.waitForTimeout(300)

  const narrow = await measure(page)
  expect(narrow.insetScrollTop).toBe(0)
  expect(narrow.wrapperScrollTop).toBe(0)
  expect(narrow.blankBelowMain, '窄屏外壳下方不该露出空白').toBeLessThanOrEqual(0)
  // 收成动作条之前是 330px（占 844 视口的 39%），会把 Runner 输入框整个盖住
  expect(narrow.footerHeight / narrow.vh, '贴底提交区不该再盖掉三分之一视口').toBeLessThan(0.2)
  expect(narrow.detailsOpen, '明细默认折叠').toBe(false)
  expect(narrow.submitBottom).toBeLessThanOrEqual(narrow.vh)

  // 折叠 ≠ 隐藏：点开能拿到三项检查
  await page.getByTestId('submit-footer').locator('summary').click()
  await expect(page.getByTestId('submit-check-service')).toBeVisible()
  await expect(page.getByTestId('submit-check-runners')).toBeVisible()
  await expect(page.getByTestId('submit-check-validate')).toBeVisible()

  const expanded = await measure(page)
  expect(expanded.detailsOpen).toBe(true)
  expect(expanded.submitBottom, '展开明细后提交按钮仍要在视口内').toBeLessThanOrEqual(expanded.vh)
})
