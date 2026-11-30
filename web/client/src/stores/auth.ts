import { defineStore } from 'pinia'
import type { RouteLocationNormalizedLoaded } from 'vue-router'
import {
  apiListDevices,
  apiLogin,
  apiLogout,
  type LoginInput,
  type UserProfile,
} from '@/api/auth'
import { apiGetCurrentUser } from '@/api/users'
import {
  ApiError,
  clearCurrentDeviceId,
  clearTokens,
  getCurrentDeviceId,
  hasSession,
  refreshSession,
  saveCurrentDeviceId,
  saveTokens,
} from '@/api/client'
import router, { isPublicRoute } from '@/router'
import { toast } from 'vue-sonner'
import { resetAttachmentUrlCache } from '@/lib/chat/attachment-url'
import { clearAllDrafts, clearUserDrafts } from '@/lib/chat/draft-store'

/**
 * 登录态：用户信息只在内存；访问令牌在内存、刷新令牌由服务端经 HttpOnly
 * Cookie 管理与轮换（前端只持一个非敏感的 am.session 标记判断能否恢复）。
 *
 * 启动时（路由守卫触发）先按 Cookie 里的刷新令牌续期再取当前用户；失败则
 * 清理凭证进入游客态，由守卫送回登录页。
 *
 * 失败要分两类（不能一律清令牌登出）：
 * - 刷新接口明确 401（令牌无效/过期/吊销/重放）或 403（账号停用/注销）→
 *   清令牌进游客态；
 * - 网络中断、5xx、429 等暂时性失败 → 保留会话，进入 reconnecting 态，
 *   自动指数退避重试（有上限），界面显示「正在重新连接」和手动重试按钮；
 *   期间不跳登录页，连上后恢复已登录。
 */
