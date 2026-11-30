<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Icon } from '@/components/icons/Icon'
import { Button } from '@/components/ui'
import BranchSwitcher from './BranchSwitcher.vue'
import ThinkingBlock from './ThinkingBlock.vue'
import ToolTrail from './ToolTrail.vue'
import ToolConfirmCard from './ToolConfirmCard.vue'
import CitationList from './CitationList.vue'
import AttachmentGrid from './AttachmentGrid.vue'
import DocumentList from './DocumentList.vue'
import MarkdownContent from './MarkdownContent.vue'
import SpeechPlayerBar from './SpeechPlayerBar.vue'
import SaveNoteDialog from './SaveNoteDialog.vue'
import ReminderCard from './ReminderCard.vue'
import AutomationRunCard from './AutomationRunCard.vue'
import TaskCard from './TaskCard.vue'
import TaskConfirmCard from './TaskConfirmCard.vue'
import MessageTracePanel from './MessageTracePanel.vue'
import type { BranchInfo } from '@/lib/chat/message-tree'
import type { ChatMessage, FeedbackRating } from '@/api/conversations'
import { messageOriginOf } from '@/api/conversations'
import { usePreferencesStore } from '@/stores/preferences'
import { isImageAttachment, isVideoAttachment } from '@/lib/chat/document'
import { messageOriginKey } from '@/lib/chat/proactive'
import { deriveStreamStatus } from '@/lib/chat/stream-status'
import {
  pauseSpeech,
  resumeSpeech,
  retrySpeech,
  speakMessage,
  stopAll,
  useSpeechPlaybackState,
} from '@/lib/audio/speech-playback'
import { ApiError } from '@/api/client'
import { apiCreateNoteFromMessage, resolveNoteExcerpt } from '@/api/notes'
import { apiErrorMessage } from '@/lib/api-error'
import { agentAccentMix, isThemeColor } from '@/lib/agents/theme'
import { cn } from '@/lib/utils'

/**
 * 单条消息（B6）：用户气泡（编辑/删除）、助手回答（推理、工具、正文、
 * 引用、用量、重新生成、点赞点踩、删除）。分支切换器挂在有兄弟的消息上。
 * 朗读（G4）：助手消息带「朗读」按钮；播放状态是全局单份（同一时刻只有
 * 一条朗读），本条正在播/暂停/失败时在正文下方显示状态条。组件卸载
 * （消息删除、重新生成换分支、切换会话）时若正在播本条则停止。
 */
const props = defineProps<{
  message: ChatMessage
  /** 本条消息正在流式生成 */
  streaming: boolean
  /** 会话正在生成：编辑 / 重新生成 / 删除禁用（契约 409） */
  conversationGenerating: boolean
  /** 当前智能体的主题色：助手气泡的点缀（描边 + 极浅底色），仅助手消息用 */
  accentColor?: string | null
  branch: BranchInfo | null
  /** 编辑态（仅用户消息） */
  editing?: boolean
}>()

const emit = defineEmits<{
  regenerate: []
  delete: []
  feedback: [rating: FeedbackRating]
  branch: [siblingId: string]
  'edit-start': []
  'edit-save': [content: string]
  'edit-cancel': []
}>()

const { t } = useI18n()
const router = useRouter()

const isUser = computed(() => props.message.role === 'user')
const failed = computed(() => props.message.status === 'failed')
const stopped = computed(() => props.message.status === 'stopped')

// ---- 智能体主题色（跟随头像）：助手气泡的点缀 ----
// 边框与极浅底色都按低比例与面板 / 边框令牌混合（color-mix），正文仍是前景色，
// 深 / 亮主题下可读性都不变；没有主题色时返回 undefined，不加边框也不换底色，
// 与全局样式完全一致
const accentStyle = computed(() => {
  if (isUser.value || !isThemeColor(props.accentColor)) return undefined
  return {
    borderColor: agentAccentMix(props.accentColor, 32),
    backgroundColor: agentAccentMix(props.accentColor, 6, 'var(--am-panel)'),
  }
})

