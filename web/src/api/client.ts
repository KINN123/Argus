/**
 * HTTP 底座：错误归一、dev 鉴权头、JSON/文本读取。
 *
 * - 错误模型吃两种线上形态（扁平 / `{error:{...}}`），统一成 ApiErrorBody。
 * - 鉴权（MVP dev 模式）：`Authorization: Bearer <subject>`，不带时用 `dev`；
 *   当前身份由 `GET /api/v1/auth/me` 读。右上角改名就换这个 Bearer 值。
 *   真 OIDC 上线后换成 Cookie + `X-CSRF-Token`（07 §2.1），页面不用动。
 */
import type { ApiErrorBody } from './types'
import { getAuthState, handleUnauthorized } from './auth'

const rawBase = String(import.meta.env.VITE_API_BASE ?? '/api/v1')
export const API_BASE = rawBase.replace(/\/+$/, '')
export const USE_MOCK = String(import.meta.env.VITE_USE_MOCK ?? '0') === '1'

const SUBJECT_KEY = 'argus:subject'
const DEFAULT_SUBJECT = String(import.meta.env.VITE_DEV_USER ?? 'dev') || 'dev'

/* ---------------------------------------------------------------- 身份 */

export function getCurrentUser(): string {
  try {
    return localStorage.getItem(SUBJECT_KEY) || DEFAULT_SUBJECT
  } catch {
    return DEFAULT_SUBJECT
  }
}

export function setCurrentUser(user: string): void {
  const next = user.trim() || DEFAULT_SUBJECT
  try {
    localStorage.setItem(SUBJECT_KEY, next)
  } catch {
    /* 隐私模式下写不进去就算了，退回默认身份 */
  }
  window.dispatchEvent(new CustomEvent('argus:user-changed', { detail: next }))
}

/** 右上角改身份后，各页面重新拉数据（dev 模式没有真会话，只能这样通知）。 */
export function onUserChanged(listener: (user: string) => void): () => void {
  const handler = (e: Event) => listener(String((e as CustomEvent<string>).detail ?? getCurrentUser()))
  window.addEventListener('argus:user-changed', handler)
  return () => window.removeEventListener('argus:user-changed', handler)
}

/**
 * 鉴权头：
 *  - **OIDC 会话**（`/me` 带 csrf_token）用 Cookie 认证，这里**不发** Bearer ——
 *    否则后端可能优先看 Bearer 里的假 subject，把真实会话身份盖掉；
 *  - dev 部署才发 `Authorization: Bearer <subject>`（不带则为 `dev`）。
 */
export function authHeaders(): Record<string, string> {
  if (getAuthState().mode === 'oidc') return {}
  return { Authorization: `Bearer ${getCurrentUser()}` }
}

/* ---------------------------------------------------------------- 错误 */

export class ApiClientError extends Error {
  readonly status: number
  readonly error: ApiErrorBody

  constructor(status: number, error: ApiErrorBody) {
    super(error.message)
    this.name = 'ApiClientError'
    this.status = status
    this.error = error
  }

  get code(): string {
    return this.error.code
  }

  get retryable(): boolean {
    return this.error.retryable
  }
}

export function isApiClientError(e: unknown): e is ApiClientError {
  return e instanceof ApiClientError
}

/** 把任意异常折成错误模型，页面永远只面对 ApiErrorBody。 */
export function toApiError(e: unknown): ApiErrorBody {
  if (e instanceof ApiClientError) return e.error
  if (e instanceof DOMException && e.name === 'AbortError') {
    return { code: 'CANCELED', message: '请求已取消', retryable: true }
  }
  if (e instanceof TypeError) {
    // fetch 在网络层失败时抛 TypeError：后端没起 / 代理不通
    return {
      code: 'ENDPOINT_UNREACHABLE',
      message: '连不上控制面（检查后端是否在 8080，或 vite 代理）',
      detail: { reason: e.message },
      retryable: true,
    }
  }
  if (e instanceof Error) {
    return { code: 'INTERNAL_ERROR', message: e.message, retryable: false }
  }
  return { code: 'INTERNAL_ERROR', message: '未知错误', retryable: false }
}

