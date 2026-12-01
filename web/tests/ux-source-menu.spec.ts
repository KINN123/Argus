import { expect, test } from '@playwright/test'

/**
 * 提交页服务来源与用户菜单的收口（2026-12-01 用户反馈批次）：
 *  ① #163 「平台部署」下拉不再混入 exist-deploy——「已有服务」有自己的卡片，同一个东西不出现两层；
 *  ② #162 Runner 下拉选项不带版本号（每个 name 只回最新版本，D-60），版本号挪到选中后的说明行；
 *  ③ #161 用户菜单的「登出」改为「刷新登录状态」（dev 部署没有 /auth/logout，登出必然失败）。
 */

test('① #163 平台部署下拉不含 exist-deploy；已有服务卡片仍由它承载', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/submit')

  const select = page.getByTestId('deploy-runner')
  await expect(select).toBeVisible({ timeout: 20_000 })
  // 等目录到达（默认选中 genet-deploy）
  await expect(select).toHaveValue('genet-deploy', { timeout: 20_000 })

  const optionTexts = await select.locator('option').allTextContents()
  expect(optionTexts.some((t) => t.includes('exist-deploy'))).toBe(false)
  expect(optionTexts.some((t) => t.includes('已有服务'))).toBe(false)
  expect(optionTexts.some((t) => t.includes('genet-deploy'))).toBe(true)
  expect(optionTexts.some((t) => t.includes('mock-deploy'))).toBe(true)

  // 切到「已有服务」：仍由 exist-deploy 承载（说明文字已收口，用动作按钮 + 参数表单作形态证据）
  await page.getByTestId('source-mode').getByRole('button', { name: /已有服务/ }).click()
  await expect(page.getByTestId('service-exist-runner').getByTestId('deploy-runner-detail')).toBeVisible()
  await expect(page.getByTestId('deploy-input-url')).toBeVisible()

  // 切回平台部署：恢复上次的 genet-deploy，不会落到 exist-deploy
  await page.getByTestId('source-mode').getByRole('button', { name: /平台部署/ }).click()
  await expect(select).toHaveValue('genet-deploy')
})

test('② #162 Runner 下拉选项不带版本号，版本在说明行', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/submit')

  // 平台部署下拉
  const deploySelect = page.getByTestId('deploy-runner')
  await expect(deploySelect).toBeVisible({ timeout: 20_000 })
  await expect(deploySelect).toHaveValue('genet-deploy', { timeout: 20_000 })
  for (const text of await deploySelect.locator('option').allTextContents()) {
    expect(text).not.toMatch(/\sv\d+\.\d+/)
  }
  await expect(page.getByTestId('deploy-runner-version')).toContainText(/^v\d+\.\d+/)

  // 测试 Runner 下拉（第一行默认有一条草稿）
  const runnerSelect = page.getByRole('combobox', { name: 'runner 1 Runner' })
  await expect(runnerSelect).toBeVisible({ timeout: 20_000 })
  const runnerOptions = await runnerSelect.locator('option').allTextContents()
  expect(runnerOptions.length).toBeGreaterThan(1)
  for (const text of runnerOptions) {
    expect(text).not.toMatch(/\sv\d+\.\d+/)
  }
  // 选中后说明行带版本
  const first = runnerOptions.find((t) => t && !t.includes('（还没有'))
  if (first) {
    await runnerSelect.selectOption({ label: first })
    await expect(page.getByTestId('runner-version-1')).toContainText(`${first} v`)
  }
})

test('③ #161 用户菜单是「刷新登录状态」，不是「登出」', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/runs')

  await page.getByRole('button', { name: '账号与角色' }).click()
  const menu = page.getByRole('menu')
  await expect(menu).toBeVisible()
  await expect(menu.getByRole('menuitem', { name: /登出/ })).toHaveCount(0)
  const refresh = menu.getByRole('menuitem', { name: /刷新登录状态/ })
  await expect(refresh).toBeVisible()

  // mock 模式是 OIDC 形态（有 /me + csrf）：点击后拉 /me，toast 回显身份
  await refresh.click()
  await expect(page.getByText('登录状态已刷新')).toBeVisible({ timeout: 10_000 })
})
