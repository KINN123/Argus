import { expect, test } from '@playwright/test'

/**
 * 请求期限 + 轮询叠发的回归（不需要真后端）。
 *
 * 1. `request` 的期限：后端卡住时以前是**永远 pending**——`loading: true` 没有出口，页面永远停在骨架屏。
 *    现在到点抛 `REQUEST_TIMEOUT`（可重试），页面能给出错误与「重试」。
 * 2. `useAsync.reload()` 在有请求在飞时**合并**而不是叠一轮：轮询周期短于响应时间时，
 *    旧的 effect 被 cleanup、响应全部被丢弃，`loading` 同样永远停在 true。
 *    （直接丢弃又会吞掉"变更后刷新列表"——所以是合并：在飞时记一笔，落地后补跑。）
 */
test('① 请求到期抛 REQUEST_TIMEOUT，不再永远 pending', async ({ page }) => {
  await page.goto('/')

  const result = await page.evaluate(async () => {
    const client = (await import('/src/api/client.ts')) as {
      request: <T>(path: string, init?: RequestInit & { timeoutMs?: number }) => Promise<T>
    }
    const original = window.fetch
    // 永不落地、但**响应 signal**（真实 fetch 的语义）：模拟后端卡死 / 代理挂住连接
    window.fetch = ((_input: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
      })) as typeof window.fetch
    const codeOf = (e: unknown) => (e as { code?: string }).code ?? String(e)
    const out = await client
      .request('/x', { timeoutMs: 150 })
      .then(() => 'resolved', codeOf)
    window.fetch = original
    return out
  })

  expect(result).toBe('REQUEST_TIMEOUT')
})

test('② 响应体传输期间到期也抛 REQUEST_TIMEOUT', async ({ page }) => {
  await page.goto('/')

  const result = await page.evaluate(async () => {
    const client = (await import('/src/api/client.ts')) as {
      request: <T>(path: string, init?: RequestInit & { timeoutMs?: number }) => Promise<T>
    }
    const original = window.fetch
    // 响应头立刻到，body 永不结束（但响应 signal 时会 error）：只覆盖响应头的期限抓不到这种情况
    window.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
      const stream = new ReadableStream({
        start(controller) {
          init?.signal?.addEventListener('abort', () => controller.error(new DOMException('Aborted', 'AbortError')))
        },
      })
      return new Response(stream, { status: 200, headers: { 'Content-Type': 'application/json' } })
    }) as typeof window.fetch
    const codeOf = (e: unknown) => (e as { code?: string }).code ?? String(e)
    const out = await client.request('/x', { timeoutMs: 150 }).then(() => 'resolved', codeOf)
    window.fetch = original
    return out
  })

  expect(result).toBe('REQUEST_TIMEOUT')
})

test('③ reload 在请求在飞时合并成一轮（不叠发、也不丢）', async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem('argus:mock-role', 'operator'))
  await page.goto('/')
  await expect(page.getByTestId('overview-refresh')).toBeVisible()

  await page.evaluate(async () => {
    const mod = (await import('/src/api/mock.ts')) as unknown as {
      mockApi: { getDashboardStats: () => Promise<unknown> }
    }
    const original = mod.mockApi.getDashboardStats.bind(mod.mockApi)
    const w = window as unknown as { __statsCalls: number }
    w.__statsCalls = 0
    mod.mockApi.getDashboardStats = async () => {
      w.__statsCalls += 1
      await new Promise((resolve) => setTimeout(resolve, 1_200))
      return original()
    }
  })

  // 第一次点：请求在飞；隔 300ms 再点两次：都应该被合并成一笔，落地后补跑一轮
  await page.getByTestId('overview-refresh').click()
  await page.waitForTimeout(300)
  await page.getByTestId('overview-refresh').click()
  await page.getByTestId('overview-refresh').click()
  await page.waitForTimeout(3_000)

  const calls = await page.evaluate(() => (window as unknown as { __statsCalls: number }).__statsCalls)
  // 1（首发）+ 1（合并后补跑）——不是 3
  expect(calls).toBe(2)
})

test('④ 读错误体期间到期：报 REQUEST_TIMEOUT，而不是按状态码推导的错', async ({ page }) => {
  await page.goto('/')

  const result = await page.evaluate(async () => {
    const client = (await import('/src/api/client.ts')) as {
      request: <T>(path: string, init?: RequestInit & { timeoutMs?: number }) => Promise<T>
    }
    const original = window.fetch
    // 500 + 永不结束的 body：以前 `res.text().catch(() => '')` 会把到期吞成空串，
    // 调用方拿到的是按状态码推导的错误（retryable: false），等于"没有出口"
    window.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
      const stream = new ReadableStream({
        start(controller) {
          init?.signal?.addEventListener('abort', () => controller.error(new DOMException('Aborted', 'AbortError')))
        },
      })
      return new Response(stream, { status: 500, headers: { 'Content-Type': 'application/json' } })
    }) as typeof window.fetch
    const codeOf = (e: unknown) => (e as { code?: string }).code ?? String(e)
    const out = await client.request('/x', { timeoutMs: 150 }).then(() => 'resolved', codeOf)
    window.fetch = original
    return out
  })

  expect(result).toBe('REQUEST_TIMEOUT')
})
