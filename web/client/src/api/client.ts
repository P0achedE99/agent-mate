/**
 * 统一接口客户端。
 *
 * 行为：
 * - 基地址 /api/v1，JSON 编解码；所有请求带 credentials: 'include'
 *   （同源时与 same-origin 等价，跨域开发代理下也能携带 Cookie）；
 * - 自动附带访问令牌与 X-Request-Id；
 * - 访问令牌只放内存；**刷新令牌由服务端经 HttpOnly Cookie 管理与轮换
 *   （am_refresh），前端不读写、不落盘**。localStorage 只留非敏感标记：
 *   「已有会话」（am.session=1，供页面刷新后判断是否尝试恢复登录态）与
 *   「最近一次刷新成功时间戳」（am.refreshedAt，供跨标签页跳过重复刷新）；
 * - 遇 401 用 Cookie 里的刷新令牌（POST /auth/token/refresh，不带请求体
 *   令牌）续期后重放原请求一次，确定性失败（401/403）清理会话并跳转登录页，
 *   429/5xx/网络错误按可重试处理，不清会话；
 * - 并发多个 401 只发起一次刷新（单飞：Web Locks 优先，退化为本标签页内
 *   的 Promise 去重；锁是异步授予的，等锁期间已结算的刷新由「刷新代数」
 *   与跨标签页时间戳短路），其余请求等同一个 Promise。
 *
 * 服务端统一响应信封为 { code, message, data }（code=0 成功，错误时 message
 * 为可直接展示的中文），本层把它翻译成数据或 ApiError。
 *
 * fetch、令牌存取与跳转全部走注入的配置，测试里替换成内存实现。
 */

import { blockDraftWrites, clearAllDrafts, markDraftSessionActive } from '@/lib/chat/draft-store'
import { safeInternalRedirect } from '@/lib/redirect'

export interface TokenPair {
  /** 访问令牌仅在内存中；页面刷新后为 null，等启动流程刷新补齐 */
  accessToken: string | null
}

export interface ApiClientConfig {
  baseUrl: string
  fetchImpl: typeof fetch
  getTokens: () => TokenPair
  setTokens: (tokens: TokenPair) => void
  clearTokens: () => void
  /** 续期失败后的跳转行为，默认带 redirect 参数跳 /login */
  onUnauthorized: () => void
  /** 任何接口返回 403 且业务码 11109（必须先改密码）时触发 */
  onPasswordChangeRequired?: () => void
  /** 401 兜底的页面跳转实现，默认 window.location.assign；测试注入 spy，不碰 window.location */
  navigate: (url: string) => void
  makeRequestId: () => string
}

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    /** 后端业务码（字符串化的数字），如 '40101' */
    readonly code?: string,
    /** 可重试：网络中断、5xx、429 等；区别于登录态真正失效（401/403） */
    readonly retryable = false,
    /** 错误信封里的 data（如删除保护返回的 {"conversation_count": N}） */
    readonly data?: unknown,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

/** 访问令牌只放内存：页面刷新即失，靠 HttpOnly Cookie 里的刷新令牌恢复登录态 */
let accessTokenMemory: string | null = null

/** 非敏感的「已有会话」标记：只说明服务端曾给过刷新 Cookie，不含任何令牌 */
const SESSION_KEY = 'am.session'

/** 最近一次刷新成功的毫秒时间戳（非敏感）：同浏览器其他标签页据此跳过紧挨着的重复刷新 */
const REFRESHED_AT_KEY = 'am.refreshedAt'

/**
 * 本机设备 ID（非敏感的 UUID）：device.revoked 事件按用户广播、载荷带被下线
 * 设备 ID，客户端据此判断被下线的是不是本机。设备 ID 不是机密，放进与
 * am.session 同级的本地标记，页面刷新后仍然认得自己。
 */
const DEVICE_KEY = 'am.device'

let currentDeviceIdMemory: string | null = null