/** HTTP 状态 → 兜底错误码（07 §3 的映射表）。 */
function fallbackForStatus(status: number): ApiErrorBody {
  const map: Record<number, [string, string, boolean]> = {
    400: ['VALIDATION_ERROR', '请求参数不合法', false],
    401: ['UNAUTHENTICATED', '未登录或会话已过期', false],
    403: ['FORBIDDEN', '当前身份无权执行该操作', false],
    404: ['NOT_FOUND', '对象不存在（可能已被清理）', false],
    409: ['CONFLICT', '对象状态已变化，请刷新后重试', false],
    413: ['VALIDATION_ERROR', '请求体超过 1 MiB', false],
    422: ['VALIDATION_ERROR', '请求内容校验未通过', false],
    429: ['RESOURCE_EXHAUSTED', '请求过于频繁或槽位已满', true],
    500: ['INTERNAL_ERROR', '服务端内部错误', false],
    502: ['ENDPOINT_UNREACHABLE', '下游服务不可达', true],
    503: ['EXECUTOR_UNAVAILABLE', '执行侧不可用', true],
    504: ['RUNNER_TIMEOUT', '请求超时', true],
    507: ['ARTIFACT_QUOTA_EXCEEDED', '产物额度已超', false],
  }
  const hit = map[status]
  if (hit) return { code: hit[0], message: hit[1], retryable: hit[2] }
  return { code: status >= 500 ? 'INTERNAL_ERROR' : 'VALIDATION_ERROR', message: `请求失败（HTTP ${status}）`, retryable: status >= 500 }
}

function pickString(source: Record<string, unknown>, key: string): string | undefined {
  const v = source[key]
  return typeof v === 'string' && v.length > 0 ? v : undefined
}

/**
 * 错误体归一：兼容 `{code,message,...}` 与 `{error:{code,message,...}}`，
 * 缺字段时按 HTTP 状态补兜底值 —— 前端永远能展示 code + message。
 */
export function normalizeErrorBody(status: number, body: unknown): ApiErrorBody {
  const fallback = fallbackForStatus(status)
  if (!body || typeof body !== 'object') return fallback

  const record = body as Record<string, unknown>
  const nested = record['error']
  const inner: Record<string, unknown> =
    nested && typeof nested === 'object' ? (nested as Record<string, unknown>) : record

  const code = pickString(inner, 'code') ?? fallback.code
  const message = pickString(inner, 'message') ?? pickString(record, 'message') ?? fallback.message
  const retryableRaw = inner['retryable']
  const retryable = typeof retryableRaw === 'boolean' ? retryableRaw : fallback.retryable
  const traceId = pickString(inner, 'trace_id') ?? pickString(record, 'trace_id')
  const detailRaw = inner['detail'] ?? inner['issues'] ?? record['detail']
  const detail =
    detailRaw && typeof detailRaw === 'object' && !Array.isArray(detailRaw)
      ? (detailRaw as Record<string, unknown>)
      : Array.isArray(detailRaw)
        ? { issues: detailRaw }
        : undefined

  return {
    code,
    message,
    retryable,
    ...(detail === undefined ? {} : { detail }),
    ...(traceId ? { trace_id: traceId } : {}),
  }
}

/* ---------------------------------------------------------------- 请求 */

/** 这些方法算"写"，需要 CSRF（07 §2.1 双提交）；GET/HEAD/OPTIONS 不带。 */
const WRITE_METHODS = new Set(['POST', 'PUT', 'PATCH', 'DELETE'])

