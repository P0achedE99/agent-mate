<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { Icon, type IconName } from '@/components/icons/Icon'
import { useUiStore } from '@/stores/ui'
import { useInboxStore } from '@/stores/inbox'
import { cn } from '@/lib/utils'
import ConversationSidebar from '@/components/conversations/ConversationSidebar.vue'
import { useAuthStore } from '@/stores/auth'

/**
 * 侧栏内容：rail 是静态侧栏（中屏 72px 图标态），drawer 是窄屏抽屉。
 * 会话列表接真实接口；其余未交付的入口保持禁用态占位。
 */
const props = defineProps<{ variant: 'rail' | 'drawer' }>()

const { t } = useI18n()
const ui = useUiStore()
const auth = useAuthStore()
const route = useRoute()
// 收件箱入口的未读角标与顶栏铃铛共用同一份 /inbox/summary
const inbox = useInboxStore()

interface NavEntry {
  key: string
  icon: IconName
  to?: string
  soon?: boolean
}

const FEATURES: NavEntry[] = [
  { key: 'agents', icon: 'sparkles', to: '/agents' },
  { key: 'memory', icon: 'layers', to: '/memory' },
  { key: 'knowledge', icon: 'library', to: '/knowledge' },
  { key: 'tools', icon: 'key', to: '/tools' },
  { key: 'mcp', icon: 'monitor', to: '/mcp' },
  { key: 'stats', icon: 'chart', to: '/stats' },
  { key: 'automations', icon: 'zap', to: '/automations' },
  // 自主任务（T3）：下达目标，子 agent 后台执行
  { key: 'tasks', icon: 'list', to: '/tasks' },
  { key: 'todos', icon: 'checkCircle', to: '/todos' },
  // 统一收件箱（M4）：提醒 / 待确认 / 自动化结果，带未读角标
  { key: 'inbox', icon: 'archive', to: '/inbox' },
  { key: 'voiceNotes', icon: 'mic', to: '/voice-notes' },
  // 笔记（M4）：从回答存笔记的落点
  { key: 'notes', icon: 'pencil', to: '/notes' },
  { key: 'finance', icon: 'wallet', to: '/finance' },
]

/** 管理员分区（仅 admin 可见）：数组驱动，后续入口追加一行即可 */
const ADMIN_LINKS: (NavEntry & { to: string })[] = [
  { key: 'adminUsers', icon: 'user', to: '/admin/users' },
  { key: 'adminSettings', icon: 'settings', to: '/admin/settings' },
  // 运行监控：服务健康、Worker 心跳、队列积压等运行时快照
  { key: 'adminMonitor', icon: 'monitor', to: '/admin/monitor' },
]

const isAdmin = computed(() => auth.user?.role === 'admin')

/** rail 模式下，收起或中屏（<1280）都是图标态：标签一律隐藏。
 *  必须是 computed：收起状态变化时要实时生效（曾因一次性字符串导致收起后文字仍在） */
const labelClass = computed(() =>
  cn(props.variant === 'rail' && (ui.sidebarCollapsed ? 'hidden' : 'hidden xl:block')),
)
const sectionTitleClass = computed(() =>
  // shrink-0：矮窗口下标题不许被压缩，压缩会让 shrink-0 的条目从被压扁的盒子里溢出、盖住别的区域
  cn('shrink-0 px-2.5 pt-5 pb-1 text-12 font-medium text-fg-placeholder', labelClass.value),
)

function itemClass(active: boolean) {
  // rail：中屏强制图标态居中，宽屏展开时左对齐；drawer 一律左对齐
  const alignment =
    props.variant === 'rail'
      ? ui.sidebarCollapsed
        ? 'justify-center'
        : 'justify-center xl:justify-start'
      : 'justify-start'
  return cn(
    'flex h-10 shrink-0 items-center gap-3 rounded-control px-2.5 text-14 font-medium outline-none transition-colors duration-150 ease-standard',
    alignment,
    active
      ? 'bg-primary-soft text-primary'
      : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg',
  )
}
</script>