/** 登录 / 会话恢复后记住本机设备 ID（内存 + 非敏感本地标记） */
export function saveCurrentDeviceId(deviceId: string): void {
  currentDeviceIdMemory = deviceId
  try {
    localStorage.setItem(DEVICE_KEY, deviceId)
  } catch {
    /* 写不进去只损失跨刷新的记忆，本页内存兜底 */
  }
}

/** 本机设备 ID；从未记录（或被清）时返回 null，由调用方兜底判定 */
export function getCurrentDeviceId(): string | null {
  if (currentDeviceIdMemory) return currentDeviceIdMemory
  try {
    const stored = localStorage.getItem(DEVICE_KEY)
    if (stored) {
      currentDeviceIdMemory = stored
      return stored
    }
  } catch {
    /* 读不了时只靠内存 */
  }
  return null
}

/** 清掉本机设备 ID：登出 / 被下线后不得带着旧会话的设备身份 */
export function clearCurrentDeviceId(): void {
  currentDeviceIdMemory = null
  try {
    localStorage.removeItem(DEVICE_KEY)
  } catch {
    /* 忽略写失败 */
  }
}

/**
 * 跨标签页刷新短路的窗口：覆盖多标签页同时 401 排队等锁的时长。
 * 远小于访问令牌有效期，窗口一过就照常刷新，不会挡住真正需要的续期。
 */
const REFRESH_FRESH_WINDOW_MS = 5000

/** localStorage 写不进去（隐私模式等）时的内存兜底：本页内仍认得「有会话」 */
let sessionActiveMemory = false

function markSessionActive(): void {
  // 先记内存再落盘：写失败也保证本页内 401 后仍会尝试续期
  sessionActiveMemory = true
  try {
    localStorage.setItem(SESSION_KEY, '1')
  } catch {
    /* 隐私模式下写不进去就算了：上面的内存标记已兜住 */
  }
}

function clearSessionMark(): void {
  sessionActiveMemory = false
  // 登录态清掉时本机设备 ID 一并作废：下一次登录会重新记录
  clearCurrentDeviceId()
  try {
    localStorage.removeItem(SESSION_KEY)
    localStorage.removeItem(REFRESHED_AT_KEY)
  } catch {
    /* 忽略写失败 */
  }
}

/** 是否有可恢复的会话（服务端下发过刷新 Cookie 的标记） */
export function hasSession(): boolean {
  try {
    if (localStorage.getItem(SESSION_KEY) === '1') return true
  } catch {
    /* 读不了时退回内存标记 */
  }
  return sessionActiveMemory
}

/** 旧版本把刷新令牌落 localStorage 的键，应用启动时清掉（Cookie 化迁移） */
const LEGACY_REFRESH_KEYS = ['am.refresh', 'am.refresh_expires_at', 'am.refresh-lock'] as const

function markRefreshed(): void {
  try {
    localStorage.setItem(REFRESHED_AT_KEY, String(Date.now()))
  } catch {
    /* 写不进去只损失跨标签页短路，本页的代数短路照常工作 */
  }
}

/** 其他标签页（或本页）是否刚刷新成功过 */
function refreshedJustNow(): boolean {
  try {
    const last = Number(localStorage.getItem(REFRESHED_AT_KEY))
    return Number.isFinite(last) && last > 0 && Date.now() - last < REFRESH_FRESH_WINDOW_MS
  } catch {
    return false
  }
}

/** 清理旧版本遗留的刷新令牌键：Cookie 化后它们不再有任何用途，必须移除 */
export function cleanupLegacyRefreshKeys(): void {
  try {
    for (const key of LEGACY_REFRESH_KEYS) localStorage.removeItem(key)
  } catch {
    /* 忽略 */
  }
}

// 模块加载即清一次（应用启动路径上 client 必被 import；测试可直接调用）
cleanupLegacyRefreshKeys()

export const DEFAULT_BASE_URL = '/api/v1'

