import { expect, test } from '@playwright/test'

/**
 * 部署 YAML 库（D-89 / 07 §5.8）。
 *
 * 覆盖：
 *  ① 列表按序号展示五列 + 版本徽标；搜索按模型/框架/UCM/机型过滤；
 *  ② operator 新建条目（必填校验拦在本地、不发请求）→ 出现 v1；
 *  ③ 追加版本 → v2，v1 原文不变（版本追加式不可变）；
 *  ④ 抽屉里「用此 YAML 提交 Task」跳到提交页并预填 deploy.input；
 *  ⑤ 归档要二次确认，归档后列表不再有它；
 *  ⑥ viewer 可读，但所有写按钮置灰且不发请求。
 */

test.describe.configure({ mode: 'serial' })

const V1 = 'service:\n  role: engine\n  type: ClusterIP\n  port: 80\n'
const V2 = 'service:\n  role: engine\n  type: ClusterIP\n  port: 8080\n'

/** 记录写请求：验证「前端校验拦截 / viewer 置灰」时不发请求 */
async function spyWrites(page: import('@playwright/test').Page) {
  await page.evaluate(() => {
    const w = window as unknown as { __deployYamlWrites: string[] }
    w.__deployYamlWrites = []
  })
  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as {
      mockApi: Record<string, (a?: unknown, b?: unknown) => Promise<unknown>>
    }
    const w = window as unknown as { __deployYamlWrites: string[] }
    const record = (name: string) => {
      const original = mod.mockApi[name] as (a?: unknown, b?: unknown) => Promise<unknown>
      mod.mockApi[name] = (a?: unknown, b?: unknown) => {
        w.__deployYamlWrites.push(name)
        return original.call(mod.mockApi, a, b)
      }
    }
    for (const name of ['createDeployYaml', 'updateDeployYaml', 'createDeployYamlVersion', 'archiveDeployYaml']) {
      record(name)
    }
  })
}

function writes(page: import('@playwright/test').Page) {
  return page.evaluate(() => (window as unknown as { __deployYamlWrites: string[] }).__deployYamlWrites)
}

/** 往 CodeMirror 编辑器里填文本（它不是 textarea） */
async function fillYaml(page: import('@playwright/test').Page, testId: string, text: string) {
  const editor = page.getByTestId(testId).locator('.cm-content')
  await editor.click()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.insertText(text)
}

test('① 列表五列 + 版本徽标 + 搜索过滤', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/deploy-yamls')

  const row = page.getByTestId('deploy-yaml-row').first()
  await expect(row).toBeVisible({ timeout: 20_000 })
  // 五列 + 版本徽标（mock 种子：GLM5.3 / vllm-ascend / v0.20.0 / A2 双机混部 / v1）
  await expect(row).toContainText('GLM5.3')
  await expect(row).toContainText('vllm-ascend')
  await expect(row).toContainText('v0.20.0')
  await expect(row).toContainText('A2 双机混部')
  await expect(row.getByTestId('deploy-yaml-version')).toHaveText('v1')

  const search = page.getByLabel('搜索部署 YAML 条目')
  await search.fill('不存在的模型')
  await expect(page.getByTestId('deploy-yaml-row')).toHaveCount(0)
  await search.fill('vllm-ascend')
  await expect(page.getByTestId('deploy-yaml-row')).toHaveCount(1)
})

