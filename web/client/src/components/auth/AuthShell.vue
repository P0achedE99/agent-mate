<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import AppLogo from '@/components/brand/AppLogo.vue'

/** 登录页共用版式：宽屏左侧品牌区，窄屏顶部品牌条 + 居中表单 */
const { t } = useI18n()

const POINTS = ['brandPoint1', 'brandPoint2', 'brandPoint3'] as const
</script>

<template>
  <div class="flex min-h-dvh bg-app">
    <!-- 品牌区（仅宽屏）：渐变只做一处光晕点缀，遵守克制的色彩原则 -->
    <aside
      class="relative hidden w-[42%] max-w-[560px] flex-col justify-between overflow-hidden border-r border-line bg-panel p-10 lg:flex"
    >
      <!-- 亮色主题下品牌区也是浅色底，所以用底板形态的标志 -->
      <AppLogo :size="40" wordmark wordmark-size="lg" />

      <div class="space-y-8">
        <h2 class="text-24 font-semibold leading-8 text-fg">{{ t('auth.brandSlogan') }}</h2>
        <ul class="space-y-4">
          <li
            v-for="point in POINTS"
            :key="point"
            class="flex items-center gap-3 text-15 leading-6 text-fg-secondary"
          >
            <Icon name="checkCircle" :size="18" class="text-primary" />
            <span>{{ t(`auth.${point}`) }}</span>
          </li>
        </ul>
      </div>

      <p class="text-12 text-fg-placeholder">© 2026 AgentMate</p>
      <div
        class="pointer-events-none absolute -right-24 -bottom-24 size-72 rounded-full bg-gradient-to-br from-gradient-from/25 to-gradient-to/25 blur-3xl"
      />
    </aside>

    <main class="flex min-w-0 flex-1 flex-col">
      <!-- 窄屏品牌条 -->
      <div class="flex items-center p-6 lg:hidden">
        <AppLogo :size="36" wordmark />
      </div>

      <div class="flex flex-1 items-center justify-center px-5 pb-10 lg:pb-6">
        <div class="w-full max-w-[400px]">
          <slot />
        </div>
      </div>
    </main>
  </div>
</template>