function baseHeaders(extra?: HeadersInit, method = 'GET'): Headers {
  const headers = new Headers(extra)
  if (!headers.has('Accept')) headers.set('Accept', 'application/json')
  for (const [key, value] of Object.entries(authHeaders())) {
    if (!headers.has(key)) headers.set(key, value)
  }
  // OIDC 会话里写操作必须带 CSRF token（token 只在内存里，来自 GET /me）
  if (WRITE_METHODS.has(method.toUpperCase())) {
    const csrf = getAuthState().csrfToken
    if (csrf && !headers.has('X-CSRF-Token')) headers.set('X-CSRF-Token', csrf)
  }
  return headers
}

/** 单个请求的默认期限：后端卡住时不能让页面永远停在骨架屏（`loading: true` 没有出口）。 */
export const REQUEST_TIMEOUT_MS = 30_000

export interface HttpInit extends RequestInit {
  /** 覆盖默认期限（毫秒）；`0` = 不设期限（调用方自己管 signal） */
  timeoutMs?: number
}

type Sent = { res: Response; finish: () => void; timedOut: () => boolean }

/**
 * 发请求并返回 Response（**期限未结束**）：非 2xx 一律抛 ApiClientError。
 *
 * 期限覆盖「响应头 + 响应体」——所以 `finish()` 要等调用方读完 body 再调（`request` /
 * `requestText` 都在 finally 里调）。只覆盖响应头的话，卡在 body 传输上的请求照样没有出口。
 */
async function send(path: string, init: HttpInit = {}): Promise<Sent> {
  const method = (init.method ?? 'GET').toUpperCase()
  const headers = baseHeaders(init.headers, method)
  if (init.body != null && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }

  const timeoutMs = init.timeoutMs ?? REQUEST_TIMEOUT_MS
  const controller = new AbortController()
  let timedOut = false
  const timer =
    timeoutMs > 0
      ? setTimeout(() => {
          timedOut = true
          controller.abort()
        }, timeoutMs)
      : null
  const external = init.signal
  const onExternalAbort = () => controller.abort(external?.reason)
  if (external) {
    if (external.aborted) controller.abort(external.reason)
    else external.addEventListener('abort', onExternalAbort, { once: true })
  }
  /** 收尾：清期限定时器 + 摘掉外部 signal 的监听（不摘的话，复用同一个 controller 时每个请求泄漏一个） */
  const finish = () => {
    if (timer) clearTimeout(timer)
    if (external) external.removeEventListener('abort', onExternalAbort)
  }
  const timeoutError = () =>
    new ApiClientError(0, {
      code: 'REQUEST_TIMEOUT',
      message: `请求超过 ${Math.max(1, Math.round(timeoutMs / 1000))} 秒没有响应`,
      retryable: true,
    })

  let res: Response
  try {
    res = await fetch(`${API_BASE}${path}`, {
      ...init,
      headers,
      credentials: 'same-origin',
      signal: controller.signal,
    })
  } catch (e) {
    finish()
    throw timedOut ? timeoutError() : new ApiClientError(0, toApiError(e))
  }

  if (!res.ok) {
    try {
      // 401：OIDC 部署跳登录（dev 部署什么都不做 —— 后端 dev 模式没有 /auth/*）；403 交给页面按 FORBIDDEN 呈现
      if (res.status === 401) handleUnauthorized()
      let text: string
      try {
        text = await res.text()
      } catch (e) {
        // 读错误体期间到期：controller 已 abort，res.text() 抛 AbortError——不能吞成空串，
        // 否则一个慢的错误响应会被报成"按状态码推导的错"（retryable: false），正是本 PR 要消灭的那类
        if (timedOut) throw timeoutError()
        throw e
      }
      let body: unknown = null
    if (text) {
      try {
        body = JSON.parse(text)
      } catch {
        body = { message: text.slice(0, 300) }
      }
    }
      const error = normalizeErrorBody(res.status, body)
      // 报告未生成时后端用 `404 + Retry-After` 提示多久后再试（C-7.2 / 07 §5.4）：
      // 把它折进 detail，页面只面对 ApiErrorBody 也能拿到秒数，不用另开一条错误通道。
      const retryAfter = Number(res.headers.get('Retry-After') ?? '')
      if (Number.isFinite(retryAfter) && retryAfter > 0) {
        error.detail = { ...(error.detail ?? {}), retry_after_seconds: Math.round(retryAfter) }
      }
      const traceId = res.headers.get('X-Request-Id')
      throw new ApiClientError(res.status, traceId && !error.trace_id ? { ...error, trace_id: traceId } : error)
    } finally {
      // 这条路径以前漏了 finish()：每个 4xx/5xx 都会留一个 30s 定时器 + 已消费的 Response
      finish()
    }
  }

  return { res, finish, timedOut: () => timedOut }
}