// ---- 主动消息（T1/T6）：来源小标、提醒卡片、操作条裁剪 ----

/** 是否普通对话消息（origin 缺省按 chat 处理）：非 chat 时操作条裁掉重新生成与评分 */
const fromChat = computed(() => messageOriginOf(props.message) === 'chat')

/** 来源小标文案（提醒 / 自动化 / 任务汇报 / 系统）；普通对话为空不渲染 */
const originLabel = computed(() => {
  const key = messageOriginKey(messageOriginOf(props.message))
  if (!key) return ''
  // 确认请求消息虽同属 origin=task，但它是「等你操作」不是「汇报结果」，
  // 小标要与汇报消息区分开
  if (props.message.card?.type === 'task_confirm') return t('chat.originTaskConfirm')
  if (key === 'reminder') return t('chat.originReminder')
  if (key === 'automation') return t('chat.originAutomation')
  if (key === 'taskReport') return t('chat.originTaskReport')
  return t('chat.originSystem')
})

/** 到期提醒卡片；卡片缺失或非 reminder 类型为 null（纯文本展示） */
const reminderCard = computed(() =>
  props.message.card?.type === 'reminder' ? props.message.card : null,
)

/** 自动化运行结果卡片；卡片缺失或非 automation_run 类型为 null（纯文本展示） */
const automationRunCard = computed(() =>
  props.message.card?.type === 'automation_run' ? props.message.card : null,
)

/** 子 agent 任务汇报卡片；卡片缺失或非 task 类型为 null（纯文本展示） */
const taskCard = computed(() => (props.message.card?.type === 'task' ? props.message.card : null))

/** 子 agent 任务确认卡片；卡片缺失或非 task_confirm 类型为 null（纯文本展示） */
const taskConfirmCard = computed(() =>
  props.message.card?.type === 'task_confirm' ? props.message.card : null,
)

// 附件按类型分流：图片与视频走缩略图/播放器网格，文档走文件卡片（带读取状态三态）
const mediaAttachments = computed(() =>
  props.message.attachments.filter(
    (attachment) => isImageAttachment(attachment) || isVideoAttachment(attachment),
  ),
)
const documentAttachments = computed(() =>
  props.message.attachments.filter(
    (attachment) => !isImageAttachment(attachment) && !isVideoAttachment(attachment),
  ),
)

// 敏感操作确认卡与普通过程行二选一：带确认态的调用由确认卡展示（含拒绝/
// 超时等待中状态），tool.result 清掉确认态后自然落回下面的过程行
const confirmCalls = computed(() => props.message.toolCalls.filter((call) => call.confirm))
const trailCalls = computed(() => props.message.toolCalls.filter((call) => !call.confirm))

const editDraft = ref('')
const editInput = ref<HTMLTextAreaElement | null>(null)
/** 输入法组字中：回车是选字不是保存（P2-11，与 ChatInput 一致） */
const editComposing = ref(false)

function startEdit() {
  editDraft.value = props.message.content
  emit('edit-start')
  requestAnimationFrame(() => {
    const input = editInput.value
    if (!input) return
    input.focus()
    input.selectionStart = input.value.length
    input.selectionEnd = input.value.length
  })
}

function onEditEnter() {
  // 输入法组字中的回车是选字，不触发保存（P2-11）
  if (!editComposing.value) saveEdit()
}

function saveEdit() {
  const content = editDraft.value.trim()
  if (!content) return
  emit('edit-save', content)
}

function copyContent() {
  void navigator.clipboard?.writeText(props.message.content).then(
    () => toast.success(t('chat.copied')),
    () => toast.error(t('common.error')),
  )
}

function onBranch(offset: 1 | -1) {
  const branch = props.branch
  if (!branch) return
  const siblingId = branch.siblingIds[branch.index - 1 + offset]
  if (siblingId) emit('branch', siblingId)
}

