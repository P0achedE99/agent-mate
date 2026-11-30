<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { Spinner } from '@/components/ui'
import MessageItem from './MessageItem.vue'
import type { BranchInfo } from '@/lib/chat/message-tree'
import type { ChatMessage, FeedbackRating } from '@/api/conversations'

/**
 * 消息列表（B1）：向上分页加载更早消息时保持滚动位置不跳；
 * 贴底时自动跟随新内容，用户上滑后不再拉回并显示「回到底部」。
 */
const props = defineProps<{
  /** 当前展示路径上的消息（根 → 叶，时间正序） */
  path: ChatMessage[]
  /** 各消息的分支信息（仅数量 > 1 的节点有） */
  branches: Record<string, BranchInfo>
  streamingId: string | null
  /** 会话生成锁 */
  conversationGenerating: boolean
  /** 当前智能体的主题色（跟随头像）：助手气泡的点缀色；没有时按全局样式渲染 */
  agentThemeColor?: string | null
  loadingEarlier: boolean
  hasEarlier: boolean
}>()

const emit = defineEmits<{
  'load-earlier': []
  regenerate: [messageId: string]
  delete: [messageId: string]
  feedback: [messageId: string, rating: FeedbackRating]
  branch: [messageId: string, siblingId: string]
  'edit-start': [messageId: string]
  'edit-save': [messageId: string, content: string]
  'edit-cancel': []
}>()

const { t } = useI18n()

const scroller = ref<HTMLElement | null>(null)
const pinnedToBottom = ref(true)
const editingId = ref<string | null>(null)
const lastPathLength = ref(0)

const nearBottom = computed(() => pinnedToBottom.value)

function onScroll() {
  const el = scroller.value
  if (!el) return
  const distance = el.scrollHeight - el.scrollTop - el.clientHeight
  pinnedToBottom.value = distance < 80
}

function scrollToBottom() {
  const el = scroller.value
  if (!el) return
  el.scrollTop = el.scrollHeight
}

/** 新消息到达时贴底跟随；上滑状态不打扰 */
watch(
  () => props.path.length,
  (length, previous) => {
    const grew = length > (previous ?? 0)
    lastPathLength.value = length
    if (grew && pinnedToBottom.value) void nextTick(scrollToBottom)
  },
)

/** 流式正文增长时贴底跟随；上滑状态不打扰。
 * 工具调用数必须在键里：tool.call 到达时过程行先渲染出来（列表增高）而
 * 正文未增，缺了它视图就不跟随。确认卡的可见性不靠这里：真实事件顺序是
 * 先 tool.call（登记记录，length 变化）后 confirm.required（按 call_id 原地
 * 更新记录，length 不变）——length 对确认卡的原地更新触发不到，强制滚动
 * 由确认卡挂载时的 scrollIntoView 兜底（确认有 5 分钟超时，被动超时等于
 * 静默拒绝，比把视图拉到底更糟） */
watch(
  () => {
    const current = props.path[props.path.length - 1]
    return current
      ? `${current.id}:${current.content.length}:${current.reasoningContent?.length ?? 0}:${current.toolCalls.length}`
      : ''
  },
  () => {
    if (pinnedToBottom.value) void nextTick(scrollToBottom)
  },
)

/** 加载更早消息：渲染前后保持滚动位置 */
async function loadEarlier() {
  const el = scroller.value
  const before = el?.scrollHeight ?? 0
  pinnedToBottom.value = false
  emit('load-earlier')
  await nextTick()
  await nextTick()
  if (el) el.scrollTop = el.scrollHeight - before + el.scrollTop
}

function onBackToBottom() {
  pinnedToBottom.value = true
  scrollToBottom()
}

function onBranch(messageId: string, siblingId: string) {
  emit('branch', messageId, siblingId)
}

onMounted(scrollToBottom)

defineExpose({ scrollToBottom })

const editingBinding = computed(() => props.path.map((m) => m.id === editingId.value))
</script>

<template>
  <div class="relative flex h-full min-h-0 flex-col">
    <div
      ref="scroller"
      data-testid="message-scroller"
      class="flex-1 overflow-x-hidden overflow-y-auto overscroll-contain"
      @scroll.passive="onScroll"
    >
      <!-- 加载更早 -->
      <div class="flex justify-center py-3">
        <button
          v-if="hasEarlier && !loadingEarlier"
          type="button"
          data-testid="load-earlier"
          class="inline-flex h-8 items-center gap-1.5 rounded-full border border-line bg-panel px-3 text-12 text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          @click="loadEarlier"
        >
          <Icon name="chevronDown" :size="13" class="rotate-180" />
          {{ t('chat.loadEarlier') }}
        </button>
        <span
          v-else-if="loadingEarlier"
          class="inline-flex items-center gap-2 text-12 text-fg-placeholder"
        >
          <Spinner :size="14" />
          {{ t('chat.loadingEarlier') }}
        </span>
      </div>

      <div class="mx-auto flex max-w-3xl flex-col gap-5 px-4 pb-6">
        <MessageItem
          v-for="(message, index) in path"
          :key="message.id"
          :message="message"
          :streaming="message.id === streamingId"
          :conversation-generating="conversationGenerating"
          :accent-color="agentThemeColor ?? null"
          :branch="branches[message.id] ?? null"
          :editing="editingBinding[index]"
          @regenerate="emit('regenerate', message.id)"
          @delete="emit('delete', message.id)"
          @feedback="(rating) => emit('feedback', message.id, rating)"
          @branch="(siblingId) => onBranch(message.id, siblingId)"
          @edit-start="editingId = message.id"
          @edit-save="
            (content) => {
              editingId = null
              emit('edit-save', message.id, content)
            }
          "
          @edit-cancel="editingId = null"
        />
      </div>
    </div>

    <!-- 回到底部 -->
    <Transition name="fade">
      <button
        v-if="!nearBottom && path.length > 0"
        type="button"
        data-testid="back-to-bottom"
        class="absolute bottom-4 left-1/2 z-10 inline-flex h-9 -translate-x-1/2 items-center gap-1.5 rounded-full border border-line bg-panel px-3.5 text-13 text-fg-secondary shadow-e2 outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
        :aria-label="t('chat.backToBottom')"
        @click="onBackToBottom"
      >
        <Icon name="chevronDown" :size="14" />
        {{ t('chat.backToBottom') }}
      </button>
    </Transition>
  </div>
</template>
