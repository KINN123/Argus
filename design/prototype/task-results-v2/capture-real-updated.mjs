import { chromium } from '../../../web/node_modules/@playwright/test/index.mjs'
import { fileURLToPath } from 'node:url'

const browser = await chromium.launch({ channel: 'chrome', headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 1000 } })
const errors = []
page.on('pageerror', (error) => errors.push(String(error)))
const base = 'http://127.0.0.1:18090'
const shot = (name) => page.screenshot({ path: fileURLToPath(new URL(`./screenshots/${name}.png`, import.meta.url)), fullPage: true })

await page.goto(`${base}/tasks/t-20261202-TB50`, { waitUntil: 'networkidle' })
await page.getByTestId('task-result-panel').waitFor()
if ((await page.locator('main').innerText()).includes('Attempt #')) throw new Error('Attempt leaked into UI')
await shot('real-new-layout-result')

await page.goto(`${base}/tasks/t-20261130-7CZ3`, { waitUntil: 'networkidle' })
await page.getByTestId('result-html-frame').waitFor()
await shot('real-heavy-html-result')

await page.goto(`${base}/tasks/t-20261202-KS68`, { waitUntil: 'networkidle' })
await page.getByTestId('runner-nav-1').click()
await page.getByRole('tab', { name: '日志', exact: true }).click()
await page.getByTestId('deploy-log-source').getByRole('button', { name: '服务 Pod 日志' }).click()
await page.getByTestId('deploy-log-scroller').waitFor()
await shot('real-deploy-pod-logs')

if (errors.length) throw new Error(errors.join('\n'))
console.log('Real UI checks passed: new layout, heavy HTML, deploy Pod logs; no page errors.')
await browser.close()
