import { chromium } from '../../../web/node_modules/@playwright/test/index.mjs'
import { fileURLToPath } from 'node:url'

const browser = await chromium.launch({ channel: 'chrome', headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, deviceScaleFactor: 1 })
const errors = []
page.on('pageerror', (error) => errors.push(String(error)))

for (const [name, path] of [
  ['current-success', '/tasks/t-20261130-7CZ3'],
  ['current-failed', '/tasks/t-20261202-QGTC'],
  ['current-detail', '/tasks/t-20261130-7CZ3?tab=detail'],
]) {
  await page.goto(`http://127.0.0.1:18090${path}`, { waitUntil: 'networkidle', timeout: 60_000 })
  await page.waitForTimeout(1200)
  await page.screenshot({ path: fileURLToPath(new URL(`./screenshots/${name}.png`, import.meta.url)), fullPage: true })
  console.log(`${name}: ${await page.locator('main').innerText().then((text) => text.length)} chars`)
}
console.log(`page errors: ${errors.length}`)
await browser.close()