function defaultConfig(): ApiClientConfig {
  return {
    baseUrl: DEFAULT_BASE_URL,
    fetchImpl: (...args) => fetch(...args),
    getTokens: () => ({ accessToken: accessTokenMemory }),
    setTokens: (tokens) => {
      accessTokenMemory = tokens.accessToken
      // 登录态重新建立：非敏感标记落盘，页面刷新后据此尝试恢复
      markSessionActive()
      // 登录态落盘即解除草稿写入封锁（跨标签页登出信号可能置过位）
      markDraftSessionActive()
    },
    clearTokens: () => {
      accessTokenMemory = null
      // 服务端已（或即将）清除刷新 Cookie，本地标记同步移除
      clearSessionMark()
    },
    onUnauthorized: () => {
      // 401 兜底跳转不经 auth store：跳转前先封锁草稿写入再清——否则跳转引发的
      // 卸载 / pagehide 补写会把刚清掉的输入内容又写回 localStorage
      blockDraftWrites()
      clearAllDrafts()
      const current = `${window.location.pathname}${window.location.search}`
      // 回跳目标只取站内、非登录页的路径：登录页上再遇 401 时若原样带上
      // /login?redirect=… 会嵌套成 /login?redirect=%2Flogin%3Fredirect…；
      // safeInternalRedirect 对 /login*（含带 query 的）返回 '/'
      const target = safeInternalRedirect(current)
      const query = target === '/' ? '' : `?redirect=${encodeURIComponent(target)}`
      config.navigate(`/login${query}`)
    },
    navigate: (url) => window.location.assign(url),
    makeRequestId: () =>
      typeof crypto !== 'undefined' && 'randomUUID' in crypto
        ? crypto.randomUUID()
        : `${Date.now()}-${Math.random().toString(16).slice(2)}`,
  }
}

let config: ApiClientConfig = defaultConfig()

/** 应用启动或测试中替换客户端配置；只覆盖传入的字段 */
export function configureApiClient(overrides: Partial<ApiClientConfig>) {
  config = { ...defaultConfig(), ...overrides }
}

/** 测试结束时恢复默认配置 */
export function resetApiClient() {
  config = defaultConfig()
  // 一并清掉内存会话标记：测试各用例直接清 localStorage，模块级标记不能跨用例泄漏
  sessionActiveMemory = false
}

export function saveTokens(tokens: TokenPair) {
  config.setTokens(tokens)
}

export function clearTokens() {
  config.clearTokens()
}

export function hasAccessToken(): boolean {
  return config.getTokens().accessToken != null
}

/** 当前访问令牌（流式接口与同步通道需要手动带 Authorization 头） */
export function getAccessToken(): string | null {
  return config.getTokens().accessToken
}

/** 拼出带基地址的完整路径（SSE 等不走 apiRequest 的请求用） */
export function apiUrl(path: string): string {
  return config.baseUrl + path
}

export interface RequestOptions extends Omit<RequestInit, 'headers'> {
  headers?: Record<string, string>
  /**
   * 跳过 401 续期重放（登录、刷新本身用）。
   * 命名保持否定制：默认路径（业务请求）不传即为 false。
   */
  skipAuthRefresh?: boolean
  /**
   * 公开请求：不带登录头，也不触发 401 的续期/跳转（分享页等匿名接口用）。
   * 这类接口的 401/404/410 是预期结果，交给调用方按状态码处理。
   */
  anonymous?: boolean
  /**
   * 返回原始 Response 而不是解析后的 data（文件下载等非统一壳响应用）。
   * 仍走统一的 401 续期重放与 X-Request-ID；非 2xx 时按统一壳解析并抛
   * ApiError（与普通请求同一错误口径）。
   */
  rawResponse?: boolean
}

export interface ApiResult<T> {
  data: T
  response: Response
}