/** 发请求并返回 Response；期限只覆盖到响应头——读 body 的 `request` / `requestText` 走内部的 `send`。 */
export async function http(path: string, init: HttpInit = {}): Promise<Response> {
  const sent = await send(path, init)
  sent.finish()
  return sent.res
}

/** 读响应体；期间到期（controller 已 abort）一律报 REQUEST_TIMEOUT——只在这一步判定，
 *  免得把「响应不是合法 JSON」也改写成可重试的超时。 */
async function readBody(sent: Sent): Promise<string> {
  try {
    return sent.res.status === 204 ? '' : await sent.res.text()
  } catch (e) {
    if (sent.timedOut()) {
      throw new ApiClientError(0, { code: 'REQUEST_TIMEOUT', message: '响应体传输超时', retryable: true })
    }
    throw e
  }
}

/**
 * JSON 响应。**空体是异常**（204 或空文本都抛 `RESULT_INVALID`）。
 *
 * 以前这里对空体返回 `undefined as T`：调用方按 `Promise<X>` 写、拿到的却是 undefined，
 * 页面要么渲染成没有错误也没有重试的空白（Task 详情遇到 200 空体时），要么在
 * `created.token` 这类地方直接崩在渲染期。
 *
 * 契约里需要返回对象的端点都声明了响应体（连 DELETE 也是 200 + schema），唯一合法的空体是
 * `DELETE /admin/shared-mounts/{name}` → 204，它走 `requestVoid`。
 */
export async function request<T>(path: string, init: HttpInit = {}): Promise<T> {
  const sent = await send(path, init)
  try {
    const res = sent.res
    const text = await readBody(sent)
    if (!text) {
      throw new ApiClientError(res.status, {
        code: 'RESULT_INVALID',
        message: '接口返回了空响应体',
        retryable: true,
      })
    }
    try {
      return JSON.parse(text) as T
    } catch {
      throw new ApiClientError(res.status, {
        code: 'RESULT_INVALID',
        message: '响应不是合法 JSON',
        detail: { body: text.slice(0, 300) },
        retryable: false,
      })
    }
  } finally {
    sent.finish()
  }
}

/** 不需要响应体的请求（204 / 空体合法）：把 body 消费掉，避免连接挂起。 */
export async function requestVoid(path: string, init: HttpInit = {}): Promise<void> {
  const sent = await send(path, init)
  try {
    await sent.res.text().catch(() => '')
  } finally {
    sent.finish()
  }
}

/** 文本响应（日志 `text/plain`）。 */
export async function requestText(path: string, init: HttpInit = {}): Promise<LogText> {
  const sent = await send(path, init)
  try {
    const res = sent.res
    const text = await readBody(sent)
    const offset = Number(res.headers.get('X-Log-Offset') ?? '')
    return {
      text,
      ...(Number.isFinite(offset) ? { offset } : {}),
      coverage: res.headers.get('X-Log-Coverage'),
    }
  } finally {
    sent.finish()
  }
}

export interface LogText {
  text: string
  offset?: number
  coverage: string | null
}

/** 查询字符串：undefined / '' / null 都跳过；数组用逗号（07 §6）。 */
export function qs(params: Record<string, string | number | boolean | null | undefined>): string {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === '') continue
    search.set(key, String(value))
  }
  const s = search.toString()
  return s ? `?${s}` : ''
}
