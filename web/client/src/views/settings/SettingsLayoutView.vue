<script setup lang="ts">
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { Icon, type IconName } from '@/components/icons/Icon'
import { cn } from '@/lib/utils'

/**
 * 设置区壳：左侧子导航（账号 / 对话偏好 / 服务渠道 / 外观）+ 右侧内容。
 * 子导航在窄屏折叠成顶部横向标签。
 */
const { t } = useI18n()
const route = useRoute()

const SECTIONS: { key: string; to: string; icon: IconName }[] = [
  { key: 'account', to: '/settings/account', icon: 'user' },
  { key: 'chat', to: '/settings/chat', icon: 'message' },
  { key: 'data', to: '/settings/data', icon: 'layers' },
  { key: 'providers', to: '/settings/providers', icon: 'key' },
  { key: 'appearance', to: '/settings/appearance', icon: 'palette' },
]

function isActive(to: string) {
  return route.path.startsWith(to)
}

function linkClass(active: boolean) {
  return cn(
    'flex h-10 items-center gap-3 rounded-control px-3 text-14 font-medium outline-none transition-colors duration-150 ease-standard focus-visible:ring-2 focus-visible:ring-primary/40',
    active
      ? 'bg-primary-soft text-primary'
      : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg',
  )
}
</script>

<template>
  <div class="mx-auto flex w-full max-w-4xl flex-col gap-6 px-4 py-6 md:flex-row md:gap-8 md:px-6">
    <nav class="shrink-0 md:w-52" :aria-label="t('settings.title')">
      <h1 class="px-3 pb-2 text-20 font-semibold text-fg">{{ t('settings.title') }}</h1>
      <!-- 窄屏：横排；宽屏：竖排列表 -->
      <div class="flex gap-1 overflow-x-auto md:flex-col md:overflow-visible">
        <RouterLink
          v-for="section in SECTIONS"
          :key="section.key"
          :to="section.to"
          :class="linkClass(isActive(section.to))"
        >
          <Icon :name="section.icon" :size="18" class="shrink-0" />
          <span class="whitespace-nowrap">{{ t(`settings.nav.${section.key}`) }}</span>
        </RouterLink>
      </div>
    </nav>
    <div class="min-w-0 flex-1">
      <RouterView />
    </div>
  </div>
</template>
