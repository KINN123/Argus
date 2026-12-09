import { expect, test } from '@playwright/test'

/**
 * 每条路由**恰好一个 `<h1>`**，且它就是页头面包屑的当前页名。
 *
 * 以前 `/submit`、`/tasks/:id`、404 三条路由各有两个 `h1`（面包屑一个 + 页面自己的大标题一个，
 * `/submit` 上两个文字还完全一样）——读屏用户按标题导航会把页面标题听两遍，
 * `getByRole('heading', { level: 1 })` 也会返回两个。
 *
 * 现在页面内容里的大标题降为 `h2`（视觉不变），`h1` 由面包屑独占。
 */

const ROUTES: Array<{ path: string; title: string }> = [
  { path: '/', title: '概览' },
  { path: '/submit', title: '提交 Task' },
  { path: '/runners', title: 'Runner 目录' },
  { path: '/clusters', title: '集群与队列' },
  { path: '/deploy-yamls', title: '部署 YAML 库' },
  { path: '/docs', title: '文档' },
  { path: '/api', title: 'API' },
  { path: '/tasks/t-20261105-0003', title: 'Task 详情' },
  { path: '/does-not-exist', title: '页面不存在' },
]

test.describe.configure({ mode: 'serial' })

for (const route of ROUTES) {
  test(`${route.path} 只有一个 h1（面包屑的「${route.title}」）`, async ({ page }) => {
    await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'admin'))
    await page.goto(route.path)
    await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1)
    await expect(page.getByRole('heading', { level: 1 })).toHaveText(route.title)
    // h1 属于页头面包屑，不属于内容区
    expect(
      await page.evaluate(() => Boolean(document.querySelector('h1')?.closest('header'))),
      'h1 应在页头面包屑里',
    ).toBe(true)
  })
}

test('页面内容里的大标题是 h2（视觉不变，语义降级）', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/submit')
  // PageHeader 的标题：h2，文字与面包屑一致
  await expect(page.getByTestId('page-heading').getByRole('heading', { level: 2 })).toHaveText('提交 Task')
})
