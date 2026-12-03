import { chromium } from '../../../web/node_modules/@playwright/test/index.mjs'
import { fileURLToPath } from 'node:url'

const browser = await chromium.launch({ channel: 'chrome', headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: 1 })
const errors = []
page.on('pageerror', (error) => errors.push(String(error)))
const entry = new URL('./index.html', import.meta.url).href
const shot = (name) => page.screenshot({ path: fileURLToPath(new URL(`./screenshots/${name}.png`, import.meta.url)), fullPage: true })

await page.goto(entry)
await page.getByRole('heading', { name: 'aisbench-prefix', exact: true }).waitFor()
await shot('prototype-success')

await page.getByRole('button', { name: 'JSON 371' }).click()
await page.getByLabel('搜索指标').fill('g2c16')
if (await page.locator('tbody tr').count() !== 2) throw new Error('Metric filtering failed')
await shot('prototype-metrics')

await page.getByRole('tab', { name: /文件/ }).click()
await page.getByLabel('搜索文件').fill('csv')
if (await page.locator('.file-row').count() !== 1) throw new Error('File filtering failed')

await page.locator('[data-scenario="failed"]').click()
await page.getByRole('heading', { name: '服务部署失败，后续检查未执行' }).waitFor()
await page.locator('.terminal').getByText('RUNNER_NONZERO_EXIT', { exact: true }).waitFor()
await shot('prototype-failed')

await page.locator('[data-scenario="running"]').click()
await page.getByText('追加中 · 自动跟随', { exact: true }).waitFor()
await shot('prototype-running')

await page.locator('[data-scenario="success"]').click()
await page.setViewportSize({ width: 390, height: 844 })
await shot('prototype-mobile')
const overflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth)
if (overflow) throw new Error('Mobile horizontal overflow')
if (errors.length) throw new Error(errors.join('\n'))
console.log('Prototype checks passed: success, metrics filter, files filter, failure, running, mobile; no page errors.')
await browser.close()
