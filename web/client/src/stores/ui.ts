import { defineStore } from 'pinia'

/** 界面偏好落盘键 */
const SIDEBAR_KEY = 'am.ui.sidebar-collapsed'
const CONTEXT_KEY = 'am.ui.context-panel'

function readFlag(key: string, fallback: boolean): boolean {
  try {
    const stored = localStorage.getItem(key)
    return stored === null ? fallback : stored === '1'
  } catch {
    return fallback
  }
}

function writeFlag(key: string, value: boolean) {
  try {
    localStorage.setItem(key, value ? '1' : '0')
  } catch {
    /* 忽略写失败 */
  }
}

export const useUiStore = defineStore('ui', {
  state: () => ({
    /** 宽屏（≥1280）导航栏收起为图标态；中屏强制图标态，窄屏走抽屉 */
    sidebarCollapsed: readFlag(SIDEBAR_KEY, false),
    /** 窄屏（<768）抽屉开关 */
    sidebarMobileOpen: false,
    /** 右侧上下文面板开关 */
    contextPanelOpen: readFlag(CONTEXT_KEY, false),
    /** 快捷键说明面板（W4）：布局壳里的对话框，顶栏按钮与快捷键都能打开 */
    shortcutsHelpOpen: false,
    /** 命令面板（Ctrl/Cmd+K）：全局搜索 + 快速动作，布局壳统一承载 */
    commandPaletteOpen: false,
    /**
     * 跨组件动作信号（W4）：快捷键在布局壳里触发，落点在侧栏与会话视图里，
     * 用自增计数当一次性信号，与 chat-context store 的桥接做法一致。
     */
    searchFocusTick: 0,
    agentSwitcherTick: 0,
    stopGenerationTick: 0,
  }),
  actions: {
    toggleSidebar() {
      this.sidebarCollapsed = !this.sidebarCollapsed
      writeFlag(SIDEBAR_KEY, this.sidebarCollapsed)
    },
    openMobileSidebar() {
      this.sidebarMobileOpen = true
    },
    closeMobileSidebar() {
      this.sidebarMobileOpen = false
    },
    toggleContextPanel() {
      this.contextPanelOpen = !this.contextPanelOpen
      writeFlag(CONTEXT_KEY, this.contextPanelOpen)
    },
    openShortcutsHelp() {
      this.shortcutsHelpOpen = true
    },
    closeShortcutsHelp() {
      this.shortcutsHelpOpen = false
    },
    openCommandPalette() {
      this.commandPaletteOpen = true
    },
    closeCommandPalette() {
      this.commandPaletteOpen = false
    },
    /**
     * 聚焦会话搜索框；窄屏先开抽屉，信号由 ConversationSidebar 消费。
     * Ctrl/Cmd+K 已改绑命令面板，目前没有键位触发这里，保留给侧栏搜索框
     * 的后续入口（侧栏搜索框本身仍保留，只搜标题）。
     */
    focusConversationSearch() {
      // 窄屏（<768）搜索框在会话抽屉里：先开抽屉再聚焦；宽屏直接聚焦
      if (window.matchMedia('(max-width: 767px)').matches) this.sidebarMobileOpen = true
      this.searchFocusTick += 1
    },
    /** 打开当前会话的智能体切换下拉（Ctrl/Cmd+Shift+A）；由 ConversationView 消费 */
    openAgentSwitcher() {
      this.agentSwitcherTick += 1
    },
    /** 停止生成（Esc）；由 ConversationView 消费 */
    requestStopGeneration() {
      this.stopGenerationTick += 1
    },
  },
})