function buildHeaders(authToken?: string, extra?: Record<string, string>): Record<string, string> {
  const headers: Record<string, string> = {
    Accept: 'application/json',
    'X-Request-Id': config.makeRequestId(),
    ...extra,
  }
  if (authToken) headers.Authorization = `Bearer ${authToken}`
  return headers
}

/** 服务端统一响应信封：{ code, message, data } */
function parseBody<T>(response: Response): Promise<T> {
  const contentType = response.headers.get('content-type') ?? ''
  if (!contentType.includes('application/json')) return Promise.resolve(undefined as T)
  return response.json().then((json) => ('data' in json ? json.data : json) as T)
}

async function finish<T>(response: Response, options: RequestOptions = {}): Promise<ApiResult<T>> {
  if (!response.ok) {
    let code: string | undefined
    let message = `请求失败（HTTP ${response.status}）`
    let data: unknown
    try {
      const contentType = response.headers.get('content-type') ?? ''
      if (contentType.includes('application/json')) {
        // 契约：错误信封是平铺的 { code, message, data }，message 可直接展示；
        // data 可能带删除保护等场景的结构化信息
        const body = (await response.json()) as { code?: number; message?: string; data?: unknown }
        if (typeof body.code === 'number' && body.code !== 0) code = String(body.code)
        message = body.message ?? message
        data = body.data ?? undefined
      }
    } catch {
      /* 错误体解析失败时退回默认消息 */
    }
    // 邀请制：必须先改密码的状态统一引导（覆盖旧标签页等情况）；
    // 公开（anonymous）请求不带登录态，11109 与访客无关，不得把访客拽去改密页
    if (code === '11109' && !options.anonymous) config.onPasswordChangeRequired?.()
    throw new ApiError(message, response.status, code, isRetryableStatus(response.status), data)
  }
  const payload = await parseBody<T>(response)
  return { data: payload, response }
}

/** 刷新接口的响应 data：Cookie 化后刷新令牌不再出现在响应体，只用 access_token */
interface RefreshPayload {
  access_token: string
}

/** 从错误信封取服务端 message（与 finish 同口径）；取不到返回 null */
async function envelopeMessage(response: Response): Promise<string | null> {
  try {
    const contentType = response.headers.get('content-type') ?? ''
    if (!contentType.includes('application/json')) return null
    const body = (await response.json()) as { message?: string }
    return typeof body.message === 'string' && body.message !== '' ? body.message : null
  } catch {
    return null
  }
}

async function doRefresh(): Promise<string> {
  let response: Response
  try {
    response = await config.fetchImpl(config.baseUrl + REFRESH_PATH, {
      method: 'POST',
      headers: buildHeaders(undefined, { 'Content-Type': 'application/json' }),
      credentials: 'include',
      body: JSON.stringify({}),
    })
  } catch {
    // 网络不可达 / 中断：不是登录失效，可重试
    throw new ApiError('网络连接中断', 0, 'refresh_retryable', true)
  }
  if (!response.ok) {
    if (response.status === 401 || response.status === 403) {
      // 确定性失败，会话无法恢复：401 是令牌无效/过期/吊销/重放检测，
      // 403 是账号被停用（11110）或已注销（15201）——后两者的服务端信封
      // 带可直接展示的原因，像普通请求一样取，取不到再退回通用文案
      const message = (await envelopeMessage(response)) ?? '登录已过期'
      throw new ApiError(message, response.status, 'refresh_failed')
    }
    // 5xx / 429 / 408 等：服务暂时不可用，保留 Cookie 等待重试
    throw new ApiError(
      `服务暂时不可用（HTTP ${response.status}）`,
      response.status,
      'refresh_retryable',
      true,
    )
  }
  const pair = await parseBody<RefreshPayload | undefined>(response)
  if (!pair?.access_token) {
    throw new ApiError('刷新接口返回格式错误', response.status, 'refresh_bad_payload')
  }
  config.setTokens({ accessToken: pair.access_token })
  // 刷新成功即记录时间戳：其他标签页等锁进来时据此跳过重复刷新
  markRefreshed()
  return pair.access_token
}

