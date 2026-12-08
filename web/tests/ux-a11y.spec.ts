import { expect, test } from '@playwright/test'

/**
 * 可达性 / 深链回归（B6 / B7 / B9 / C1 / C3 / C4）：
 *  ④ 弹窗焦点陷阱：Tab 不进背景、Esc 后焦点回到触发按钮；
 *  ⑤ 结果 / 执行细节页签有 role=tabpanel，且 id / aria-controls / aria-labelledby 配对；
 *  ⑥ `/runs?q=` 直接生效，改筛选写回 URL；
 *  ⑦ `/testers?open=` 直接打开抽屉，关闭后去掉参数；
 *  ⑧ 900px 宽时右栏收起，但事件流在主内容底部仍可展开查看；
 *  C3 Task 行有可见的「查看」按钮作为键盘入口。
 */

test.describe.configure({ mode: 'serial' })

test('④ 弹窗焦点陷阱：Tab 不进背景，Esc 关闭后焦点回到触发按钮', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0005')

  const trigger = page.getByTestId('cancel-task')
  await expect(trigger).toBeVisible({ timeout: 20_000 })
  await trigger.click()

  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  await expect(dialog).toContainText('取消这个 Task？')
  // P2：模态语义必须出现在 DOM 上（不能被透传属性盖掉）
  await expect(dialog).toHaveAttribute('aria-modal', 'true')

  // 打开后焦点落在弹窗内
  expect(
    await page.evaluate(() => Boolean(document.activeElement?.closest('[role="dialog"]'))),
    '打开弹窗后焦点应在弹窗内',
  ).toBe(true)

  // 连按 Tab：焦点始终不能跑到背景里
  for (let step = 1; step <= 8; step += 1) {
    await page.keyboard.press('Tab')
    const inside = await page.evaluate(() => Boolean(document.activeElement?.closest('[role="dialog"]')))
    expect(inside, `第 ${step} 次 Tab 后焦点仍应在弹窗内`).toBe(true)
  }

  // Esc 关闭 → 焦点归还给触发按钮
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
  await expect(trigger).toBeFocused()
})

test('⑤ 当前 Runner 工作视图：role=tabpanel 且 id 与页签互相指向', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0003')
  const logTab = page.getByRole('tab', { name: '日志', exact: true })
  await expect(logTab).toBeVisible({ timeout: 20_000 })
  await expect(page.getByRole('tabpanel')).toHaveCount(1)
  const panel = page.getByRole('tabpanel')
  const tabId = await logTab.getAttribute('id')
  const panelId = await panel.getAttribute('id')
  expect(tabId).toBeTruthy()
  expect(panelId).toBeTruthy()
  await expect(logTab).toHaveAttribute('aria-controls', panelId!)
  await expect(panel).toHaveAttribute('aria-labelledby', tabId!)

  const resultTab = page.getByRole('tab', { name: '结果', exact: true })
  expect(await resultTab.getAttribute('aria-controls')).toBeNull()
  await resultTab.click()
  await expect(page.getByRole('tabpanel')).toHaveCount(1)
  await expect(page.getByRole('tabpanel')).toContainText('没有结果文件')
  await expect(resultTab).toHaveAttribute('aria-controls', (await page.getByRole('tabpanel').getAttribute('id'))!)
  expect(await logTab.getAttribute('aria-controls')).toBeNull()
})

test('⑥ /runs?q= 只在本页内查找，改关键字会写回 URL', async ({ page }) => {
  // 列表已经是真分页（D-61）：q 不跨页、不改 total，只在当前页的条目里找
  await page.goto('/?page_size=50&q=qwen3-8b-nightly')
  await expect(page.getByText('全部 Task')).toBeVisible()

  const search = page.getByLabel('搜索名称 / ID')
  await expect(search).toHaveValue('qwen3-8b-nightly')

  const rows = page.getByTestId('data-table').locator('tbody tr')
  await expect(rows).toHaveCount(1)
  await expect(rows.first()).toContainText('qwen3-8b-nightly')
  // 明确标注"页内查找，不跨页"
  await expect(page.getByText(/页内查找，不跨页/)).toBeVisible()

  // 改关键字 → URL 跟着变，结果也跟着变
  await search.fill('daily')
  await expect(page).toHaveURL(/[?&]q=daily/)
  await expect(rows.first()).toContainText('qwen3-32b-daily')
  await expect(page.getByText('qwen3-8b-nightly')).toHaveCount(0)
})

test('⑦ /testers?open= 直接打开抽屉，关闭后 URL 去掉该参数', async ({ page }) => {
  await page.goto('/testers?open=aisbench-perf')

  const drawer = page.getByRole('dialog')
  await expect(drawer).toBeVisible({ timeout: 20_000 })
  await expect(drawer).toContainText('性能压测')

  await drawer.getByRole('button', { name: '关闭' }).click()
  await expect(drawer).toBeHidden()
  await expect(page).not.toHaveURL(/open=/)
})

