/**
 * 通知角标 store（N7）：维护「全部未读数」这一个数字，顶栏铃铛与通知页共用。
 *
 * 口径与后端契约一致：unread_count 是该用户的全部未读，不受筛选与翻页影响。
 * SSE `notification.received` 由 sync store 分发到这里（applyReceived），页面在
 * 后台时角标也不丢事件；通知页自己的列表刷新通过订阅 onSyncNotificationReceived。
 */
import { defineStore } from 'pinia'
import { apiListNotifications, type NotificationItem } from '@/api/notifications'

export const useNotificationsStore = defineStore('notifications', {
  state: () => ({
    /** 全部未读数（角标口径恒定，本地增减即可，不必每次翻页重拉） */
    unreadCount: 0,
    /** 是否已经拉过一次未读数（顶栏挂载时补拉一次） */
    loaded: false,
    /** 防止并发 ensureLoaded 重复请求 */
    loading: false,
    /** 在途校准请求数：>0 说明还有快照没回来，本地增减要先记账（见 pendingDelta） */
    pendingCalibrations: 0,
    /**
     * 在途校准期间的本地净变化（SSE +1、已读 -1…）。服务端快照的 unread_count
     * 是请求发出时刻的旧口径，应用时要把这笔补上，否则在途的新通知会被旧值
     * 「吃掉」（角标少 1）。最后一个快照落地后清账。
     */
    pendingDelta: 0,
    /**
     * 校准序号：每发出一份快照请求时递增，响应带着自己的序号回来，落地时只有
     * 仍是最新序号的快照才被采用——旧快照（它之后又发起了更新的校准）口径必然
     * 更旧，应用它会把在途增量重复计入。reset() 递增它兼作代次：旧账号在途的
     * 响应随之作废，不会复活旧角标。
     */
    calibrationSeq: 0,
    /** 最新一次发出校准那一刻的 pendingDelta：应用最新快照时只补它之后的增量 */
    latestBaseline: 0,
    /**
     * 重连补发屏蔽线（ISO 时刻）：断线重连回 open 的时刻。服务端随后的
     * Last-Event-ID 补发是「重连快照里已经算过」的离线通知（created_at 不晚于
     * 该时刻），只进列表、不进角标账本，否则角标会「快照 + k」虚高。保留到
     * 下次重连覆盖或 reset 清除——补发可能晚于快照落地，不能提前撤销。服务端
     * 时钟略慢于本机时，重连后新通知的 created_at 理论上可能早于屏蔽线而被
     * 漏计，属可接受代价（下一次校准会纠正）。
     */
    replayCutoff: null as string | null,
  }),

  actions: {
    /** 标记一次校准请求开始（发出请求前调用）；返回本次校准的序号供落地时核对 */
    beginCalibrate(): number {
      this.pendingCalibrations += 1
      this.calibrationSeq += 1
      this.latestBaseline = this.pendingDelta
      return this.calibrationSeq
    },

    /** 请求失败或响应被竞态丢弃时解除在途标记，不应用任何值 */
    cancelCalibrate() {
      this.pendingCalibrations = Math.max(0, this.pendingCalibrations - 1)
    },

    /**
     * 用服务端快照校准角标：快照值 + 这份快照发出之后的本地净变化。序号不是
     * 当前值的快照（其后又有更新的校准发出，或中间发生过 reset）直接丢弃——
     * 顶栏补拉与通知页首屏可能同时各发一份，旧的那份先落地时若也应用，
     * 两份快照之间夹的增量会被重复计入。
     */
    applyServerCount(serverCount: number, seq: number) {
      this.cancelCalibrate()
      if (seq !== this.calibrationSeq) return
      this.unreadCount = Math.max(0, serverCount + this.pendingDelta - this.latestBaseline)
      if (this.pendingCalibrations === 0) this.pendingDelta = 0
    },

    /** 记下重连时刻：此前的推送只进列表不进角标（sync 重连回 open 时调用） */
    beginReplayCutoff(cutoff: string) {
      this.replayCutoff = cutoff
    },

    /** 从服务端校准未读数（首次进入布局壳时调用） */
    async refresh() {
      this.loading = true
      const seq = this.beginCalibrate()
      try {
        // page_size=1 只为拿 unread_count：契约保证它不受翻页影响
        const result = await apiListNotifications({ page: 1, pageSize: 1 })
        this.applyServerCount(result.unreadCount, seq)
        this.loaded = true
      } catch (e) {
        this.cancelCalibrate()
        throw e
      } finally {
        this.loading = false
      }
    },

    /** 只在还没拉过时补拉；重复挂载不重复请求。补拉是尽力而为：失败不打扰
     * 用户（顶栏挂载时调用，这里不该冒出未处理的异常），列表页加载时会再校准 */
    async ensureLoaded() {
      if (this.loaded || this.loading) return
      try {
        await this.refresh()
      } catch {
        /* 忽略：角标维持现值，等下一次校准 */
      }
    },

    /** 收到新通知（SSE）：未读才计数，防止已读通知重复推送时虚增；
     * 有快照在途时这笔增量还没体现在任何快照里，要记进 pendingDelta。
     * 重连补发的离线通知已计入随后落地的重连快照：不进角标账本，否则
     * 「快照 + 补发」会多记 k（列表插入由 sync 的订阅者负责，不受影响） */
    applyReceived(item: NotificationItem) {
      if (this.replayCutoff !== null && item.createdAt <= this.replayCutoff) return
      if (item.readAt == null) {
        this.unreadCount += 1
        if (this.pendingCalibrations > 0) this.pendingDelta += 1
      }
    },

    /** 一条通知被标记已读：仅当它确实是未读时才递减 */
    onMarkedRead(wasUnread: boolean) {
      if (!wasUnread) return
      this.unreadCount = Math.max(0, this.unreadCount - 1)
      if (this.pendingCalibrations > 0) this.pendingDelta -= 1
    },

    /** 全部已读：服务端一次性置完，本地直接归零 */
    onAllRead() {
      if (this.pendingCalibrations > 0) this.pendingDelta -= this.unreadCount
      else this.pendingDelta = 0
      this.unreadCount = 0
    },

    /** 删除一条通知：未读被删也要递减 */
    onDeleted(item: NotificationItem) {
      if (item.readAt == null) {
        this.unreadCount = Math.max(0, this.unreadCount - 1)
        if (this.pendingCalibrations > 0) this.pendingDelta -= 1
      }
    },

    /** 登出/换账号时清零，避免下个账号看到旧角标；递增校准序号作废在途的
     * 旧代次快照——reset 后旧响应落地不得复活旧账号的计数 */
    reset() {
      this.unreadCount = 0
      this.loaded = false
      this.loading = false
      this.pendingCalibrations = 0
      this.pendingDelta = 0
      this.calibrationSeq += 1
      this.latestBaseline = 0
      this.replayCutoff = null
    },
  },
})
