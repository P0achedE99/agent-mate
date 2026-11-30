/**
 * 收件箱计数 store（M4）：维护 /inbox/summary 一份摘要，侧栏「收件箱」入口
 * 角标与顶栏铃铛共用这一个数据源（不再各拉各的）。
 *
 * SSE notification.received 由 sync store 分发到这里（applyReceived）增量记数；
 * 收件箱页的增删改查动作之后整份重拉校准（archive 会改变「未归档未读」口径，
 * 本地推不出来）。登录态变化由 sync stop → reset 清零。
 */
import { defineStore } from 'pinia'
import { apiGetInboxSummary, type InboxSummary } from '@/api/inbox'

export const useInboxStore = defineStore('inbox', {
  state: () => ({
    summary: {
      unread: 0,
      openTotal: 0,
      openConfirms: 0,
      openReminders: 0,
      byKind: {} as Record<string, number>,
    } as InboxSummary,
    /** 是否已经拉过一次摘要（布局壳挂载时补拉） */
    loaded: false,
    loading: false,
  }),
  actions: {
    /** 从服务端重拉摘要；失败抛给调用方决定是否打扰用户 */
    async refresh() {
      this.loading = true
      try {
        this.summary = await apiGetInboxSummary()
        this.loaded = true
      } finally {
        this.loading = false
      }
    },

    /** 只在还没拉过时补拉；尽力而为：失败维持现值，等下一次校准 */
    async ensureLoaded() {
      if (this.loaded || this.loading) return
      try {
        await this.refresh()
      } catch {
        /* 忽略：角标维持现值 */
      }
    },

    /**
     * 收到新通知（SSE）：新通知必是收件箱内的未处理未读，未读与未处理计数 +1。
     * byKind 的分类计数不在这里增（kind 由服务端从 type 映射，客户端不重复这份
     * 映射表）；收件箱页与下次 refresh() 会用服务端摘要校准。
     */
    applyReceived() {
      this.summary.unread += 1
      this.summary.openTotal += 1
    },

    /** 登出/换账号时清零，避免下个账号看到旧角标 */
    reset() {
      this.summary = {
        unread: 0,
        openTotal: 0,
        openConfirms: 0,
        openReminders: 0,
        byKind: {},
      }
      this.loaded = false
      this.loading = false
    },
  },
})