test('⑨ 抽屉焦点陷阱：Tab 不进背景，Esc 关闭后焦点回到触发按钮', async ({ page }) => {
  // 抽屉以前是手写 portal：只有 role=dialog + document 级 Esc，没有陷阱 / 初始焦点 / 焦点恢复，
  // 背景也没设 inert——键盘用户 Tab 会走完整张背景页，关闭后焦点掉回 <body>。现在底层是 Radix Dialog。
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/runners')

  const trigger = page.getByRole('button', { name: /查看 .* 详情/ }).first()
  await expect(trigger).toBeVisible({ timeout: 20_000 })
  // 打开后背景会被 aria-hidden，getByRole 就再也解析不到它了——先拿句柄
  const triggerHandle = await trigger.elementHandle()
  await trigger.click()

  const drawer = page.getByRole('dialog')
  await expect(drawer).toBeVisible()
  // Radix 不设 aria-modal，而是把对话框之外的元素整体 aria-hidden（hideOthers，标在顶层元素上）——
  // 背景对读屏不可达，比声明式 aria-modal 更可靠
  expect(
    await triggerHandle!.evaluate((el) => Boolean(el.closest('[aria-hidden="true"]'))),
    '抽屉打开时背景（含触发按钮）应被 aria-hidden',
  ).toBe(true)

  expect(
    await page.evaluate(() => Boolean(document.activeElement?.closest('[role="dialog"]'))),
    '打开抽屉后焦点应在抽屉内',
  ).toBe(true)

  for (let step = 1; step <= 8; step += 1) {
    await page.keyboard.press('Tab')
    const inside = await page.evaluate(() => Boolean(document.activeElement?.closest('[role="dialog"]')))
    expect(inside, `第 ${step} 次 Tab 后焦点仍应在抽屉内`).toBe(true)
  }

  await page.keyboard.press('Escape')
  await expect(drawer).toBeHidden()
  await expect(trigger).toBeFocused()
})

test('⑩ 跳到主内容：焦点真的落在 <main> 上（不是只移动顺序焦点起点）', async ({ page }) => {
  await page.goto('/')
  const skip = page.getByRole('link', { name: '跳到主内容' })
  await skip.focus()
  await page.keyboard.press('Enter')

  // <main> 没有 tabIndex 时，浏览器只移动"顺序焦点起点"，activeElement 还是 body——
  // 下一次 Tab 又回到侧栏，跳链等于没跳
  await expect
    .poll(async () => page.evaluate(() => document.activeElement?.id ?? ''), { message: '焦点应落在 #main' })
    .toBe('main')
})

test('⑪ 键盘打开弹窗：面板上的初始焦点看得见（有焦点环）', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0005')

  const trigger = page.getByTestId('cancel-task')
  await expect(trigger).toBeVisible({ timeout: 20_000 })
  await trigger.focus()
  await page.keyboard.press('Enter') // 键盘打开 → 后续的程序化焦点匹配 :focus-visible
  await expect(page.getByRole('dialog')).toBeVisible()

  const outline = await page.evaluate(() => {
    const el = document.activeElement
    return el ? getComputedStyle(el).outlineStyle : 'none'
  })
  // 面板以前带 outline-none：键盘用户开弹窗看不到任何焦点指示
  expect(outline, '初始焦点（面板）应有可见的焦点环').not.toBe('none')
})

test('⑫ 字段级错误与控件关联：aria-describedby 指向错误文案', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'admin'))
  await page.goto('/admin')
  await page.getByRole('tab', { name: /共享挂载/ }).click()
  await page.getByTestId('new-mount').click()
  await page.getByTestId('mount-name').fill('bad')
  await page.getByTestId('mount-path').fill('models') // 没有 / 开头 → 字段级错误
  await page.getByTestId('mount-claim').fill('bad-pvc')
  await page.getByTestId('save-mount').click()

  const pathInput = page.getByTestId('mount-path')
  await expect(pathInput).toHaveAttribute('aria-invalid', 'true')
  // 以前只有 aria-invalid：读屏用户 Tab 到这个字段只听到"invalid entry"，听不到原因
  const describedBy = await pathInput.getAttribute('aria-describedby')
  expect(describedBy, '出错字段应通过 aria-describedby 关联错误文案').toBeTruthy()
  const message = await page.evaluate((id) => document.getElementById(id!)?.textContent ?? '', describedBy!.split(' ').pop())
  expect(message).toContain('路径必须以 / 开头')
})

test('⑧ 900px 宽：没有右栏了，事件流在「执行细节」页签里照样可达', async ({ page }) => {
  await page.setViewportSize({ width: 900, height: 900 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0003')

  // 右栏只在概览页存在：Run 详情页压根没有 aside[aria-label="辅助信息"]
  await expect(page.locator('aside[aria-label="辅助信息"]')).toHaveCount(0)

  const panel = page.getByTestId('task-events-panel')
  await expect(panel).toBeVisible({ timeout: 20_000 })
  await expect(panel).toContainText(/共 \d+ 条/)
})

test('C3 runner 时间线节点可聚焦并用键盘打开 runner 日志面板', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/tasks/t-20261105-0003')
  const node = page.getByTestId('runner-nav-2')
  await expect(node).toBeVisible({ timeout: 20_000 })
  await node.focus()
  expect(await node.evaluate((el) => el === document.activeElement)).toBe(true)
  await page.keyboard.press('Enter')
  await expect(node).toHaveAttribute('aria-current', 'true')
  await page.getByRole('tab', { name: '日志', exact: true }).click()
  await expect(page.getByRole('log').first()).toBeVisible()
})

test('⑬ 抽屉开着时 Ctrl/⌘+K 不叠一层（CommandMenu 的模态守卫）', async ({ page }) => {
  // CommandMenu 用 `[role="dialog"][aria-modal="true"]` 判断"已有别的模态开着"；
  // Radix 1.3.1 自己不设 aria-modal，抽屉必须显式写上，否则 Ctrl+K 会叠在抽屉上再开一层。
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/runners')

  const trigger = page.getByRole('button', { name: /查看 .* 详情/ }).first()
  await expect(trigger).toBeVisible({ timeout: 20_000 })
  await trigger.click()

  const drawer = page.getByRole('dialog')
  await expect(drawer).toBeVisible()
  await expect(drawer).toHaveAttribute('aria-modal', 'true')

  await page.keyboard.press('ControlOrMeta+k')
  await page.waitForTimeout(400)
  await expect(page.getByRole('dialog')).toHaveCount(1)
})
