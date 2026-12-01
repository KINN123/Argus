import { expect, test } from '@playwright/test'

/**
 * 资源池面板（观测层前端）：概览页「全部 Task」之上的区块。
 *
 * 四条验收（观测指南 §5.4，适配「不做单独页、放概览」的产品决定）：
 *  ① 空池 mock（?mock_pool=empty）→ 显示「池内无可用节点」，页面无「0 卡」字样；
 *  ② tls_error mock（?mock_pool=tls_error）→ 只降级 Genet 区块，K8s 数字仍在；
 *  ③ 有阻塞 mock（默认）→ 服务表出现「阻塞层」徽标，点行后抽屉展示 evidence 三条；
 *  ④ -1 值渲染为 `—`（未知 ≠ 0，红线 #1 的前端半边）。
 */

test.describe.configure({ mode: 'serial' })

test.beforeEach(async ({ page }) => {
  await page.setViewportSize({ width: 1600, height: 1100 })
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'viewer'))
})

test('① 空池：池内无可用节点，页面无「0 卡」字样', async ({ page }) => {
  await page.goto('/?mock_pool=empty')
  await expect(page.getByTestId('pool-panel')).toBeVisible({ timeout: 15_000 })

  // 三种空语义之一：池内无可用节点（K8s 节点 0 且可用）
  await expect(page.getByTestId('pool-empty-nodes')).toBeVisible()
  await expect(page.getByTestId('pool-devices-empty')).toBeVisible()
  await expect(page.getByTestId('pool-devices-empty')).toContainText('池内暂无设备口径')

  // 红线：任何降级/空态都不得出现「0 卡」（连同「剩 0 卡」）
  const body = await page.locator('body').innerText()
  expect(body).not.toContain('0 卡')
  // 服务侧同样是「当前无服务」而不是误导性的 0
  await expect(page.getByTestId('pool-services')).toContainText('当前无服务')
})

test('② tls_error：只降级 Genet 区块，K8s 数字仍在', async ({ page }) => {
  await page.goto('/?mock_pool=tls_error')
  await expect(page.getByTestId('pool-panel')).toBeVisible({ timeout: 15_000 })

  // 降级横幅给出 tls_error 的对号文案 + 重试入口
  const banner = page.getByTestId('pool-degraded')
  await expect(banner).toBeVisible()
  await expect(banner).toContainText('Genet 证书不受信任（检查 CA 配置）')
  await expect(banner).toContainText('集群侧数字仍在')

  // K8s 数字仍在：设备口径来自 K8s 节点 allocatable（Ascend910 物理 16）
  const card = page.getByTestId('pool-device-Ascend910')
  await expect(card).toBeVisible()
  await expect(card).toContainText('16')

  // Genet 专属区块降级：服务清单不可用（不是「无服务」），阻塞面板给「未知 ≠ 无阻塞」
  await expect(page.getByTestId('pool-services')).toContainText('服务清单来自 Genet')
  await expect(page.getByTestId('pool-services')).not.toContainText('当前无服务')
  await expect(page.getByTestId('pool-blocked')).toContainText('未知 ≠ 无阻塞')
})

test('③ 有阻塞：服务表出现阻塞层徽标，抽屉展示 evidence 三条', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByTestId('pool-panel')).toBeVisible({ timeout: 15_000 })

  // 服务区默认折叠：先展开再断言行内徽标与抽屉入口
  await page.getByTestId('pool-services-toggle').click()

  // 服务表：阻塞层徽标（节点资源）+ 截断的原因原文
  const row = page.getByTestId('pool-service-row').first()
  await expect(row).toBeVisible()
  const badge = row.getByTestId('pool-blocked-badge')
  await expect(badge).toBeVisible()
  await expect(badge).toContainText('节点资源')
  await expect(row).toContainText('0/8 nodes are available')

  // 阻塞面板：layer 分组 + 条目（第一条 genet_release 层、第二条 node_resource 层）
  await expect(page.getByTestId('pool-blocked')).toBeVisible()
  const blockedItems = page.getByTestId('pool-blocked-item')
  await expect(blockedItems).toHaveCount(2)
  await expect(blockedItems.first()).toContainText('端点被阻塞')
  await expect(blockedItems.nth(1)).toContainText('加速卡不足')

  // 点行 → 抽屉 → 展开「证据 N 条」→ evidence 三条（k8s_event / podgroup / genet_podgroup）
  await row.click()
  const drawer = page.getByTestId('pool-drawer')
  await expect(drawer).toBeVisible()
  await drawer.getByTestId('pool-evidence-toggle').click()
  const evidence = drawer.getByTestId('pool-evidence')
  await expect(evidence).toBeVisible()
  await expect(evidence.locator('li')).toHaveCount(3)
  await expect(evidence).toContainText('[k8s_event]')
  await expect(evidence).toContainText('[podgroup]')
  await expect(evidence).toContainText('[genet_podgroup]')
})

test('④ -1 渲染为「—」，未知有 tooltip 说明', async ({ page }) => {
  await page.goto('/')
  await expect(page.getByTestId('pool-panel')).toBeVisible({ timeout: 15_000 })

  // 默认场景：Ascend910 的 quota/allocated = -1 → 卡内出现「—」（配额与已分配）
  const card = page.getByTestId('pool-device-Ascend910')
  await expect(card).toBeVisible()
  await expect(card).toContainText('—')
  await expect(card).not.toContainText('0 卡')

  // 物理卡数字正常显示（64 张）
  await expect(card).toContainText('64')
  // 可调度（56）也在
  await expect(card).toContainText('56')
})
