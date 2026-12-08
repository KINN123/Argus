import { expect, test } from '@playwright/test'

/**
 * D-79/D-80/D-81 的提交页回归：
 *  ① 「已有服务」不再是一组静态三元组，而是内置 `exist-deploy` 的参数表单——
 *     url 必填、model_path 有 `enum_source: model_catalog` → 联想输入框（输入即过滤，也可手填）；
 *  ② `mock-deploy` 是 exist-deploy 的预设条目：选中即零输入，不出现 JSONL 编辑器。
 */
test.describe.configure({ mode: 'serial' })

test.beforeEach(async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
})

test('① 已有服务 = exist-deploy 参数表单：url 必填 + 模型路径联想 + 手填', async ({ page }) => {
  await page.goto('/submit')
  await page.getByTestId('source-mode').getByRole('button', { name: '已有服务' }).click()

  // 由内置 exist-deploy 承载：说明文字已按「提交页文字太多」收口（用户裁决 2026-12-01），
  // 这里用形态证据断言——动作按钮在、url 参数表单在
  await expect(page.getByTestId('service-exist-runner').getByTestId('deploy-runner-detail')).toBeVisible()
  const url = page.getByTestId('deploy-input-url')
  await expect(url).toBeVisible()
  await url.fill('http://10.0.0.99:8000/v1')

  // 联想输入框：聚焦即列出 /models 的候选（mock 给了 3 个模型）
  const path = page.getByTestId('deploy-input-model_path')
  await expect(path).toBeVisible()
  const listbox = page.getByTestId('deploy-input-model_path-listbox')
  // 模型目录是**防抖 400ms + 接口延迟**后才到的：点早了候选还没到，浮层不会开。
  // 这条用例在 main 上就是时序 flaky（实测 3 次里失败 1 次），所以整段重试而不是只点一次。
  await expect(async () => {
    await path.click()
    await expect(listbox).toBeVisible({ timeout: 1_000 })
  }).toPass({ timeout: 15_000, intervals: [300] })
  await expect(listbox.getByRole('option')).toHaveCount(3)

  // 候选浮层挂在输入框下方：输入框始终可见，不被弹层遮住（这次的回归点）
  const inputBox = await path.boundingBox()
  const panelBox = await listbox.boundingBox()
  expect(inputBox && panelBox).toBeTruthy()
  expect(panelBox!.y).toBeGreaterThanOrEqual(inputBox!.y + inputBox!.height - 1)

  // 输入即过滤（大小写不敏感），Enter 选中
  await path.fill('qwen3-32b')
  await expect(listbox.getByRole('option')).toHaveCount(1)
  await expect(listbox.getByRole('option', { name: '/models/Qwen3-32B' })).toBeVisible()
  await path.press('Enter')
  await expect(path).toHaveValue('/models/Qwen3-32B')
  await expect(listbox).toHaveCount(0)

  // ↑↓ 在过滤结果里移动（`qwen3-` 命中两个）后 Enter
  await path.fill('qwen3-')
  await expect(listbox.getByRole('option')).toHaveCount(2)
  await path.press('ArrowDown')
  await path.press('Enter')
  await expect(path).toHaveValue('/models/Qwen3-0.6B')

  // 鼠标点候选：清空后列出全部，点任一候选即回填（输入框保持可见）
  await path.fill('')
  await expect(listbox.getByRole('option')).toHaveCount(3)
  await listbox.getByRole('option', { name: '/models/Qwen2.5-7B-Instruct' }).click()
  await expect(path).toHaveValue('/models/Qwen2.5-7B-Instruct')

  // 候选外的路径直接手填（不再需要「自定义」复选框）
  await path.fill('/models/custom-model')
  await expect(path).toHaveValue('/models/custom-model')
  await url.click()
  await expect(listbox).toHaveCount(0)

  // 提交：走 deploy 引用（exist-deploy），不是 service 三元组
  await page.getByTestId('submit-task').click()
  await expect(page).toHaveURL(/\/tasks\/[^/]+$/, { timeout: 20_000 })
})

test('② url 没填：前端拦住并给出 task.deploy.input 的 issue', async ({ page }) => {
  await page.goto('/submit')
  await page.getByTestId('source-mode').getByRole('button', { name: '已有服务' }).click()
  // Runner 目录是异步加载的：等 exist-deploy 表单真的出现再提交（否则会落回旧三元组，错误 path 不同）
  await expect(page.getByTestId('service-exist-runner')).toBeVisible()
  await page.getByTestId('submit-task').click()

  const summary = page.getByTestId('form-error-summary')
  await expect(summary).toBeVisible({ timeout: 15_000 })
  await expect(summary).toContainText('task.deploy.input')
  await expect(summary).toContainText('已有服务必须填 url')
  await expect(page.getByTestId('deploy-input-url')).toHaveAttribute('aria-invalid', 'true')
})

test('③ mock-deploy 预设：选中即零输入，不出现 JSONL 编辑器', async ({ page }) => {
  await page.goto('/submit')
  await expect(page.getByTestId('deploy-runner')).toBeVisible({ timeout: 15_000 })
  await page.getByTestId('deploy-runner').selectOption('mock-deploy')

  await expect(page.getByTestId('deploy-zero-input')).toBeVisible()
  await expect(page.getByTestId('deploy-zero-input')).toContainText('无需填写')
  await expect(page.getByTestId('deploy-jsonl-editor')).toHaveCount(0)

  await page.getByTestId('submit-task').click()
  await expect(page).toHaveURL(/\/tasks\/[^/]+$/, { timeout: 20_000 })
})
