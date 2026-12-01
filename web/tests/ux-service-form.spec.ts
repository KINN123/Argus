import { expect, test } from '@playwright/test'

/**
 * D-79/D-80/D-81 的提交页回归：
 *  ① 「已有服务」不再是一组静态三元组，而是内置 `exist-deploy` 的参数表单——
 *     url 必填、model_path 有 `enum_source: model_catalog` → 下拉 + ☐ 自定义模型路径；
 *  ② `mock-deploy` 是 exist-deploy 的预设条目：选中即零输入，不出现 JSONL 编辑器。
 */
test.describe.configure({ mode: 'serial' })

test.beforeEach(async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
})

test('① 已有服务 = exist-deploy 参数表单：url 必填 + 模型下拉 + 自定义模型路径', async ({ page }) => {
  await page.goto('/submit')
  await page.getByTestId('source-mode').getByRole('button', { name: '已有服务' }).click()

  // 由内置 exist-deploy 承载：说明文字已按「提交页文字太多」收口（用户裁决 2026-12-01），
  // 这里用形态证据断言——动作按钮在、url 参数表单在
  await expect(page.getByTestId('service-exist-runner').getByTestId('deploy-runner-detail')).toBeVisible()
  const url = page.getByTestId('deploy-input-url')
  await expect(url).toBeVisible()
  await url.fill('http://10.0.0.99:8000/v1')

  // 下拉数据来自 GET /models（mock 给了 3 个模型，挂载点 /models）
  const select = page.getByTestId('deploy-select-model_path')
  await expect(select).toBeVisible()
  await select.selectOption('/models/Qwen3-32B')
  await expect(select).toHaveValue('/models/Qwen3-32B')

  // ☐ 自定义模型路径 → 下拉禁用、手输可编辑
  await page.getByTestId('deploy-custom-model_path').check()
  await expect(select).toBeDisabled()
  const custom = page.getByTestId('deploy-input-model_path')
  await expect(custom).toBeVisible()
  await custom.fill('/models/custom-model')
  await expect(custom).toHaveValue('/models/custom-model')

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
