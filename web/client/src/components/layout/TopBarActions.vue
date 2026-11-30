<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import BellIcon from '@/components/notifications/BellIcon.vue'
import { useThemeStore } from '@/stores/theme'
import { useUiStore } from '@/stores/ui'
import { useInboxStore } from '@/stores/inbox'

/**
 * 顶栏右侧的操作按钮组：通知铃铛（未读角标）、主题切换、快捷键帮助、
 * 上下文面板开关。从 TopBar 抽出以便对话页的会话头部复用同一组按钮
 * （对话页不渲染全局顶栏，但右侧操作必须原样可用）。
 */
const { t } = useI18n()
const theme = useThemeStore()
const ui = useUiStore()
const router = useRouter()
// 角标与侧栏「收件箱」入口共用同一份 /inbox/summary（stores/inbox.ts），不各拉各的
const inbox = useInboxStore()

/** 角标数字：99+ 封顶，超过的进通知页看；可读文本走 aria-label */
const unreadBadge = computed(() =>
  inbox.summary.unread > 99 ? '99+' : String(inbox.summary.unread),
)
const bellLabel = computed(() =>
  inbox.summary.unread > 0
    ? t('topbar.notificationsUnread', { count: inbox.summary.unread })
    : t('topbar.notifications'),
)

function openNotifications() {
  void router.push('/notifications')
}

// 布局壳只在登录后挂载操作区：这里补拉一次未读数，之后的增减全走 store
onMounted(() => {
  void inbox.ensureLoaded()
})

/** 主题按钮 = 一键切到与当前相反的状态（亮色下是月亮+「切换为深色」）；
 *  亮/暗/跟随系统三态的完整选择保留在外观设置里 */
const themeIcon = computed(() => (theme.resolved === 'light' ? 'moon' : 'sun'))
const themeLabel = computed(() =>
  theme.resolved === 'light' ? t('topbar.themeToDark') : t('topbar.themeToLight'),
)

function toggleTheme() {
  theme.setMode(theme.resolved === 'light' ? 'dark' : 'light')
}
</script>

<template>
  <!-- 包一层保持与原先顶栏里相同的按钮间距（原顶栏 gap-1）；
       shrink-0 防止被 flex 兄弟（标题等）挤压 -->
  <div class="flex shrink-0 items-center gap-1">
    <!-- 通知铃铛：角标数字与收件箱摘要一致（inbox store）；点击进通知中心 -->
    <button
      type="button"
      class="relative inline-flex size-9 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg"
      :title="bellLabel"
      :aria-label="bellLabel"
      data-testid="topbar-notifications"
      @click="openNotifications"
    >
      <BellIcon :size="18" />
      <!-- 角标只做视觉数字（99+ 封顶）；未读数的可读文本在按钮的 aria-label 里 -->
      <span
        v-if="inbox.summary.unread > 0"
        class="absolute -right-0.5 -top-0.5 inline-flex min-w-[18px] items-center justify-center rounded-full bg-danger px-1 text-11 font-medium leading-[18px] text-white"
        aria-hidden="true"
        data-testid="topbar-notifications-badge"
      >
        {{ unreadBadge }}
      </span>
    </button>

    <button
      type="button"
      class="inline-flex size-9 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg"
      :title="themeLabel"
      :aria-label="themeLabel"
      @click="toggleTheme"
    >
      <Icon :name="themeIcon" :size="18" />
    </button>
    <button
      type="button"
      class="inline-flex size-9 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg"
      :aria-label="t('shortcuts.title')"
      :title="t('shortcuts.title')"
      data-testid="shortcuts-help-button"
      @click="ui.openShortcutsHelp()"
    >
      <Icon name="keyboard" :size="18" />
    </button>
    <button
      type="button"
      class="inline-flex size-9 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg"
      :aria-label="t('topbar.contextPanel')"
      :aria-pressed="ui.contextPanelOpen"
      @click="ui.toggleContextPanel()"
    >
      <Icon name="panelRight" :size="18" />
    </button>
  </div>
</template>
