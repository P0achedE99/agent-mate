<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { AnimatePresence, Motion } from 'motion-v'
import NavList from './NavList.vue'
import { Icon } from '@/components/icons/Icon'
import AppLogo from '@/components/brand/AppLogo.vue'
import { useUiStore } from '@/stores/ui'
import { cn } from '@/lib/utils'

/**
 * 左侧导航：宽屏（≥1280）264px / 收起 72px；中屏（≥768）固定 72px 图标态；
 * 窄屏（<768）变抽屉，由顶栏的菜单按钮唤起（对话页是会话头部里的那个）。
 */
const { t } = useI18n()
const ui = useUiStore()

const railWidth = computed(() => (ui.sidebarCollapsed ? 'w-[72px]' : 'w-[72px] xl:w-[264px]'))

// 弹簧参数取自设计令牌（motion.spring.gentle），与 Android 端共用同一组手感
const spring = { type: 'spring', stiffness: 260, damping: 24, mass: 1 } as const
</script>

<template>
  <!-- 宽/中屏：静态侧栏（收起/中屏为 72px 图标态，禁止溢出） -->
  <aside
    class="hidden h-full min-w-0 shrink-0 flex-col overflow-hidden border-r border-line bg-panel transition-[width] duration-200 ease-standard md:flex"
    :class="railWidth"
  >
    <div class="flex h-14 shrink-0 items-center border-b border-line px-3">
      <AppLogo
        :size="36"
        wordmark
        :wordmark-class="ui.sidebarCollapsed ? 'hidden' : 'hidden xl:block'"
      />
    </div>

    <NavList variant="rail" />

    <!-- 收起/展开只对宽屏（≥1280）有意义：中屏强制图标态，按钮不显示 -->
    <div
      class="hidden shrink-0 border-t border-line p-3 xl:flex"
      :class="ui.sidebarCollapsed ? 'justify-center' : 'justify-start'"
    >
      <button
        type="button"
        class="flex h-10 w-full items-center gap-3 rounded-control px-2.5 text-14 font-medium text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
        :class="ui.sidebarCollapsed ? 'justify-center' : 'justify-center xl:justify-start'"
        :title="ui.sidebarCollapsed ? t('nav.expand') : t('nav.collapse')"
        :aria-label="ui.sidebarCollapsed ? t('nav.expand') : t('nav.collapse')"
        @click="ui.toggleSidebar()"
      >
        <Icon :name="ui.sidebarCollapsed ? 'chevronRight' : 'chevronLeft'" :size="18" />
        <span :class="cn(ui.sidebarCollapsed ? 'hidden' : 'hidden xl:block')">
          {{ t('nav.collapse') }}
        </span>
      </button>
    </div>
  </aside>

  <!-- 窄屏：抽屉 + 遮罩 -->
  <Transition name="fade">
    <div
      v-if="ui.sidebarMobileOpen"
      class="fixed inset-0 z-40 bg-black/40 md:hidden"
      aria-hidden="true"
      @click="ui.closeMobileSidebar()"
    />
  </Transition>
  <AnimatePresence>
    <Motion
      v-if="ui.sidebarMobileOpen"
      :initial="{ x: -280 }"
      :animate="{ x: 0 }"
      :exit="{ x: -280 }"
      :transition="spring"
      class="fixed inset-y-0 left-0 z-50 flex w-[264px] flex-col border-r border-line bg-panel shadow-e3 md:hidden"
    >
      <div class="flex h-14 shrink-0 items-center justify-between border-b border-line px-3">
        <AppLogo :size="36" wordmark />
        <button
          type="button"
          class="flex size-9 items-center justify-center rounded-control text-fg-secondary hover:bg-panel-secondary hover:text-fg"
          :aria-label="t('topbar.menu')"
          @click="ui.closeMobileSidebar()"
        >
          <Icon name="x" :size="18" />
        </button>
      </div>
      <NavList variant="drawer" />
    </Motion>
  </AnimatePresence>
</template>