function setRating(rating: FeedbackRating) {
  // 再点一次同档位 = 撤销（契约 rating: none）
  emit('feedback', props.message.rating === rating ? 'none' : rating)
}

const usageLabel = computed(() => {
  const usage = props.message.usage
  if (!usage) return ''
  // 费用未知时只显示 token 数，不出现「— 元」
  const tokens = t('chat.usageTokens', { input: usage.inputTokens, output: usage.outputTokens })
  return usage.cost ? `${tokens} · ${t('chat.usageCost', { cost: usage.cost })}` : tokens
})

// ---- 流式状态行（首字前给用户可感的进度） ----

/**
 * 状态推导是纯函数（stream-status.ts）：无正文且无在途工具 = 思考中；
 * 有工具调用尚未全部返回（或待确认）= 调用工具中；正文首字到达后为 null，
 * 状态行隐藏、让位给正文实时渲染。
 */
const streamStatus = computed(() =>
  deriveStreamStatus({
    streaming: props.streaming,
    content: props.message.content,
    toolCalls: props.message.toolCalls,
  }),
)

/** 无正文且仍在流式时不渲染气泡：状态行顶在气泡位置，正文首字到达后气泡接管 */
const showContentBubble = computed(
  () => !(props.streaming && props.message.content.trim().length === 0),
)

/**
 * 状态行秒数：从本条消息开始流式起算（挂载即 streaming=true，对应
 * message.start 写回后的首次渲染），整条消息累计、跨工具轮次不重置，每秒
 * 走一次。正文到达后状态行只是不再渲染，计时不影响展示；流结束与卸载时停表。
 */
const elapsedSeconds = ref(0)
let elapsedTimer: ReturnType<typeof setInterval> | null = null
function stopElapsedTimer() {
  if (elapsedTimer === null) return
  clearInterval(elapsedTimer)
  elapsedTimer = null
}
watch(
  () => props.streaming,
  (streaming) => {
    stopElapsedTimer()
    if (!streaming) return
    elapsedSeconds.value = 0
    const startedAt = Date.now()
    elapsedTimer = setInterval(() => {
      elapsedSeconds.value = Math.floor((Date.now() - startedAt) / 1000)
    }, 1000)
  },
  { immediate: true },
)

// ---- 朗读（G4）：全局单份播放状态，本条消息是否正在播 ----

const speech = useSpeechPlaybackState()
const speakingThis = computed(
  () => speech.messageId === props.message.id && speech.status !== 'idle',
)
const canSpeak = computed(
  () => !isUser.value && !failed.value && props.message.content.trim().length > 0,
)
/** 失败原因：后端 ApiError 的中文文案可直接展示，其余给通用朗读失败文案 */
const speakErrorText = computed(() => {
  const error = speech.error
  if (error instanceof ApiError && error.message) return error.message
  return t('chat.speech.speakFailed')
})

function toggleSpeak() {
  if (speakingThis.value) {
    stopAll()
    return
  }
  speakMessage(props.message.id, props.message.content)
}

onBeforeUnmount(() => {
  // 消息被删除 / 重新生成换分支 / 切换会话时组件卸载：正在播本条就停
  if (speech.messageId === props.message.id) stopAll()
  stopElapsedTimer()
  document.removeEventListener('selectionchange', onSelectionChange)
})

// ---- 存为笔记（M4）：划选了本条回答里的一段就存那一段，否则存整条 ----

/** 正文渲染容器：判定选区是否落在本条消息里 */
const contentHost = ref<HTMLElement | null>(null)
/**
 * 最近一次落在本条消息内的非空选区快照。点击按钮的 mousedown 会先塌掉
 * 浏览器选区，click 里读 document.getSelection() 已是空，所以在
 * selectionchange 里持续留档，按钮点击时用快照。
 */
const lastSelection = ref<string | null>(null)
const saveNoteOpen = ref(false)
const saveNoteBusy = ref(false)
const saveScopeMode = ref<'excerpt' | 'whole'>('whole')
const saveScopeReason = ref<'none' | 'tooLong' | 'notSubstring'>('none')
const savePreviewText = ref('')