export const useAuthStore = defineStore('auth', {
  state: () => ({
    user: null as UserProfile | null,
    /** booting：启动刷新进行中；authed：已登录；guest：未登录；
     *  reconnecting：令牌仍在，但服务器暂时连不上，正在重试 */
    status: 'booting' as 'booting' | 'authed' | 'guest' | 'reconnecting',
    /** 启动流程只跑一次的 Promise（放 state 里，避免模块级变量跨 pinia 实例泄漏） */
    bootPromise: null as Promise<void> | null,
    /** 邀请制：首次登录必须先设置新密码（登录/启动流程与 11109 钩子置位） */
    mustChangePassword: false,
  }),
  getters: {
    isAuthenticated: (state) => state.status === 'authed' && state.user !== null,
    /** 布局壳据此显示整屏加载/重连，而不是放行进受保护页面 */
    pending: (state) => state.status === 'booting' || state.status === 'reconnecting',
  },
  actions: {
    /**
     * 幂等的启动流程：有刷新令牌就续期并取当前用户。
     * target 是守卫正在前往的路由：首次导航期间 currentRoute 还没解析完，
     * 公开页判定必须以「要去的页面」为准（分享页链接首访就是这条路径）。
     */
    bootstrap(target?: RouteLocationNormalizedLoaded): Promise<void> {
      this.bootPromise ??= this.doBootstrap(target).catch(() => {
        /* 失败已在 doBootstrap 里归类处理（游客态或重连态） */
      })
      return this.bootPromise
    },
    async doBootstrap(target?: RouteLocationNormalizedLoaded): Promise<void> {
      this.stopReconnectTimer()
      if (!hasSession()) {
        // 启动即确认游客态：此时 user 为空，按用户清草稿的路走不到，直接清全部
        clearAllDrafts()
        this.status = 'guest'
        return
      }
      // 阶段一：续期。只有 401（令牌失效）或 403（账号停用/注销）才清会话；
      // 网络/5xx/429 进重连态
      try {
        await refreshSession()
      } catch (error) {
        if (error instanceof ApiError && error.retryable) {
          this.user = null
          this.status = 'reconnecting'
          this.scheduleReconnect()
          return
        }
        this.resetToGuest()
        // 确定性失败要给用户一个明确的提示并送回登录页；公开页（分享页等）
        // 不打扰访客，与下方取当前用户失败的口径一致
        const anchor = target ?? router.currentRoute.value
        if (!isPublicRoute(anchor)) {
          toast.error('登录已过期，请重新登录')
          void router.push({ name: 'login' })
        }
        return
      }
      // 阶段二：取当前用户。令牌有效，401/403（如账号被停用）明确终止重连回登录页
      // 公开页锚点：守卫传入的目标路由优先，重连等无目标场景退回当前路由
      const anchor = target ?? router.currentRoute.value
      try {
        this.user = await apiGetCurrentUser()
        this.mustChangePassword = this.user.mustChangePassword
        this.status = 'authed'
        reconnectAttempts = 0 // P2-1：只有成功才清零退避
        // 会话恢复后也认一下自己的设备：本地标记被清过时补记（已记则跳过）
        void this.rememberCurrentDevice()
        if (this.mustChangePassword) {
          // 公开页（分享页等）不强制跳改密：不打断访客正在看的内容，
          // 等进入受保护页时由路由守卫拦去改密页
          if (!isPublicRoute(anchor)) {
            void router.push({ name: 'first-password' })
          }
        }
      } catch (error) {
        if (error instanceof ApiError && (error.status === 401 || error.status === 403)) {
          const onPublicRoute = isPublicRoute(anchor)
          this.resetToGuest()
          // 公开页只清理本地登录态：访客不该被送登录页，也不该看到登录态报错
          if (onPublicRoute) return
          toast.error(error.message)
          void router.push({ name: 'login' })
          return
        }
        this.user = null
        this.status = 'reconnecting'
        this.scheduleReconnect()
      }
    },
    /** 手动重试（重连横幅上的按钮）；自动重试也走这里 */
    async reconnect(): Promise<void> {
      this.stopReconnectTimer()
      await this.doBootstrap()
    },
    // ---- 自动重试（指数退避，时间有上限；定时器放模块级，不进响应式 state） ----
    scheduleReconnect() {
      if (reconnectTimer !== null) return
      // 指数退避 + 抖动（P2-1）：避免恢复瞬间所有客户端同时涌入
      const base = Math.min(RECONNECT_BASE_MS * 2 ** reconnectAttempts, RECONNECT_MAX_MS)
      const delay = Math.round(base * (0.7 + Math.random() * 0.6))
      reconnectAttempts += 1
      reconnectTimer = setTimeout(() => {
        reconnectTimer = null
        void this.reconnect()
      }, delay)
    },
    stopReconnectTimer() {
      // P2-1：只清定时器；退避计数仅在重连成功或回到游客态时清零
      if (reconnectTimer !== null) {
        clearTimeout(reconnectTimer)
        reconnectTimer = null
      }
    },
    async login(input: LoginInput) {
      const session = await apiLogin(input)
      // 刷新令牌已由服务端放进 HttpOnly Cookie：本地只存访问令牌与会话标记
      saveTokens({ accessToken: session.token.accessToken })
      this.user = session.user
      this.mustChangePassword = session.user.mustChangePassword
      this.status = 'authed'
      this.stopReconnectTimer()
      // 登录响应（契约 AuthSession）不带设备 ID，记设备走设备列表的 is_current；
      // 不阻塞登录跳转，device.revoked 到达前通常早已完成
      void this.rememberCurrentDevice()
      return session
    },

    /**
     * 记住本机设备 ID（device.revoked 据此判断被下线的是不是本机）：
     * 登录响应里没有设备字段，从设备列表里取 is_current 的那台。已知就不再
     * 发请求（页面刷新后从非敏感标记恢复）；失败静默——留空时 sync store 有
     * 查列表的兜底判定。只取第一页：当前设备刚活跃过，按最近活跃倒序必在首位。
     */
    async rememberCurrentDevice(): Promise<void> {
      if (getCurrentDeviceId()) return
      try {
        const page = await apiListDevices({ page: 1, pageSize: 20 })
        const current = page.list.find((device) => device.isCurrent)
        if (current) saveCurrentDeviceId(current.id)
      } catch {
        /* 取不到就留空，见上 */
      }
    },
    /** 登出：先调接口吊销刷新令牌，无论成败都清理本地状态，然后回登录页（P1-1） */
    async logout(allDevices = false) {
      this.stopReconnectTimer()
      try {
        await apiLogout(allDevices)
      } catch {
        /* 令牌已失效等场景下接口会失败，本地照常清理 */
      }
      this.resetToGuest()
      resetAttachmentUrlCache()
      void router.push({ name: 'login' })
    },

    /** 清空登录态进游客态（登出、被其他设备下线共用；P1-2） */
    resetToGuest() {
      this.stopReconnectTimer()
      reconnectAttempts = 0
      // B7：登出/被下线时清掉这个用户的会话草稿（先取 ID，再清 user）；
      // user 为空（启动失败等）时退化为清全部，保证不留任何草稿
      if (this.user?.id) clearUserDrafts(this.user.id)
      else clearAllDrafts()
      clearTokens()
      // 设备身份随登录态走（clearTokens 的默认实现已一并清，这里显式再清一次：
      // 测试注入的 clearTokens 实现不一定带上设备标记）
      clearCurrentDeviceId()
      this.user = null
      this.status = 'guest'
      this.bootPromise = null
      this.mustChangePassword = false
    },

    /** 邀请制：收到 403/11109 时置位（由 client 钩子调用） */
    markMustChangePassword() {
      this.mustChangePassword = true
      if (this.user) this.user = { ...this.user, mustChangePassword: true }
    },

    /** 首次改密成功：解除强制状态 */
    completePasswordChange(user: UserProfile) {
      this.user = user
      this.mustChangePassword = false
      this.status = 'authed'
    },
    /** 资料修改后同步内存中的用户 */
    setUser(user: UserProfile) {
      this.user = user
    },
  },
})

/** 重连退避参数与定时器（模块级：不进响应式 state，避免被序列化） */
const RECONNECT_BASE_MS = 1000
const RECONNECT_MAX_MS = 30_000
let reconnectTimer: ReturnType<typeof setTimeout> | null = null
let reconnectAttempts = 0
