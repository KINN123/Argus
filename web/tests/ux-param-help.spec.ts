import { expect, test } from '@playwright/test'

/**
 * 参数说明面板的触发方式（用户 2026-12-08：悬停即开）。
 *
 * 面板底层是**受控 Popover**：Radix Tooltip 对 touch 是忽略的（pointermove 直接 return、
 * pointerdown / click 又会关掉），触屏上根本打不开；它还会在触发器失焦 / 祖先滚动时关闭，
 * 说明里的链接键盘 Tab 不过去。所以这里只额外加「鼠标悬停 / 键盘聚焦即开」，
 * 点击开合原样保留——触屏与键盘都还能用。
 */
test.describe.configure({ mode: 'serial' })

async function openStructured(page: import('@playwright/test').Page) {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/submit')
  await expect(page.getByLabel('runner 1 Runner')).toContainText('aisbench', { timeout: 15_000 })
  await page.locator('[data-testid="runner-row-1"]').getByRole('button', { name: '结构化' }).click()
  await expect(page.getByRole('button', { name: '查看参数 dataset 说明' })).toBeVisible({ timeout: 15_000 })
}

test('① 鼠标悬停即开，移进面板保持打开，移开关闭', async ({ page }) => {
  await openStructured(page)
  const trigger = page.getByRole('button', { name: '查看参数 dataset 说明' })
  const panel = page.getByTestId('param-help-popover')

  await trigger.hover()
  await expect(panel).toBeVisible()

  // 指针移进面板：不能被 150ms 的关闭宽限关掉（读长文 / 复制 / 点链接都来得及）
  const box = (await panel.boundingBox())!
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
  await page.waitForTimeout(400)
  await expect(panel).toBeVisible()

  // 移开：关闭
  await page.mouse.move(5, 5)
  await expect(panel).toBeHidden()
})

test('② 点击也能打开（触屏 / 键盘路径），Esc 关闭', async ({ page }) => {
  await openStructured(page)
  const trigger = page.getByRole('button', { name: '查看参数 dataset 说明' })
  const panel = page.getByTestId('param-help-popover')

  // Radix Tooltip 的 pointerdown / click 会关掉面板——触屏上等于打不开
  await trigger.click()
  await expect(panel).toBeVisible()
  await expect(panel).toContainText('数据集在容器内的绝对路径')

  // 点击打开 = 钉住：鼠标移开也不关（悬停打开的才会在移开时关）
  await page.mouse.move(5, 5)
  await page.waitForTimeout(400)
  await expect(panel).toBeVisible()

  // 再点一次才关
  await trigger.click()
  await expect(panel).toBeHidden()

  // 键盘：聚焦即开，Esc 关（先移开焦点并等关闭后的还焦点窗口过去）
  await trigger.blur()
  await page.waitForTimeout(400)
  await trigger.focus()
  await expect(panel).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(panel).toBeHidden()
})