<template>
  <nav class="flex min-h-0 flex-1 flex-col overflow-hidden px-3 pb-3">
    <!-- min-h-0：nav 本身作为 flex 子项不许把父容器撑大，高度恒等于分到的空间，
         溢出一律由下面的滚动容器消化，再用 overflow-hidden 兜底裁切，保证任何窗口高度下不重叠 -->
    <RouterLink
      to="/new"
      :class="itemClass(route.name === 'new-chat')"
      :title="t('nav.newChat')"
      data-testid="nav-new-chat"
    >
      <Icon name="plus" :size="18" />
      <span :class="labelClass">{{ t('nav.newChat') }}</span>
    </RouterLink>

    <!-- 「最近会话」分区标题移入 ConversationSidebar（主对话卡片之下、历史会话列表之上，
         作为两个区域的分隔）；这里只补回原标题占的上间距。
         会话列表占剩余空间（保底高度在 ConversationSidebar 根节点上），列表自身滚动 -->
    <div class="flex min-h-0 flex-1 flex-col pt-4">
      <ConversationSidebar :variant="variant" />
    </div>

    <!-- 功能 + 设置收进同一个底部容器：自然高度但最多占侧栏一半，放不下在容器内部滚动，
         绝不压到上面的会话列表 -->
    <div class="flex max-h-[50%] min-h-0 flex-col overflow-y-auto" data-testid="nav-lower">
      <p :class="sectionTitleClass">{{ t('nav.features') }}</p>
      <template v-for="entry in FEATURES" :key="entry.key">
        <!-- 已交付的入口用路由链接，其余保持禁用占位 -->
        <RouterLink
          v-if="entry.to"
          :to="entry.to"
          :class="itemClass(route.path.startsWith(entry.to))"
          :title="t(`nav.${entry.key}`)"
        >
          <Icon :name="entry.icon" :size="18" />
          <span :class="labelClass" class="truncate">{{ t(`nav.${entry.key}`) }}</span>
          <!-- 收件箱未读角标（与顶栏铃铛同一数据源；只做视觉数字，可读文本走 title） -->
          <span
            v-if="entry.key === 'inbox' && inbox.summary.unread > 0"
            class="inline-flex min-w-[18px] shrink-0 items-center justify-center rounded-full bg-danger px-1 text-11 font-medium leading-[18px] text-white"
            aria-hidden="true"
            :data-testid="`nav-badge-${entry.key}`"
          >
            {{ inbox.summary.unread > 99 ? '99+' : inbox.summary.unread }}
          </span>
        </RouterLink>
        <button
          v-else
          type="button"
          :title="t('nav.comingSoon')"
          :class="cn(itemClass(false), 'cursor-default opacity-50')"
          :disabled="true"
        >
          <Icon :name="entry.icon" :size="18" />
          <span :class="labelClass" class="truncate">{{ t(`nav.${entry.key}`) }}</span>
        </button>
      </template>

      <!-- 管理员分区：仅 admin 渲染，非管理员完全看不到标题与链接 -->
      <template v-if="isAdmin">
        <p :class="sectionTitleClass" data-testid="nav-admin-section">{{ t('nav.adminSection') }}</p>
        <RouterLink
          v-for="entry in ADMIN_LINKS"
          :key="entry.key"
          :to="entry.to"
          :class="itemClass(route.path.startsWith(entry.to))"
          :title="t(`nav.${entry.key}`)"
          :data-testid="`nav-admin-${entry.key}`"
        >
          <Icon :name="entry.icon" :size="18" />
          <span :class="labelClass" class="truncate">{{ t(`nav.${entry.key}`) }}</span>
        </RouterLink>
      </template>

      <p :class="sectionTitleClass">{{ t('nav.settingsSection') }}</p>
      <RouterLink
        to="/settings/account"
        :class="itemClass(route.path.startsWith('/settings'))"
        :title="t('nav.settings')"
      >
        <Icon name="settings" :size="18" />
        <span :class="labelClass" class="truncate">{{ t('nav.settings') }}</span>
      </RouterLink>
    </div>
  </nav>
</template>