/**
 * 并发单飞：同一波 401 只发一次刷新，其余调用方直接复用刚刷新出的令牌。
 * Web Locks（同源、跨标签页串行）优先；不可用时退化为本标签页的 Promise
 * 去重。锁是异步授予的：后进入锁的调用方到达时，前一次刷新往往已经结算，
 * 再发一次纯属重复——调用方申请锁前记下「刷新代数」，锁回调里代数已变
 * 就不再刷新；代数是本页视角，跨标签页用 localStorage 里的「最近一次刷新
 * 成功时间戳」（非敏感）做同样的短路。
 *
 * 服务端对间隔小于宽限最小年龄的并发刷新副本按重放处理并吊销设备，宽限
 * 只覆盖「续期响应丢失后」的顺序重试；上面的锁串行化与两路短路保证正常
 * 情况下同浏览器不会出现并发副本，而不是依赖服务端兜底。
 */
const REFRESH_PATH = '/auth/token/refresh'

let refreshInFlight: Promise<string> | null = null

/** 刷新代数：每结算一轮刷新 +1，用于识别「等锁期间别人已完成的一轮」 */
let refreshGeneration = 0

function singleFlightRefresh(): Promise<string> {
  if (!refreshInFlight) {
    // 代数在结算时推进：并发调用方在刷新期间记下的都是同一个旧代数，
    // 只有等锁等到「一轮已结算」的调用方才会看到代数变化
    refreshInFlight = doRefresh().finally(() => {
      refreshGeneration += 1
      refreshInFlight = null
    })
  }
  return refreshInFlight
}

type WebLocks = Navigator & {
  locks?: { request: (name: string, fn: () => Promise<string>) => Promise<string> }
}

/** 锁回调里的判定：已在刷新就直接等它；等锁期间已有刷新结算或别的标签页
 *  刚刷新成功过，就复用内存令牌，不再发第二次刷新 */
function resolveRefresh(observedGeneration: number): Promise<string> {
  if (refreshInFlight) return refreshInFlight
  if (refreshGeneration !== observedGeneration) {
    // 中途结算的那轮若已把令牌清掉（确定性失败路径会清会话），原样返回空：
    // 会话已判死，补发刷新只会重复同样的失败，由上层按无令牌处理
    return Promise.resolve(config.getTokens().accessToken ?? '')
  }
  const token = config.getTokens().accessToken
  if (refreshedJustNow() && token) {
    // 时间戳只说明 Cookie 是最新的；本页内存没有令牌（如刚整页重载）时
    // 仍要真正刷新一次，换回自己的访问令牌
    return Promise.resolve(token)
  }
  return singleFlightRefresh()
}

async function refreshExclusively(): Promise<string> {
  const observed = refreshGeneration
  const locks = (navigator as WebLocks).locks
  if (locks?.request) {
    return locks.request('am.refresh', () => resolveRefresh(observed))
  }
  return resolveRefresh(observed)
}

/** 供启动流程与流式接口显式续期；没有会话标记时直接失败 */
export async function refreshSession(): Promise<string> {
  if (!hasSession()) throw new ApiError('没有可恢复的会话', 401, 'no_session')
  const token = await refreshExclusively()
  if (token === '') {
    // 等锁期间另一轮刷新已把会话判死并清了令牌：等效于无会话可恢复
    throw new ApiError('没有可恢复的会话', 401, 'no_session')
  }
  return token
}

function isRetryableStatus(status: number): boolean {
  return status === 408 || status === 429 || status >= 500
}