function onSelectionChange(): void {
  const selection = document.getSelection()
  if (!selection || selection.isCollapsed) return
  const text = String(selection)
  if (!text.trim()) return
  if (
    contentHost.value &&
    selection.anchorNode &&
    contentHost.value.contains(selection.anchorNode)
  ) {
    lastSelection.value = text
  }
}

onMounted(() => document.addEventListener('selectionchange', onSelectionChange))

function openSaveNote(): void {
  const result = resolveNoteExcerpt(props.message.content, lastSelection.value)
  lastSelection.value = null
  saveScopeMode.value = result.mode
  saveScopeReason.value = result.mode === 'whole' ? result.reason : 'none'
  savePreviewText.value = result.mode === 'excerpt' ? result.excerpt : props.message.content
  saveNoteOpen.value = true
}

async function submitSaveNote(tags: string[]): Promise<void> {
  if (saveNoteBusy.value) return
  saveNoteBusy.value = true
  try {
    await apiCreateNoteFromMessage({
      conversationId: props.message.conversationId,
      messageId: props.message.id,
      ...(saveScopeMode.value === 'excerpt'
        ? { excerpt: savePreviewText.value }
        : {}),
      tags,
    })
    saveNoteOpen.value = false
    // 轻提示带「查看」直达笔记页
    toast.success(t('chat.savedNoteToast'), {
      action: { label: t('chat.saveNoteView'), onClick: () => void router.push('/notes') },
    })
  } catch (e) {
    // 弹层保持打开：后端中文说明（子串校验 15002、上限 15001 等）就地可读
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    saveNoteBusy.value = false
  }
}

const actionButtonClass =
  'inline-flex size-7 items-center justify-center rounded-control outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40 disabled:pointer-events-none disabled:opacity-40'

// ---- 运行轨迹（调试模式）：入口按钮在本组件，取数与渲染在 MessageTracePanel ----

const preferences = usePreferencesStore()

/**
 * 助手消息首次被交互（悬停 / 聚焦到操作区）时才取一次偏好：操作栏平时
 * 隐藏（group-hover 才显形），展开那一刻恰好是「首次需要」判断开关的时机，
 * 也避免整屏消息挂载就各发一次请求。共享 store 只拉一次，失败按关闭处理。
 */
function ensureTracePreference() {
  if (props.message.role === 'assistant') void preferences.ensureLoaded()
}

/**
 * 轨迹入口可见性：调试模式打开 + 普通对话里的助手消息（含失败 / 被停止的）。
 * 用户消息、系统侧主动投递（提醒 / 自动化 / 任务汇报）、仍在流式生成中的
 * 消息不显示；正文为空且只有工具调用的纯工具消息没有面向用户的回答语义，
 * 同样不显示。
 */
const traceAvailable = computed(
  () =>
    preferences.debugMode &&
    !isUser.value &&
    fromChat.value &&
    !props.streaming &&
    !(
      props.message.content.trim() === '' &&
      props.message.toolCalls.length > 0 &&
      !failed.value &&
      !stopped.value
    ),
)
const traceOpen = ref(false)
</script>