test('②③ 新建条目 → 追加版本（v1 原文不变）', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/deploy-yamls')
  await expect(page.getByTestId('deploy-yaml-row').first()).toBeVisible({ timeout: 20_000 })
  await spyWrites(page)

  // 空表单：字段级红字 + yaml 必填，且不发请求
  await page.getByTestId('deploy-yaml-create').click()
  await page.getByTestId('deploy-yaml-create-save').click()
  await expect(page.getByText('必填').first()).toBeVisible()
  expect(await writes(page)).toEqual([])

  // 填齐 → 保存 → 列表出现新条目（v1）
  await page.getByTestId('deploy-yaml-create-model').fill('Qwen3-32B')
  await page.getByTestId('deploy-yaml-create-framework').fill('vllm-ascend')
  await page.getByTestId('deploy-yaml-create-ucm').fill('v0.21.0')
  await page.getByTestId('deploy-yaml-create-machine_type').fill('A2 单机 8 卡')
  await fillYaml(page, 'deploy-yaml-create-yaml', V1)
  await page.getByTestId('deploy-yaml-create-save').click()
  await expect(page.getByTestId('deploy-yaml-create-save')).toHaveCount(0)

  const created = page.getByTestId('deploy-yaml-row').filter({ hasText: 'Qwen3-32B' })
  await expect(created).toHaveCount(1)
  await expect(created.getByTestId('deploy-yaml-version')).toHaveText('v1')

  // 追加 v2
  await created.getByRole('button', { name: '新增版本' }).click()
  await fillYaml(page, 'deploy-yaml-version-yaml', V2)
  await page.getByTestId('deploy-yaml-version-note').fill('换端口')
  await page.getByTestId('deploy-yaml-version-save').click()
  await expect(page.getByTestId('deploy-yaml-version-save')).toHaveCount(0)
  await expect(created.getByTestId('deploy-yaml-version')).toHaveText('v2')
  await expect(created).toContainText('共 2 版')

  // 抽屉：默认最新版 v2；切回 v1 仍是原原文（不可变）
  await created.getByRole('button', { name: /查看 .* 的部署 yaml/ }).click()
  const drawer = page.getByRole('dialog')
  await expect(drawer.getByTestId('deploy-yaml-view')).toContainText('port: 8080')
  await drawer.getByTestId('deploy-yaml-version-picker').getByRole('button', { name: 'v1' }).click()
  await expect(drawer.getByTestId('deploy-yaml-view')).toContainText('port: 80')
  await expect(drawer.getByTestId('deploy-yaml-view')).not.toContainText('port: 8080')
})

test('④ 抽屉「用此 YAML 提交 Task」跳提交页并预填 deploy.input', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/deploy-yamls')
  await expect(page.getByTestId('deploy-yaml-row').first()).toBeVisible({ timeout: 20_000 })
  await page.getByTestId('deploy-yaml-row').first().getByRole('button', { name: /查看 .* 的部署 yaml/ }).click()
  await page.getByTestId('deploy-yaml-submit-task').click()

  await expect(page).toHaveURL(/\/submit\?deploy_yaml_entry=/)
  // 提交页的 deploy YAML 编辑器被预填（mock 种子的 v1）
  await expect(page.getByLabel('部署描述 YAML')).toContainText('role: engine', { timeout: 20_000 })
})

test('⑤ 归档要二次确认，归档后列表不再有它', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/deploy-yamls')
  await expect(page.getByTestId('deploy-yaml-row').first()).toBeVisible({ timeout: 20_000 })

  const first = page.getByTestId('deploy-yaml-row').first()
  const model = (await first.locator('td').nth(1).innerText()).trim()
  await first.getByRole('button', { name: '归档' }).click()
  await expect(page.getByTestId('deploy-yaml-archive-confirm')).toBeVisible()
  await page.getByTestId('deploy-yaml-archive-confirm').click()
  await expect(page.getByTestId('deploy-yaml-row').filter({ hasText: model })).toHaveCount(0)
})

test('⑥ viewer 只读：能看能开抽屉，写按钮全部置灰且不发请求', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'viewer'))
  await page.goto('/deploy-yamls')
  await expect(page.getByTestId('deploy-yaml-row').first()).toBeVisible({ timeout: 20_000 })
  await spyWrites(page)

  await expect(page.getByTestId('deploy-yaml-create')).toBeDisabled()
  const row = page.getByTestId('deploy-yaml-row').first()
  for (const name of ['新增版本', '编辑', '归档']) {
    await expect(row.getByRole('button', { name })).toBeDisabled()
  }

  // 读路径照常：抽屉能开、yaml 能看
  await row.getByRole('button', { name: /查看 .* 的部署 yaml/ }).click()
  await expect(page.getByTestId('deploy-yaml-view')).toContainText('role: engine')
  expect(await writes(page)).toEqual([])
})