export async function apiRequest<T>(
  path: string,
  options: RequestOptions = {},
): Promise<ApiResult<T>> {
  const tokens = config.getTokens()
  // 公开请求不携带任何登录态：匿名页与登录页共享同一客户端时不带出令牌
  const authToken = options.anonymous ? undefined : (tokens.accessToken ?? undefined)
  let response: Response
  try {
    response = await config.fetchImpl(config.baseUrl + path, {
      ...options,
      // 所有请求携带凭据：同源时与 same-origin 等价，跨域代理下也能带 Cookie
      credentials: 'include',
      headers: buildHeaders(authToken, options.headers),
    })
  } catch {
    // 网络错误（Failed to fetch 等）：统一成可重试的 ApiError，界面不再展示原文
    throw new ApiError('网络连接中断，请稍后重试', 0, 'network_error', true)
  }

  if (response.status !== 401 || options.skipAuthRefresh || options.anonymous) {
    return finishOrRaw<T>(response, options)
  }

  if (!hasSession()) {
    // 没有会话标记的 401 无法恢复：清理并交给跳转回调
    config.clearTokens()
    config.onUnauthorized()
    throw new ApiError('登录状态已过期', 401, 'unauthorized')
  }

  try {
    await refreshExclusively()
  } catch (error) {
    if (error instanceof ApiError && error.retryable) {
      // 网络/服务暂时不可用：保留会话，原请求以可重试错误结束，不登出
      throw new ApiError(
        '网络中断，请求未完成，请稍后重试',
        error.status,
        'refresh_retryable',
        true,
      )
    }
    if (!(error instanceof ApiError)) {
      // 未知异常（如 Web Locks 的 request() 被中止抛出的 AbortError）：
      // 不能据此认定会话失效，按暂时性失败处理，保留会话不登出
      throw new ApiError('登录续期中断，请稍后重试', 0, 'refresh_retryable', true)
    }
    // 续期确认会话失效（401）或账号状态终止（403）：清理并交给跳转回调
    config.clearTokens()
    config.onUnauthorized()
    throw new ApiError('登录状态已过期', 401, 'unauthorized')
  }

  const fresh = config.getTokens()
  const replayed = await config.fetchImpl(config.baseUrl + path, {
    ...options,
    credentials: 'include',
    headers: buildHeaders(fresh.accessToken ?? undefined, options.headers),
  })
  return finishOrRaw<T>(replayed, options)
}

/** rawResponse 模式：2xx 直接返回原始 Response；错误仍走统一壳解析 */
function finishOrRaw<T>(response: Response, options: RequestOptions): Promise<ApiResult<T>> {
  if (options.rawResponse && response.ok) {
    return Promise.resolve({ data: response as unknown as T, response })
  }
  return finish<T>(response, options)
}

/** REST 便捷封装：直接返回 data */
export async function apiGet<T>(path: string, options: RequestOptions = {}): Promise<T> {
  return (await apiRequest<T>(path, { ...options, method: 'GET' })).data
}

export async function apiPost<T>(
  path: string,
  body?: unknown,
  options: RequestOptions = {},
): Promise<T> {
  return (
    await apiRequest<T>(path, {
      ...options,
      method: 'POST',
      body: body === undefined ? undefined : JSON.stringify(body),
      headers: { 'Content-Type': 'application/json', ...options.headers },
    })
  ).data
}

export async function apiPatch<T>(
  path: string,
  body: unknown,
  options: RequestOptions = {},
): Promise<T> {
  return (
    await apiRequest<T>(path, {
      ...options,
      method: 'PATCH',
      body: JSON.stringify(body),
      headers: { 'Content-Type': 'application/json', ...options.headers },
    })
  ).data
}

export async function apiPut<T>(
  path: string,
  body: unknown,
  options: RequestOptions = {},
): Promise<T> {
  return (
    await apiRequest<T>(path, {
      ...options,
      method: 'PUT',
      body: JSON.stringify(body),
      headers: { 'Content-Type': 'application/json', ...options.headers },
    })
  ).data
}

export async function apiDelete<T>(path: string, options: RequestOptions = {}): Promise<T> {
  return (await apiRequest<T>(path, { ...options, method: 'DELETE' })).data
}
