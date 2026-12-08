import { expect, test } from '@playwright/test'

/**
 * `request<T>` 的空体语义回归（不需要真后端）。
 *
 * 以前空体（204 / 空文本）返回 `undefined as T`：调用方按 `Promise<X>` 写、拿到的却是 undefined，
 * 页面要么渲染成没有错误也没有重试的空白，要么在 `created.token` 这类地方崩在渲染期。
 * 现在空体一律抛 `RESULT_INVALID`；唯一合法的空体端点（DELETE /admin/shared-mounts/{name} → 204）
 * 走 `requestVoid`。
 *
 * 做法与 `client-contract.spec.ts` 相同：在浏览器里 import `src/api/client.ts`，把 `window.fetch` 换掉。
 */
test('client 契约：需要响应体的端点遇到空体抛 RESULT_INVALID，void 端点放行', async ({ page }) => {
  await page.goto('/')

  const result = await page.evaluate(async () => {
    const client = (await import('/src/api/client.ts')) as {
      request: <T>(path: string, init?: RequestInit) => Promise<T>
      requestVoid: (path: string, init?: RequestInit) => Promise<void>
    }
    const original = window.fetch
    const stub = (status: number, body: string) => {
      window.fetch = (async () =>
        // 204 是 null-body 状态：给 body 会让 Response 构造本身抛 TypeError
        new Response(status === 204 ? null : body, { status, headers: { 'Content-Type': 'application/json' } })) as typeof window.fetch
    }
    const codeOf = (e: unknown) => (e as { code?: string }).code ?? String(e)

    const out: Record<string, unknown> = {}
    stub(200, '')
    out.empty200 = await client.request('/x').then(() => 'resolved', codeOf)
    stub(204, '')
    out.noContent = await client.request('/x').then(() => 'resolved', codeOf)
    stub(200, '{"ok":true}')
    out.ok = await client.request<{ ok: boolean }>('/x')
    stub(200, 'not json')
    out.badJson = await client.request('/x').then(() => 'resolved', codeOf)
    stub(204, '')
    out.void = await client.requestVoid('/x').then(() => 'resolved', codeOf)

    window.fetch = original
    return out
  })

  expect(result.empty200, '200 空体不能悄悄返回 undefined').toBe('RESULT_INVALID')
  expect(result.noContent, '204 对需要响应体的端点同样是异常').toBe('RESULT_INVALID')
  expect(result.ok).toEqual({ ok: true })
  expect(result.badJson).toBe('RESULT_INVALID')
  expect(result.void, 'void 端点（204）要放行').toBe('resolved')
})