<template>
  <div
    class="group flex w-full flex-col gap-1"
    :class="isUser ? 'items-end' : 'items-start'"
    :data-message-id="message.id"
    data-testid="message-item"
    @mouseenter="ensureTracePreference"
    @focusin="ensureTracePreference"
  >
    <!-- 分支切换器 -->
    <BranchSwitcher
      v-if="branch"
      :index="branch.index"
      :count="branch.count"
      @prev="onBranch(-1)"
      @next="onBranch(1)"
    />

    <!-- 用户消息：编辑态 -->
    <div v-if="editing" class="w-full max-w-[85%] md:max-w-[70%]">
      <textarea
        ref="editInput"
        v-model="editDraft"
        class="max-h-64 min-h-20 w-full resize-y rounded-card border border-line bg-panel p-3 text-14 leading-5 text-fg outline-none focus-visible:ring-2 focus-visible:ring-primary/40"
        :aria-label="t('chat.editMessage')"
        @compositionstart="editComposing = true"
        @compositionend="editComposing = false"
        @keydown.enter.exact.prevent="onEditEnter"
        @keydown.esc.prevent="emit('edit-cancel')"
      />
      <div class="mt-2 flex justify-end gap-2">
        <Button size="sm" variant="ghost" @click="emit('edit-cancel')">{{
          t('common.cancel')
        }}</Button>
        <Button size="sm" :disabled="!editDraft.trim()" @click="saveEdit">
          {{ t('chat.editResend') }}
        </Button>
      </div>
    </div>

    <!-- 用户消息：普通态 -->
    <template v-else-if="isUser">
      <div
        class="min-w-0 max-w-[85%] rounded-card rounded-br-sm bg-primary-soft px-4 py-2.5 text-14 leading-5 text-fg [overflow-wrap:anywhere] md:max-w-[70%]"
        style="white-space: pre-wrap"
      >
        {{ message.content }}
      </div>
      <AttachmentGrid v-if="mediaAttachments.length > 0" :attachments="mediaAttachments" />
      <DocumentList v-if="documentAttachments.length > 0" :attachments="documentAttachments" />
      <div
        class="flex items-center gap-0.5 opacity-0 transition-opacity duration-150 focus-within:opacity-100 group-hover:opacity-100"
      >
        <button
          type="button"
          :class="actionButtonClass"
          :aria-label="t('chat.copy')"
          :title="t('chat.copy')"
          @click="copyContent"
        >
          <Icon name="copy" :size="14" />
        </button>
        <button
          type="button"
          :class="actionButtonClass"
          :aria-label="t('chat.editMessage')"
          :title="t('chat.editMessage')"
          :disabled="conversationGenerating"
          @click="startEdit"
        >
          <Icon name="pencil" :size="14" />
        </button>
        <button
          type="button"
          :class="actionButtonClass"
          :aria-label="t('chat.deleteMessage')"
          :title="t('chat.deleteMessage')"
          :disabled="conversationGenerating"
          @click="emit('delete')"
        >
          <Icon name="trash" :size="14" />
        </button>
      </div>
    </template>

    <!-- 助手消息 -->
    <template v-else>
      <div class="flex w-full max-w-full flex-col gap-2 md:max-w-[85%]">
        <!-- 来源小标（T1/T6）：系统侧主动投递的消息（提醒/自动化/任务汇报/系统） -->
        <span
          v-if="originLabel"
          class="inline-flex w-fit items-center rounded-full border border-line bg-panel-secondary px-2 py-0.5 text-11 text-fg-secondary"
          data-testid="message-origin"
        >
          {{ originLabel }}
        </span>
        <!-- 思考区：流式中且无正文时折叠头即状态行（思考中/调用工具中 · 已用
             N 秒，默认收起可展开）；有思考文字或已结束后才按思考过程块渲染 -->
        <ThinkingBlock
          v-if="message.reasoningContent || streamStatus"
          :content="message.reasoningContent ?? ''"
          :active="streaming"
          :status="streamStatus"
          :elapsed-seconds="elapsedSeconds"
        />
        <ToolTrail v-if="trailCalls.length > 0" :calls="trailCalls" />

        <!-- 失败：给出中文原因与重试 -->
        <div
          v-if="failed"
          class="flex flex-wrap items-center gap-2 rounded-card border border-danger/40 bg-danger/10 px-3 py-2 text-13 text-fg"
          data-testid="message-error"
        >
          <Icon name="alertCircle" :size="15" class="shrink-0 text-danger" />
          <span class="min-w-0 flex-1">{{ message.errorMessage || t('chat.failedDefault') }}</span>
          <Button
            size="sm"
            variant="secondary"
            :disabled="conversationGenerating"
            @click="emit('regenerate')"
          >
            {{ t('chat.retry') }}
          </Button>
        </div>

        <!-- 正文气泡：无正文且仍在流式时不渲染（状态行顶位，避免空占位） -->
        <div
          v-else-if="showContentBubble"
          ref="contentHost"
          data-testid="message-bubble"
          class="rounded-card bg-panel px-4 py-3 text-14 leading-5 shadow-e1"
          :class="cn(stopped && 'opacity-90', accentStyle && 'border')"
          :style="accentStyle"
        >
          <MarkdownContent :text="message.content" :streaming="streaming" />
          <span
            v-if="streaming"
            class="ml-0.5 inline-block h-4 w-[2px] translate-y-0.5 animate-pulse bg-primary align-middle"
            :aria-label="t('chat.generating')"
          />
          <p v-if="stopped" class="mt-1 text-12 text-fg-placeholder">{{ t('chat.stoppedNote') }}</p>
        </div>

        <!-- 对话里生成的图片与视频（attachments 引用）：复用缩略图网格 / 播放器与预览 -->
        <AttachmentGrid v-if="mediaAttachments.length > 0" :attachments="mediaAttachments" />

        <!-- 到期提醒卡片（T1）：完成 / 推迟动作走待办接口，成功后按钮置灰 -->
        <ReminderCard v-if="reminderCard" :card="reminderCard" />

        <!-- 自动化运行结果卡片：名称 + 状态 + 查看运行记录入口 -->
        <AutomationRunCard v-if="automationRunCard" :card="automationRunCard" />

        <!-- 子 agent 任务汇报卡片：状态 + 目标摘要，点击进入任务详情 -->
        <TaskCard v-if="taskCard" :card="taskCard" />

        <!-- 子 agent 任务确认卡（task_confirm）：批准 / 拒绝走确认接口，
             会话 ID 用卡片里的无头会话（见 TaskConfirmCard 说明） -->
        <TaskConfirmCard v-if="taskConfirmCard" :card="taskConfirmCard" />

        <!-- 敏感操作确认卡（confirm.required）：在消息下方等待用户回答，
             tool.result 到达后确认态被清除，卡片收起为上面的普通过程行 -->
        <ToolConfirmCard
          v-for="call in confirmCalls"
          :key="call.callId"
          :call="call"
          :conversation-id="message.conversationId"
        />

        <!-- 朗读状态条（G4）：本条正在播 / 暂停 / 失败时展示 -->
        <SpeechPlayerBar
          v-if="speakingThis"
          :status="
            speech.status === 'error' ? 'error' : speech.status === 'paused' ? 'paused' : 'speaking'
          "
          :segment-index="speech.segmentIndex"
          :error-message="speakErrorText"
          :retryable="speech.retryable"
          @pause="pauseSpeech()"
          @resume="resumeSpeech()"
          @stop="stopAll()"
          @retry="retrySpeech()"
        />

        <CitationList v-if="message.citations.length > 0" :citations="message.citations" />

        <div
          class="flex items-center gap-0.5 opacity-0 transition-opacity duration-150 focus-within:opacity-100 group-hover:opacity-100"
        >
          <button
            type="button"
            :class="actionButtonClass"
            :aria-label="t('chat.copy')"
            :title="t('chat.copy')"
            @click="copyContent"
          >
            <Icon name="copy" :size="14" />
          </button>
          <!-- 存为笔记（M4）：划选片段存片段、无划选存整条（见 openSaveNote） -->
          <button
            v-if="!failed && message.content.trim().length > 0"
            type="button"
            :class="actionButtonClass"
            :aria-label="t('chat.saveNote')"
            :title="t('chat.saveNote')"
            data-testid="message-save-note"
            @click="openSaveNote"
          >
            <Icon name="bookmark" :size="14" />
          </button>
          <!-- 朗读（G4）：播放中变停止；音量图标内联（Icon.ts 无此图标且不在改动范围） -->
          <button
            v-if="canSpeak"
            type="button"
            :class="cn(actionButtonClass, speakingThis && 'text-primary')"
            :aria-label="speakingThis ? t('chat.speech.stopSpeaking') : t('chat.speech.speak')"
            :title="speakingThis ? t('chat.speech.stopSpeaking') : t('chat.speech.speak')"
            data-testid="message-speak"
            @click="toggleSpeak"
          >
            <svg
              viewBox="0 0 24 24"
              width="14"
              height="14"
              fill="none"
              stroke="currentColor"
              stroke-width="2"
              stroke-linecap="round"
              stroke-linejoin="round"
              aria-hidden="true"
              class="shrink-0"
            >
              <path d="M11 5 6 9H3v6h3l5 4V5z" />
              <path v-if="!speakingThis" d="M15.5 8.5a5 5 0 0 1 0 7" />
              <path v-else d="M18 6 6 18" />
            </svg>
          </button>
          <!-- 重新生成与评分只对普通对话消息开放：系统侧主动投递的消息
               （提醒/自动化/任务汇报/系统）没有可再生的回答语义（T1/T6） -->
          <button
            v-if="fromChat"
            type="button"
            :class="actionButtonClass"
            :aria-label="t('chat.regenerate')"
            :title="t('chat.regenerate')"
            :disabled="conversationGenerating"
            @click="emit('regenerate')"
          >
            <Icon name="refresh" :size="14" />
          </button>
          <button
            v-if="fromChat"
            type="button"
            :class="cn(actionButtonClass, message.rating === 'like' && 'text-primary')"
            :aria-pressed="message.rating === 'like'"
            :aria-label="t('chat.like')"
            :title="t('chat.like')"
            @click="setRating('like')"
          >
            <Icon name="thumbsUp" :size="14" />
          </button>
          <button
            v-if="fromChat"
            type="button"
            :class="cn(actionButtonClass, message.rating === 'dislike' && 'text-danger')"
            :aria-pressed="message.rating === 'dislike'"
            :aria-label="t('chat.dislike')"
            :title="t('chat.dislike')"
            @click="setRating('dislike')"
          >
            <Icon name="thumbsDown" :size="14" />
          </button>
          <!-- 运行轨迹（调试模式）：入口按钮 + 下方懒加载面板（取数渲染在面板组件里） -->
          <button
            v-if="traceAvailable"
            type="button"
            :class="cn(actionButtonClass, traceOpen && 'text-primary')"
            :aria-label="t('chat.trace.toggle')"
            :title="t('chat.trace.toggle')"
            :aria-expanded="traceOpen"
            data-testid="message-trace-toggle"
            @click="traceOpen = !traceOpen"
          >
            <Icon name="list" :size="14" />
          </button>
          <button
            type="button"
            :class="actionButtonClass"
            :aria-label="t('chat.deleteMessage')"
            :title="t('chat.deleteMessage')"
            :disabled="conversationGenerating"
            @click="emit('delete')"
          >
            <Icon name="trash" :size="14" />
          </button>
        </div>
        <MessageTracePanel
          v-if="traceAvailable"
          v-show="traceOpen"
          :conversation-id="message.conversationId"
          :message-id="message.id"
          :open="traceOpen"
        />
        <p v-if="message.model || usageLabel" class="text-11 text-fg-placeholder">
          <template v-if="message.model">{{ message.model }}</template>
          <template v-if="message.model && usageLabel"> · </template>
          {{ usageLabel }}
        </p>
      </div>
    </template>

    <!-- 存为笔记（M4）：确认保存范围与标签 -->
    <SaveNoteDialog
      :open="saveNoteOpen"
      :scope-mode="saveScopeMode"
      :scope-reason="saveScopeReason"
      :preview-text="savePreviewText"
      :busy="saveNoteBusy"
      @update:open="saveNoteOpen = $event"
      @submit="submitSaveNote"
    />
  </div>
</template>
