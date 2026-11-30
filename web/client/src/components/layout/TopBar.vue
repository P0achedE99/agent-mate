<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { useMediaQuery } from '@vueuse/core'
import { Icon } from '@/components/icons/Icon'
import TopBarActions from '@/components/layout/TopBarActions.vue'
import { useUiStore } from '@/stores/ui'

/**
 * 顶栏：窄屏唤起抽屉、宽屏收起时的「展开侧栏」入口、应用名标题，
 * 右侧操作按钮组（铃铛/主题/快捷键/上下文面板）在 TopBarActions。
 * 对话页不渲染顶栏（标题由 ConversationView 自己的头部承担，避免会话名
 * 上下叠两条栏），由会话头部复用 TopBarActions。
 */
const { t } = useI18n()
const ui = useUiStore()
const route = useRoute()

// 对话页只保留一条头部栏：整个顶栏让位给 ConversationView 的会话头部
const isConversationRoute = computed(() => route.name === 'conversation')

/**
 * 顶栏标题：路由 meta.title 带文案键（设置类子页等）就显示页面名，否则回落
 * 应用名——设置页顶栏常年显示「AgentMate」看不出在哪页（界面验收）
 */
const pageTitle = computed(() => {
  const key = route.meta?.title
  return typeof key === 'string' && key !== '' ? t(key) : t('common.appName')
})

/** 宽屏（≥1280）且侧栏处于收起态时，顶栏提供醒目的展开入口 */
const wideScreen = useMediaQuery('(min-width: 1280px)')
const showExpandButton = computed(() => wideScreen.value && ui.sidebarCollapsed)
</script>

<template>
  <header v-if="!isConversationRoute" class="flex h-14 shrink-0 items-center gap-1 border-b border-line px-2 md:px-4">
    <button
      type="button"
      class="inline-flex size-9 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg md:hidden"
      :aria-label="t('topbar.menu')"
      @click="ui.openMobileSidebar()"
    >
      <Icon name="menu" :size="18" />
    </button>

    <!-- 宽屏收起时的醒目展开入口（中屏图标态不显示，避免误导） -->
    <button
      v-if="showExpandButton"
      type="button"
      data-testid="topbar-expand-sidebar"
      class="inline-flex size-9 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
      :aria-label="t('nav.expand')"
      :title="t('nav.expand')"
      @click="ui.sidebarCollapsed = false"
    >
      <Icon name="chevronLeft" :size="18" />
    </button>

    <div class="min-w-0 flex-1">
      <p class="truncate px-2 text-14 font-medium text-fg">{{ pageTitle }}</p>
    </div>

    <TopBarActions />
  </header>
</template>
