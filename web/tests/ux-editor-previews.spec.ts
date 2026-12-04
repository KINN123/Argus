import { expect, test } from '@playwright/test'

test('服务部署 YAML 可展开编辑，关闭后内容与焦点都回到原编辑器', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/submit')
  await expect(page.getByLabel('runner 1 Runner')).toContainText('aisbench', { timeout: 15_000 })

  await page.getByRole('button', { name: '展开 YAML 编辑器' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  const editor = dialog.getByLabel('部署描述 YAML')
  await editor.click()
  await page.keyboard.press('ControlOrMeta+A')
  await page.keyboard.insertText('provider: genet\nparameters:\n  model: Qwen3-32B-Expanded')
  await expect(editor).toContainText('Qwen3-32B-Expanded')

  await page.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByLabel('部署描述 YAML')).toContainText('Qwen3-32B-Expanded')
  await expect(page.getByTestId('yaml-editor-expand')).toBeFocused()
})

test('JSON 文件展开预览使用浅色 surface，不使用日志终端黑底', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto('/tasks/t-20261105-0006')
  await expect(page.getByTestId('task-result-panel')).toBeVisible({ timeout: 15_000 })
  await page.evaluate(async () => {
    const mock = (await import('/src/api/mock.ts')) as {
      mockApi: { downloadFile: (taskId: string, path: string) => Promise<Blob> }
    }
    mock.mockApi.downloadFile = async () => new Blob([
      JSON.stringify({ accuracy: { gsm8k: 0.93 }, config: { limit: 200, enabled: true } }),
    ], { type: 'application/json' })
  })
  await page.getByRole('tab', { name: /文件/ }).click()
  await page.getByLabel('搜索当前 Runner 文件').fill('result.json')
  await page.getByTestId('artifact-view').click()
  await expect(page.getByRole('dialog')).toBeVisible()
  const tree = page.getByTestId('artifact-json-tree')
  await expect(tree).toBeVisible({ timeout: 15_000 })

  const colors = await tree.evaluate((el) => {
    const probe = document.createElement('div')
    document.body.appendChild(probe)
    probe.style.backgroundColor = 'var(--color-surface)'
    const surface = getComputedStyle(probe).backgroundColor
    probe.style.backgroundColor = 'var(--color-terminal)'
    const terminal = getComputedStyle(probe).backgroundColor
    probe.remove()
    return { actual: getComputedStyle(el).backgroundColor, surface, terminal }
  })
  expect(colors.actual).toBe(colors.surface)
  expect(colors.actual).not.toBe(colors.terminal)
  await expect(tree).toHaveClass(/border-line-soft/)
})
