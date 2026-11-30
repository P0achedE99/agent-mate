/**
 * 用户对话偏好（调试模式开关）的前端共享来源：设置页与对话页共用同一份
 * 响应式状态。对话页只在首次需要（助手消息要渲染「运行轨迹」入口）时取
 * 一次偏好，失败按关闭处理、静默——轨迹接口本身也以服务端的开关为准，
 * 客户端这里的值只决定要不要显示入口。
 */
import { defineStore } from 'pinia'
import { apiGetPreferences } from '@/api/auth'

export const usePreferencesStore = defineStore('preferences', {
  state: () => ({
    /** 调试模式开关（默认关闭） */
    debugMode: false,
    /** 是否已经取过一次偏好：无论成败都只取一次，失败保持关闭不重试 */
    loaded: false,
  }),

  actions: {
    /** 首次需要时拉一次偏好；已拉过（或正在拉）直接返回 */
    async ensureLoaded(): Promise<void> {
      if (this.loaded) return
      this.loaded = true
      try {
        const prefs = await apiGetPreferences()
        this.debugMode = prefs.debugMode
      } catch {
        // 静默降级：读取失败按关闭处理，不影响对话页其它功能
        this.debugMode = false
      }
    },

    /** 设置页保存后回写共享状态（保存成功以服务端归一结果为准） */
    setDebugMode(value: boolean) {
      this.debugMode = value
      this.loaded = true
    },
  },
})
