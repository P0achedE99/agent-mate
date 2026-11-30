<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import ContextPanel from '@/components/layout/ContextPanel.vue'
import SideNav from '@/components/layout/SideNav.vue'
import TopBar from '@/components/layout/TopBar.vue'
import ShortcutsDialog from '@/components/layout/ShortcutsDialog.vue'
import CommandPalette from '@/components/layout/CommandPalette.vue'
import { Button, Spinner } from '@/components/ui'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import { useSyncStore } from '@/stores/sync'
import { useUiStore } from '@/stores/ui'
import { useChatContextStore } from '@/stores/chat-context'
import { handleShortcutEvent } from '@/lib/shortcuts'

/**
 * 布局壳：左侧导航 + 顶栏 + 内容区 + 右侧上下文面板。
 *
 * 登录态还没就绪（启动中 / 重连中）时显示整屏加载或重连界面，
 * 不渲染受保护的内容，也不闪登录页；同步通道随之启停。
 */
const { t } = useI18n()
const auth = useAuthStore()
const sync = useSyncStore()
const ui = useUiStore()
const chatContext = useChatContextStore()
const route = useRoute()
const router = useRouter()

// P1-2：key 只在会话路由保留完整路径——切换会话仍重挂载、不复用旧实例的
// 流式状态；其余页面只用 path，筛选/搜索/页码等查询参数变化不再整页重建
// （搜索框丢焦点、翻页重复请求、闪整页骨架）。其余带查询参数的页面
// （如智能体编辑页的 needProvider）都是跨路径跳转或响应式读取，不依赖重挂载。
const viewKey = computed(() => (route.path.startsWith('/c/') ? route.fullPath : route.path))

// 登录后订阅同步通道；登出或进入重连态时关闭
watch(
  () => auth.status,
  (status) => {
    if (status === 'authed') sync.ensureStarted()
    else sync.stop()
    // P1-1：登出/被下线后落在受保护路由上时立即回登录页（带 redirect），不再白屏
    if (status === 'guest' && route.matched.some((r) => r.meta.requiresAuth)) {
      void router.push({
        name: 'login',
        query: route.fullPath === '/' ? {} : { redirect: route.fullPath },
      })
    }
  },
  { immediate: true },
)

// ---- 全局快捷键（W4）：只在已登录的布局壳内生效；登录页/改密页不在壳内 ----

function onKeydown(event: KeyboardEvent) {
  void handleShortcutEvent(event, {
    isAuthenticated: () => auth.isAuthenticated,
    isGenerating: () => chatContext.generating,
    isNavDrawerOpen: () => ui.sidebarMobileOpen,
    newChat: () => void router.push('/new'),
    openCommandPalette: () => ui.openCommandPalette(),
    // 不在对话页时 ConversationView 没挂载，信号无人消费，自然等于「不做任何事」
    openAgentSwitcher: () => ui.openAgentSwitcher(),
    stopGeneration: () => ui.requestStopGeneration(),
    openShortcutsHelp: () => ui.openShortcutsHelp(),
  })
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div class="flex h-dvh overflow-hidden bg-app text-fg">
    <!-- 启动中：整屏加载，不闪登录页 -->
    <div
      v-if="auth.status === 'booting'"
      class="flex min-h-0 flex-1 flex-col items-center justify-center gap-3"
      data-testid="auth-booting"
    >
      <Spinner :size="20" />
      <p class="text-13 text-fg-secondary">{{ t('common.loading') }}</p>
    </div>

    <!-- 重连中：令牌仍在，只是服务器暂时不可达；给手动重试入口 -->
    <div
      v-else-if="auth.status === 'reconnecting'"
      class="flex min-h-0 flex-1 flex-col items-center justify-center gap-4 px-6 text-center"
      data-testid="auth-reconnecting"
    >
      <Spinner :size="20" class="text-primary" />
      <p class="text-14 text-fg">{{ t('auth.reconnecting') }}</p>
      <p class="text-13 text-fg-secondary">{{ t('auth.reconnectingHint') }}</p>
      <Button variant="secondary" data-testid="auth-retry-connect" @click="auth.reconnect()">
        {{ t('auth.retryConnect') }}
      </Button>
    </div>

    <template v-else-if="auth.status === 'authed'">
      <SideNav />
      <div class="flex min-w-0 flex-1 flex-col">
        <TopBar />
        <div class="flex min-h-0 flex-1">
          <main class="min-w-0 flex-1 overflow-y-auto">
            <!-- P1-5：会话路由按完整路径重挂载，切换会话不复用旧实例的流式状态；
                 其他路由只按 path 挂载（见 viewKey 注释） -->
            <RouterView :key="viewKey" />
          </main>
          <ContextPanel />
        </div>
      </div>
      <ShortcutsDialog />
      <CommandPalette />
    </template>
  </div>
</template>
