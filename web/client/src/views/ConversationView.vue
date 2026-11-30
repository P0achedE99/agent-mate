<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import {
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuPortal,
  DropdownMenuRoot,
  DropdownMenuTrigger,
} from 'reka-ui'
import { Icon } from '@/components/icons/Icon'
import AgentAvatar from '@/components/agents/AgentAvatar.vue'
import { Button, Dialog, Spinner } from '@/components/ui'
import ChatInput from '@/components/chat/ChatInput.vue'
import MessageList from '@/components/chat/MessageList.vue'
import UsageCostLine from '@/components/chat/UsageCostLine.vue'
import VoiceCallOverlay from '@/components/chat/VoiceCallOverlay.vue'
import TopBarActions from '@/components/layout/TopBarActions.vue'
import {
  openChatStream,
  openMessageJoinStream,
  type ChatStreamEvent,
  type SendMessageBody,
} from '@/api/chat-stream'
import { apiGetAgent, apiListAgents, type Agent } from '@/api/agents'
import {
  apiDeleteMessage,
  apiGetConversation,
  apiListMessages,
  apiRateMessage,
  apiStopGeneration,
  apiUpdateConversation,
  type ChatMessage,
  type Conversation,
  type FeedbackRating,
} from '@/api/conversations'
import { apiTranscribe } from '@/api/voice'
import {
  apiGetConversationUsageSummary,
  type ConversationUsageSummary,
} from '@/api/usage'
import { ApiError } from '@/api/client'
import { clearDraft } from '@/lib/chat/draft-store'
import { createMicrophoneDevice } from '@/lib/audio'
import { CallSession, type CallSessionDeps } from '@/lib/audio/call-session'
import {
  endStreamFollow,
  feedStream,
  speakMessage,
  startStreamFollow,
  stopAll as stopSpeech,
} from '@/lib/audio/speech-playback'
import { useAuthStore } from '@/stores/auth'
import { useConversationsStore } from '@/stores/conversations'
import { useChatContextStore } from '@/stores/chat-context'
import { useUiStore } from '@/stores/ui'
import { onSyncAgentUpdated, onSyncMessageAppended, onSyncMessageCreated, onSyncMessageUpdated } from '@/stores/sync'
import { agentAccentVars, isThemeColor } from '@/lib/agents/theme'
import {
  branchInfoOf,
  buildMessageTree,
  defaultLeafId,
  insertMessage,
  parentForNewMessage,
  pathToLeaf,
  removeSubtree,
  replaceMessageId,
  switchBranch,
  type BranchInfo,
} from '@/lib/chat/message-tree'
import {
  dismissMainBanner as dismissMainBannerStored,
  isMainBannerDismissed,
  shouldFollowProactiveMessage,
} from '@/lib/chat/proactive'
import {
  applyAttachmentStatus,
  applyStreamEvent,
  createDeltaCoalescer,
  createStreamDraft,
  draftStatus,
  isDeltaEvent,
  markConfirmsStopped,
  mergeAttachmentStatus,
  type AttachmentStatusData,
  type StreamDraft,
} from '@/lib/chat/stream-state'
import type { SseEvent } from '@/api/sse'

/**
 * 对话视图（B1/B3/B4/B6/F1–F3）：消息树与分支、SSE 流式渲染、
 * 停止 / 重新生成 / 编辑重发（E5）/ 删除（E1）/ 反馈（E6）、
 * 会话内切换智能体（E4）、语音通话（G5，客户端驱动，复用本页发送与朗读接线）。
 */
const route = useRoute()
const router = useRouter()
const { t } = useI18n()

const conversationsStore = useConversationsStore()
const chatContext = useChatContextStore()
const ui = useUiStore()
const auth = useAuthStore()

const conversationId = computed(() => String(route.params.id ?? ''))

const conversation = ref<Conversation | null>(null)
const messages = ref(new Map<string, ChatMessage>())
const loading = ref(true)
const loadError = ref('')
const hasEarlier = ref(false)
const loadingEarlier = ref(false)

const streamingId = ref<string | null>(null)
const joining = ref(false)
const joinMessageId = ref<string | null>(null)
/** 开流失败时把原文放回输入框（P1-3），避免用户输入丢失 */
const chatInputRef = ref<InstanceType<typeof ChatInput> | null>(null)
/** 最近一次发送的草稿（失败恢复用）；附件留全元数据，回填直接复用已上传的文件 ID */
let lastDraft: {
  content: string
  attachmentIds: string[]
  attachments: ChatMessage['attachments']
} | null = null
/**
 * B7：send() 提交后到开流结果未知前草稿归属未定。视图卸载（切换会话/离开）
 * 发生在这个窗口时按「用户 + 会话」直接清草稿——消息已受理，不该残留旧内容。
 * 值是提交时的会话 ID：卸载时机 route.params 已不可靠（可能已切到新路由）。
 */
let draftPendingClear: string | null = null
const generating = computed(() => streamingId.value !== null || joinMessageId.value !== null)
/** 断线重连提示 */
const reconnecting = ref(false)

const tree = computed(() => buildMessageTree([...messages.value.values()]))
const currentLeafId = ref<string | null>(null)
/** 当前展示路径的 ID 序列（根 → 叶） */
const pathIds = computed(() =>
  currentLeafId.value ? (pathToLeaf(tree.value, currentLeafId.value) ?? []) : [],
)
/** 路径上的消息对象（时间正序） */
const path = computed<ChatMessage[]>(() =>
  pathIds.value.map((id) => tree.value.nodes.get(id)!.message),
)
const branches = computed(() => {
  const out: Record<string, BranchInfo> = {}
  for (const message of path.value) {
    const info = branchInfoOf(tree.value, message.id)
    if (info) out[message.id] = info
  }
  return out
})

// ---- 智能体切换（E4） ----

const agents = ref<Agent[]>([])
/** 下拉改受控：快捷键（Ctrl/Cmd+Shift+A）要能从外部打开 */
const agentMenuOpen = ref(false)

async function loadAgents() {
  if (agents.value.length > 0) return
  try {
    const result = await apiListAgents({ page: 1, pageSize: 100 })
    agents.value = result.list
  } catch {
    agents.value = []
  }
}

/**
 * 当前会话智能体的主题色（跟随头像）。优先用会话摘要自带的 themeColor
 * （conversation.agent 契约必带该键）：智能体列表还没加载或不含该智能体时
 * 也有色；摘要为 null（旧快照 / 未设置）时退回从智能体列表查找的原行为。
 * 都没有时为 null，一切按全局主色渲染。
 */
const currentAgentTheme = computed(() => {
  const briefTheme = conversation.value?.agent.themeColor
  if (isThemeColor(briefTheme)) return briefTheme
  return agents.value.find((agent) => agent.id === conversation.value?.agentId)?.themeColor ?? null
})

async function switchAgent(agentId: string) {
  if (!conversation.value || generating.value) {
    toast.error(t('chat.generatingLock'))
    return
  }
  try {
    const updated = await apiUpdateConversation(conversation.value.id, { agentId })
    conversation.value = updated
    conversationsStore.applyConversation(updated)
    toast.success(t('chat.agentSwitched'))
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  }
}

// ---- 加载 ----

async function load() {
  loading.value = true
  loadError.value = ''
  conversation.value = null
  messages.value = new Map()
  currentLeafId.value = null
  pendingSync.clear()
  tempReplacements.clear()
  usageSummary.value = null
  try {
    conversation.value = await apiGetConversation(conversationId.value)
    const page = await apiListMessages(conversationId.value, { limit: 30 })
    const next = new Map<string, ChatMessage>()
    for (const message of page.list) next.set(message.id, message)
    messages.value = next
    hasEarlier.value = page.hasMore
    currentLeafId.value = defaultLeafId(buildMessageTree(page.list))
    // 打开会话拉一次费用摘要（失败静默：费用行不渲染，不影响会话使用）
    void refreshUsageSummary()
  } catch (error) {
    loadError.value =
      error instanceof ApiError && error.status === 404 ? t('chat.notFound') : t('common.error')
  } finally {
    loading.value = false
  }
}

// ---- 会话费用行（usage-billing）：打开拉一次；每轮生成结束 65 秒后、
// 窗口重新获得焦点时各再拉一次（对账每 60 秒一轮）。失败一律静默 ----

const usageSummary = ref<ConversationUsageSummary | null>(null)
let usageTimer: ReturnType<typeof setTimeout> | null = null
/** 请求竞态守卫：快速切会话后只认最新一次的结果 */
let usageSeq = 0

async function refreshUsageSummary() {
  const seq = ++usageSeq
  const convId = conversationId.value
  if (!convId) return
  try {
    const data = await apiGetConversationUsageSummary(convId)
    // data 兜底一道：异常路径返回的非对象值不进状态，费用行保持「未拉到」不渲染
    if (seq === usageSeq && convId === conversationId.value && data) usageSummary.value = data
  } catch {
    // 静默：对话主链路的用量还没带会话 ID 时 cost 多半是 null，拉不到更不该报错
  }
}

/** 每轮生成结束后延迟 65 秒再拉：给对账 Worker 一轮（60 秒）回填时间 */
function scheduleUsageRefresh() {
  if (usageTimer) clearTimeout(usageTimer)
  usageTimer = setTimeout(() => {
    usageTimer = null
    void refreshUsageSummary()
  }, 65_000)
}

watch(generating, (now, before) => {
  if (before && !now) scheduleUsageRefresh()
})

function onWindowFocus() {
  if (!loading.value && !loadError.value) void refreshUsageSummary()
}

async function loadEarlier() {
  if (loadingEarlier.value || !hasEarlier.value) return
  const oldest = [...messages.value.values()].sort((a, b) =>
    a.createdAt < b.createdAt ? -1 : 1,
  )[0]
  if (!oldest) return
  loadingEarlier.value = true
  try {
    const page = await apiListMessages(conversationId.value, { beforeId: oldest.id, limit: 30 })
    const next = new Map(messages.value)
    for (const message of page.list) next.set(message.id, message)
    messages.value = next
    hasEarlier.value = page.hasMore
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  } finally {
    loadingEarlier.value = false
  }
}

let draft: StreamDraft = createStreamDraft()
let streamController: AbortController | null = null
let lastEventId = ''
// 旁观接入的是别人（或另一台设备）发起的生成：confirm.required 只读展示，
// 不在本机重复弹确认——另一个设备可能已经回答
let joinDraft: StreamDraft = createStreamDraft({ confirmReadonly: true })
let joinController: AbortController | null = null
let joinLastEventId = ''
/** 本轮助手消息的父节点（发送/编辑：乐观用户消息；重新生成：原消息的父节点） */
let assistantParent: string | null = null
/** 开流失败时回滚的乐观用户消息 */
let rollbackId: string | null = null

// ---- 语音通话（G5 / W7）：客户端驱动的轮替式通话 ----
//
// 只做最小接线：断句在 CallSession（客户端）做，识别走 apiTranscribe，
// 发送完全复用下面的 send()（与打字同一条流式管线），朗读跟随在进入通话时
// 强制开启（会话内部通过 configureSpeechPlayback 覆写，结束时还原），
// message.start / coalescer / 收尾处的既有朗读接线点即为通话的接线点。

const voiceCallOpen = ref(false)
const voiceCallSession = shallowRef<CallSession | null>(null)
/** 每次通话新建一套依赖（P2-8）：麦克风设备实例不跨通话复用 */
const callDeps = shallowRef<CallSessionDeps | null>(null)
/** 开流往返窗口（请求已发出、message.start 未到）：通话入口一并禁用（P3） */
const callEntryBlocked = ref(false)

/**
 * 通话打断先于 message.start 到达时记下的意图（P2-3）：此刻 generating 仍为
 * false，正常 stop() 会直接返回、生成拦不住。意图与具体的流控制器绑定——
 * message.start 到达时只有控制器还是被打断那一条才中止；弱网下旧流的 start
 * 晚于用户新一句的发送到达时，不得复活被打断的回答
 */
let callInterruptController: AbortController | null = null

/** 通话打断的停止：生成已开跑走正常停止；仍在开流往返窗口时只记下意图 */
async function stopForVoiceCall() {
  if (generating.value || joining.value) {
    await stop()
    return
  }
  // 只在「确有在途流」（请求已发出、start 未到）时记打断意图。无流可停时
  // 置位会把下一次无关发送的 message.start 误判成本轮打断：回答播报中的
  // 打断过后，下一句（通话里说的或结束后打字的）会被静默吞掉
  if (streamController !== null) callInterruptController = streamController
}

function createCallDeps(): CallSessionDeps {
  return {
    device: createMicrophoneDevice(),
    transcribe: (blob, signal) => apiTranscribe(blob, undefined, signal).then((r) => r.text),
    sendMessage: (text) => {
      // 仍在生成时拒绝受理（如打断的停止请求还在路上）：会话按发送失败回到聆听。
      // 开流往返窗口（请求已发出、start 未到）同样拒绝——此刻 generating 仍为
      // false，放行会盖掉在途流的控制器，被打断的旧流随后复活
      if (generating.value || streamController !== null) return false
      // 来源标记（P2-7）：通话发送失败时识别文字不回填输入框（状态机自留可重试）
      void send({ content: text, attachmentIds: [], attachments: [], source: 'call' })
      return true
    },
    stopGeneration: () => {
      void stopForVoiceCall()
    },
    stopPlayback: stopSpeech,
    retryPlayback: (text) => {
      // 失败的朗读会话已随 notifyPlaybackError 停掉：按已生成的正文整段重新朗读
      const messageId = voiceCallSession.value?.assistantMessageId
      const fullText = (messageId ? messages.value.get(messageId)?.content : '') || text
      if (messageId && fullText.trim()) speakMessage(messageId, fullText)
    },
    onSession: (session) => {
      voiceCallSession.value = session
    },
  }
}

function openVoiceCall() {
  // 生成中 / 旁观接入 / 开流在途时不进入通话（P3）：入口此时已禁用，这里兜住程序化触发
  if (generating.value || joining.value || callEntryBlocked.value) return
  callDeps.value = createCallDeps()
  voiceCallOpen.value = true
}

function endVoiceCall() {
  voiceCallOpen.value = false
  voiceCallSession.value = null
  callDeps.value = null
  // 焦点还给入口按钮（P2-9）：全屏弹层关闭后键盘用户不至于丢失位置
  chatInputRef.value?.focusCallEntry()
}

const coalescer = createDeltaCoalescer((batch) => {
  for (const event of batch) {
    draft = applyStreamEvent(draft, event)
  }
  patchStreamingMessage()
  // 边生成边朗读（W7）：把累积正文喂给朗读队列（内部只切新增的已成句部分）；
  // 开关没开或没在跟随本条消息时是空操作
  if (draft.messageId) feedStream(draft.messageId, draft.content)
  // 通话（G5）：首个正文增量把状态机推入播报态，字幕跟随累积正文。
  // 朗读跟随本身不需要这里额外接线：进入通话时已强制开启跟随，
  // message.start 上的 startStreamFollow 会照常启动
  if (draft.content && draft.messageId) {
    voiceCallSession.value?.notifyFirstDelta(draft.messageId)
    voiceCallSession.value?.notifyAssistantDelta(draft.messageId, draft.content)
  }
})

// 同步通道：本机与其他设备的新消息都经 message.created 到达
let tempSeq = 0
const newTempId = () => `temp-${Date.now()}-${++tempSeq}`

/**
 * 乐观临时消息 → 服务端正式消息 的替换记录。
 * 流式占位（message.start）挂在乐观消息的临时 ID 下；若服务端的
 * message.created 先于 message.start 到达（服务端先存用户消息再开流），
 * 临时 ID 已被替换成正式 ID，占位必须解析到新父节点，否则会因父缺失
 * 被当成独立根，视图跳成只剩一条回答。
 */
const tempReplacements = new Map<string, string>()
/** 父节点尚未到达的同步消息（乱序兜底）：先暂存，父到位后立即补挂，避免孤儿根 */
const pendingSync = new Map<string, ChatMessage>()
/**
 * 流式中到达的本条落库版本（message.created）：落库引用已按 chunk_id 去重、
 * 知识库在前联网在后，正文 [n] 按它编号。流式中的消息平时以本地草稿为准，
 * 收尾再用这个版本替换草稿引用，卡片序号才能与正文标注一致
 */
const persistedDuringStream = new Map<string, ChatMessage>()

// P1-5：切换会话先中止旧流并清空流式状态，再加载（配合 AppLayout 的 :key 重新挂载）
watch(
  conversationId,
  () => {
    // 切换会话自动结束通话（G5）：弹层卸载时会话自行释放麦克风与朗读
    voiceCallOpen.value = false
    voiceCallSession.value = null
    callDeps.value = null
    callInterruptController = null
    streamController?.abort()
    streamController = null
    joinController?.abort()
    joinController = null
    streamingId.value = null
    joinMessageId.value = null
    joining.value = false
    draft = createStreamDraft()
    joinDraft = createStreamDraft({ confirmReadonly: true })
    lastEventId = ''
    joinLastEventId = ''
    pendingSync.clear()
    tempReplacements.clear()
    persistedDuringStream.clear()
    // 切换会话同时停止朗读（G4：换上下文不继续播旧会话的音频）
    stopSpeech()
    void load()
  },
  { immediate: true },
)
// ---- E7：接入进行中的回答（旁观） ----

/** 把旁观草稿写回对应消息（与本地流式的写回逻辑一致） */
function patchJoinedMessage() {
  const messageId = joinDraft.messageId
  if (!messageId) return
  const existing = messages.value.get(messageId)
  const base: ChatMessage = existing ?? {
    id: messageId,
    conversationId: conversationId.value,
    parentMessageId: null,
    role: 'assistant',
    content: '',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'generating',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    createdAt: new Date().toISOString(),
  }
  upsert({
    ...base,
    content: joinDraft.content,
    reasoningContent: joinDraft.reasoning || null,
    toolCalls: joinDraft.toolCalls,
    citations: joinDraft.citations,
    usage: joinDraft.usage,
    model: joinDraft.model ?? base.model,
    status: draftStatus(joinDraft),
  })
}

const joinCoalescer = createDeltaCoalescer((batch) => {
  for (const event of batch) {
    joinDraft = applyStreamEvent(joinDraft, event)
  }
  patchJoinedMessage()
  // 旁观接入路径同样跟随朗读（W7：发送与中途加入两条路都接）
  if (joinDraft.messageId) feedStream(joinDraft.messageId, joinDraft.content)
})

/** 打开一次旁观接入流：实时渲染；done/error 后对账并关流；断线带 Last-Event-ID 续传 */
async function openJoin(messageId: string) {
  if (joining.value || !conversation.value) return
  const convId = conversationId.value
  joining.value = true
  joinMessageId.value = messageId
  joinDraft = createStreamDraft({ confirmReadonly: true })
  joinLastEventId = ''
  joinController = new AbortController()
  let attempts = 0
  // 切走会话后：事件不再写状态、不再补挂（P1-5 同源守卫）
  const stale = () => conversationId.value !== convId
  const flushAndPatch = () => {
    if (stale()) return
    joinCoalescer.flush()
    patchJoinedMessage()
  }
  try {
    for (;;) {
      if (stale()) return
      try {
        await openMessageJoinStream({
          conversationId: convId,
          messageId,
          lastEventId: attempts > 0 ? joinLastEventId || undefined : undefined,
          signal: joinController.signal,
          onEvent: (event: ChatStreamEvent, sse: SseEvent) => {
            if (stale()) return
            if (sse.id) joinLastEventId = sse.id
            if (event.event === 'ping') return
            if (event.event === 'message.start') {
              joinDraft = applyStreamEvent(joinDraft, event)
              if (joinDraft.messageId) {
                // 接入的回答挂到当前路径上：视图实时跟随（与本地发送一致）
                currentLeafId.value = joinDraft.messageId
                // 边生成边朗读：旁观接入路径同样跟随（开关关闭时内部是空操作）
                startStreamFollow(joinDraft.messageId)
              }
              patchJoinedMessage()
              return
            }
            if (isDeltaEvent(event)) {
              joinCoalescer.push(event)
              return
            }
            flushAndPatch()
            joinDraft = applyStreamEvent(joinDraft, event)
            patchJoinedMessage()
            // 重新生成 / 旁观流同样会带 attachment.status（目标是父用户消息）
            if (event.event === 'attachment.status') {
              patchUserAttachmentStatus(joinDraft.attachmentStatus)
            }
            if (joinDraft.phase === 'done') {
              // 生成结束：把朗读队列里的残句读完再收尾
              if (joinDraft.messageId) endStreamFollow(joinDraft.messageId, joinDraft.content)
              joinController?.abort()
            }
          },
        })
        break
      } catch (error) {
        if (joinController.signal.aborted || stale()) break
        // 404：消息可能已被删除，静默忽略（E7 契约）
        if (error instanceof ApiError && error.status === 404) break
        // 断线：带 Last-Event-ID 续传，重试上限与本地流一致
        if (joinLastEventId && attempts < 2) {
          attempts += 1
          reconnecting.value = true
          continue
        }
        // 旁观流尽力而为：静默放弃，保留已接收的内容
        break
      }
    }
  } finally {
    joinCoalescer.flush()
    // 旁观流终结（done/error）或在无 Last-Event-ID 可续传等路径上被放弃、
    // 而 confirm 未被 tool.result 清掉时，残留的待确认一律置为已停止：
    // 本页已没有事件流承接执行结果，别让只读卡一直显示「等待确认中」（P3）
    if (joinDraft.phase !== 'idle') {
      joinDraft = markConfirmsStopped(joinDraft)
    }
    if (!stale()) patchJoinedMessage()
    // 兜底：不管怎么离开旁观流，跟随朗读都收尾（已结束时是空操作）
    if (joinDraft.messageId && !stale()) endStreamFollow(joinDraft.messageId, joinDraft.content)
    joining.value = false
    joinMessageId.value = null
    joinController = null
    reconnecting.value = false
  }
}

/** 旁观触发器：出现「非本地流式」的 generating 助手消息就打开接入流 */
const joinCandidateId = computed(() => {
  for (const message of messages.value.values()) {
    if (
      message.role === 'assistant' &&
      message.status === 'generating' &&
      message.id !== streamingId.value
    ) {
      return message.id
    }
  }
  return null
})

// voiceCallOpen 在依赖里（P3）：通话期间出现的新回答先不接入，通话结束后
// 这条 watch 因 open 变化重新求值，仍在生成的消息随即补接入
watch([joinCandidateId, voiceCallOpen], ([id, callOpen]) => {
  // 通话期间不旁观接入（G5）：两条生成会抢同一条朗读会话，通话以自己的为准；
  // 未接入的消息照常落库，通话结束后仍可手动查看
  if (id && !joining.value && !callOpen) void openJoin(id)
})

// 消息被删除等情况下结束旁观
watch(
  () => messages.value.has(joinMessageId.value ?? ''),
  (exists) => {
    if (joinMessageId.value && exists === false) {
      joinController?.abort()
      joinController = null
      joining.value = false
      joinMessageId.value = null
    }
  },
)

onMounted(() => {
  void loadAgents()
  window.addEventListener('focus', onWindowFocus)
})

// ---- 全局快捷键落点（W4）：布局壳的信号桥，见 ui store ----

// 不在对话页时本组件没挂载，信号无人消费，即「不做任何事」
watch(
  () => ui.agentSwitcherTick,
  () => {
    loadAgents()
    agentMenuOpen.value = true
  },
)
watch(
  () => ui.stopGenerationTick,
  () => {
    void stop()
  },
)

/** 接收一条同步消息；所有入口最终都汇到这里，保证视图与刷新后一致 */
function acceptSyncMessage(incoming: ChatMessage) {
  // 父节点还没到：无论本消息是否已在树里都先暂存，绝不以孤儿形态入树或改父
  // （改父会让当前路径的父链断裂，视图跳成只剩一条回答）
  if (incoming.parentMessageId && !messages.value.has(incoming.parentMessageId)) {
    pendingSync.set(incoming.id, incoming)
    return
  }
  // 已在树里：流式中的消息以本地草稿为准，其余用服务端版本刷新。
  // 流式消息的落库版本先记下，流结束时替换草稿引用（见 runStream 收尾）。
  // 落库用户消息的附件快照可能早于提取（text_status 为空），合并保留本地
  // 已收到的提取结果，别让晚到的快照把「已读取」冲回「读取中」
  if (messages.value.has(incoming.id)) {
    if (incoming.id !== streamingId.value) {
      upsert(mergeAttachmentStatus(incoming, messages.value.get(incoming.id)))
    } else if (incoming.role === 'assistant') persistedDuringStream.set(incoming.id, incoming)
    attachPendingIfPossible()
    return
  }
  if (incoming.role === 'user') {
    // 找到对应的乐观临时消息并替换（同父；内容一致优先，其次唯一候选）
    const candidates = [...messages.value.values()].filter(
      (m) => m.id.startsWith('temp-') && m.parentMessageId === incoming.parentMessageId,
    )
    const temp =
      candidates.find((m) => m.content === incoming.content) ??
      (candidates.length === 1 ? candidates[0] : undefined)
    if (temp) {
      tempReplacements.set(temp.id, incoming.id)
      messages.value = replaceMessageId(
        messages.value,
        temp.id,
        mergeAttachmentStatus(incoming, temp),
      )
      // P2-2：视图指针同步改写，路径不能因为临时 ID 消失而闪空
      if (currentLeafId.value === temp.id) currentLeafId.value = incoming.id
      if (rollbackId === temp.id) rollbackId = incoming.id
      if (assistantParent === temp.id) assistantParent = incoming.id
      attachPendingIfPossible()
      return
    }
  }
  upsert(incoming)
  attachPendingIfPossible()
}

/** 父节点已入树的暂存消息逐个补挂（可能级联，循环直到无可挂） */
function attachPendingIfPossible() {
  let progressed = true
  while (progressed && pendingSync.size > 0) {
    progressed = false
    for (const [id, message] of [...pendingSync]) {
      if (!message.parentMessageId || messages.value.has(message.parentMessageId)) {
        pendingSync.delete(id)
        upsert(message)
        progressed = true
      }
    }
  }
}

const unsubscribeSync = onSyncMessageCreated((incoming) => {
  if (incoming.conversationId !== conversationId.value) return
  acceptSyncMessage(incoming)
})

// 系统主动消息（message.appended，T1/T6）：插入逻辑与 message.created 同一条
// 路径（父缺失暂存、流式中以草稿为准）；插入后再决定是否把视图推进到它
const unsubscribeSyncAppended = onSyncMessageAppended((incoming) => {
  if (incoming.conversationId !== conversationId.value) return
  acceptSyncMessage(incoming)
  if (
    shouldFollowProactiveMessage({
      messageId: incoming.id,
      parentMessageId: incoming.parentMessageId,
      currentLeafId: currentLeafId.value,
      streamingLeafId: streamingId.value ?? joinMessageId.value,
    })
  ) {
    currentLeafId.value = incoming.id
  }
})

// 消息整条更新（message.updated，生图/生视频完成后附件挂回消息等）：
// 与 message.created 不同，不走 acceptSyncMessage 的合并路径——服务端版本
// 就是权威版本，整条替换（晚到的附件快照不应被本地旧值冲掉）。树里没有的
// 消息（其他分支 / 未加载）与正在流式中的草稿不动：草稿以本地流式状态为准
const unsubscribeSyncUpdated = onSyncMessageUpdated((incoming) => {
  if (incoming.conversationId !== conversationId.value) return
  if (incoming.id === streamingId.value) return
  if (!messages.value.has(incoming.id)) return
  upsert(incoming)
})

// 智能体形象变更（agent.updated，AI 生成头像的后台任务完成时广播）：
// 重新拉取该智能体——列表原位替换（切换下拉与主题色随之刷新）；是当前会话的
// 智能体时再同步会话里的摘要（头像 + 主题色），上下文面板跟着换。只做就地刷新，不整页重载
const unsubscribeAgentUpdated = onSyncAgentUpdated(async (agentId) => {
  let fresh: Agent
  try {
    fresh = await apiGetAgent(agentId)
  } catch {
    return // 静默：下次进入页面或重开对话自然拿到新形象
  }
  const index = agents.value.findIndex((agent) => agent.id === agentId)
  if (index >= 0) agents.value.splice(index, 1, fresh)
  // 拉取期间用户可能已切走：以当前会话为准判断
  const current = conversation.value
  if (current && current.agentId === agentId) {
    conversation.value = {
      ...current,
      agent: {
        id: fresh.id,
        name: fresh.name,
        avatarFileId: fresh.avatarFileId,
        avatarUrl: fresh.avatarUrl,
        themeColor: fresh.themeColor,
      },
    }
  }
})

// conversation.updated（改名 / 置顶 / 换智能体等）只进会话列表 store（侧栏就地
// 更新），本页的会话对象是独立快照：watch 列表条目的智能体摘要，把头像与
// 主题色就地同步进当前会话，顶部切换行不用等重新进入页面；其他设备切换了
// 智能体时 agentId 与摘要一起带过去，本地状态不撕裂。列表被搜索 / 文件夹
// 筛掉当前会话时不产生更新，走 agent.updated 链路兜底
watch(
  () => conversationsStore.items.find((item) => item.id === conversationId.value)?.agent,
  (brief) => {
    const current = conversation.value
    if (!brief || !current) return
    // 摘要与本地完全一致（仅标题 / 置顶等变更）时不重建对象
    const same =
      current.agentId === brief.id &&
      current.agent.name === brief.name &&
      current.agent.avatarFileId === brief.avatarFileId &&
      current.agent.avatarUrl === brief.avatarUrl &&
      current.agent.themeColor === brief.themeColor
    if (same) return
    conversation.value = { ...current, agentId: brief.id, agent: { ...brief } }
  },
)

// ---- 主对话说明条（T1）：首次进入显示，关闭后不再显示（本地存储） ----

const mainBannerDismissed = ref(isMainBannerDismissed())
const showMainBanner = computed(() => conversation.value?.isMain === true && !mainBannerDismissed.value)

function dismissMainBanner() {
  mainBannerDismissed.value = true
  dismissMainBannerStored()
}

function upsert(message: ChatMessage) {
  messages.value = insertMessage(messages.value, message)
}

// ---- 流式（发送 / 重新生成 / 编辑重发共用一条管线） ----

function handleStreamEvent(event: ChatStreamEvent, sse: SseEvent) {
  if (sse.id) lastEventId = sse.id
  reconnecting.value = false
  if (event.event === 'ping') return
  if (event.event === 'message.start') {
    // 通话在开流往返窗口内打断了本轮（P2-3）：不应用 start（草稿保持空，
    // runStream 收尾按「无消息」撤掉乐观用户消息）、不启动跟随朗读，
    // 通知服务端收尾在途生成（可能尚未真正开跑，失败忽略）并中止本地流。
    // 意图按控制器对账：弱网下旧流的 start 晚于新一轮开跑才到时，
    // 控制器已更换，旧流不得复活成正常路径
    if (
      callInterruptController !== null &&
      callInterruptController === streamController &&
      conversation.value
    ) {
      callInterruptController = null
      stopSpeech()
      void apiStopGeneration(conversation.value.id).catch(() => undefined)
      streamController.abort()
      return
    }
    coalescer.flush()
    draft = applyStreamEvent(draft, event)
    if (draft.messageId) {
      // 乐观父节点可能已被先到的 message.created 替换成正式 ID：先解析再挂占位，
      // 否则占位会因父缺失成为独立根，视图跳成只剩一条回答
      if (assistantParent) {
        assistantParent = tempReplacements.get(assistantParent) ?? assistantParent
      }
      // 开始生成：锁定流式消息，并把视图切到这条新消息（重新生成即自动切到新分支）
      streamingId.value = draft.messageId
      currentLeafId.value = draft.messageId
      // 边生成边朗读（W7）：开关在输入栏旁的菜单里，开启时从这条消息开始跟随。
      // 先停旧朗读再跟随：startStreamFollow 对「已有会话在播」是空操作，不停的话
      // 旧消息的朗读要到消息卸载才停，重新生成的新消息也不会被跟随
      stopSpeech()
      startStreamFollow(draft.messageId)
      // B7：开流成功才算发送落定。只有 send() 发起的流才有待清的草稿
      // （draftPendingClear 只在 send 里赋值）：重新生成 / 编辑重发不清，
      // 否则输入框里未发送的新草稿会从存储里消失。
      // 视图直接按「用户 + 会话」清：不依赖输入框实例，卸载后（P2）依然成立
      chatInputRef.value?.onStreamStarted()
      if (auth.user?.id && conversationId.value && draftPendingClear) {
        clearDraft(auth.user.id, conversationId.value)
        draftPendingClear = null
        // 清掉旧草稿后把输入框「此刻的内容」写回：发送后、开流前输入的下一句不能丢。
        // 写回放到 nextTick——同步开流时 emit('send') 还没执行到清空输入框那步，
        // 立刻写回会把刚发送的内容原样写回
        void nextTick(() => chatInputRef.value?.flushDraft())
      }
    }
    patchStreamingMessage()
    return
  }
  if (isDeltaEvent(event)) {
    coalescer.push(event)
    return
  }
  // attachment.status 的目标是用户消息而非本条助手草稿：事件记进草稿后
  // 单独写回（流式路径；收尾路径见 acceptSyncMessage 的落库合并）
  if (event.event === 'attachment.status') {
    coalescer.flush()
    draft = applyStreamEvent(draft, event)
    patchUserAttachmentStatus(draft.attachmentStatus)
    return
  }
  // 非增量事件到来前先刷出攒着的增量，保证顺序
  coalescer.flush()
  draft = applyStreamEvent(draft, event)
  patchStreamingMessage()
  // done 到达即收尾跟随朗读（与旁观接入路径一致），不等流关闭的 finally：
  // 残句尽早入队，断线重连挂着的流也不阻塞收尾（重复收尾是空操作）
  if (event.event === 'message.done' && draft.messageId) {
    endStreamFollow(draft.messageId, draft.content)
  }
}

function patchStreamingMessage() {
  const messageId = draft.messageId
  if (!messageId) return
  const status = draftStatus(draft)
  const existing = messages.value.get(messageId)
  const base: ChatMessage = existing ?? {
    id: messageId,
    conversationId: conversationId.value,
    parentMessageId: assistantParent,
    role: 'assistant',
    content: '',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'generating',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    createdAt: new Date().toISOString(),
  }
  upsert({
    ...base,
    content: draft.content,
    reasoningContent: draft.reasoning || null,
    toolCalls: draft.toolCalls,
    citations: draft.citations,
    usage: draft.usage,
    model: draft.model ?? base.model,
    errorMessage: draft.error?.message ?? base.errorMessage,
    status: status === 'generating' ? 'generating' : status,
  })
}

/**
 * attachment.status：把文档提取结果按 message_id + file_id 写回用户消息。
 * 事件里的 message_id 是落库 ID；本机的乐观临时用户消息可能还没被
 * message.created 替换，先按 tempReplacements 反查解析；两边都找不到就放弃
 * （收尾后落库消息的快照会带出最终状态，不丢）。
 */
function patchUserAttachmentStatus(status: AttachmentStatusData | null) {
  if (!status) return
  let target = messages.value.get(status.messageId)
  if (!target) {
    for (const [tempId, realId] of tempReplacements) {
      if (realId === status.messageId) {
        target = messages.value.get(tempId)
        break
      }
    }
  }
  if (!target) return
  upsert(applyAttachmentStatus(target, status))
}

/**
 * 断线续传：最多重试两次，带 Last-Event-ID、省略请求体（契约约定）。
 * 返回本流是否被受理：生成中或上一条流还在开流往返窗口（请求已发出、
 * message.start 未到）时拒绝——此刻 generating 仍为 false，只看它判断不出来。
 */
async function runStream(options: {
  body?: SendMessageBody
  regenerateMessageId?: string
  parent: string | null
  rollback?: string | null
}): Promise<boolean> {
  // 在途判断以控制器为准：已有流未终结时拒绝新流，否则会盖掉旧流的控制器、
  // 让被打断的旧流复活
  if (generating.value || streamController !== null || !conversation.value) {
    // 编辑重发是先把乐观用户消息写进列表再开流的：在这里被拒绝就必须立即
    // 撤掉，否则窗口期内会留下一条永远没有回答的幽灵消息（同步执行，列表
    // 不会渲染到中间态）
    if (options.rollback) {
      messages.value = removeSubtree(messages.value, options.rollback)
      currentLeafId.value = defaultLeafId(tree.value)
    }
    return false
  }
  // 开流往返窗口内禁用通话入口（P3）：此刻 generating 仍为 false，只看它
  // 判断不出来
  callEntryBlocked.value = true
  draft = createStreamDraft()
  assistantParent = options.parent
  rollbackId = options.rollback ?? null
  streamController = new AbortController()
  reconnecting.value = false
  let resumeCount = 0
  try {
    for (;;) {
      try {
        await openChatStream({
          conversationId: conversationId.value,
          body: resumeCount === 0 ? options.body : undefined,
          regenerateMessageId: options.regenerateMessageId,
          lastEventId: resumeCount > 0 ? lastEventId : undefined,
          signal: streamController.signal,
          onEvent: handleStreamEvent,
        })
        break
      } catch (error) {
        if (streamController.signal.aborted) break
        // 开流被拒（409 会话锁 / 429 限流 / 参数错误）：不可续传
        if (error instanceof ApiError) throw error
        // 网络中断：带 Last-Event-ID 续传
        if (lastEventId && resumeCount < 2) {
          resumeCount += 1
          reconnecting.value = true
          continue
        }
        throw error
      }
    }
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('chat.streamFailed'))
    // 通话：发送失败交给通话状态机（提示 + 回到聆听，可重试上一句）
    voiceCallSession.value?.notifySendFailed(error)
    if (draft.phase !== 'done')
      draft = { ...draft, phase: 'done', error: { code: 0, message: t('chat.streamFailed') } }
    // P1-3：开流失败把原文与附件放回输入框，用户输入不丢。
    // 只回填 send() 发起的流（lastDraft 只在 send 里赋值）：重新生成/编辑重发
    // 失败回填会把上一条已发送的消息盖进输入框，回车就会重发旧消息（P2-6）
    draftPendingClear = null
    if (lastDraft) chatInputRef.value?.restoreDraft(lastDraft.content, lastDraft.attachments)
  } finally {
    callEntryBlocked.value = false
    coalescer.flush()
    // 收尾对账：流式期间到达的落库版本（引用已去重排序）替换本地草稿；
    // 同步事件晚于流结束到达时由 acceptSyncMessage 直接刷新，两条路都通
    const finalId = draft.messageId
    const persisted = finalId ? persistedDuringStream.get(finalId) : undefined
    const snapshotApplies =
      persisted !== undefined && persisted.conversationId === conversationId.value
    // 流已终结且没有落库快照接手时，残留的待确认一律置为已停止：本页已没有
    // 事件流承接执行结果，留着可回答的按钮会让用户对一个等不到结果的确认作答
    // （服务端超时后按拒绝收尾；有快照时确认态随快照消失，无需这里处理）
    if (draft.phase === 'done' && !snapshotApplies) {
      draft = markConfirmsStopped(draft)
    }
    patchStreamingMessage()
    if (snapshotApplies && persisted) upsert(persisted)
    if (finalId) persistedDuringStream.delete(finalId)
    // 生成结束：跟随朗读把残句读完（点过停止生成时 stopSpeech 已清会话，这里是空操作）
    if (finalId) endStreamFollow(finalId, draft.content)
    // 通话（G5）：本轮生成收尾；cancelled 表示已被打断 / 停止，播完残句即回聆听
    voiceCallSession.value?.notifyStreamDone(finalId, draft.finishReason)
    streamingId.value = null
    reconnecting.value = false
    lastEventId = ''
    streamController = null
    // 开流没能成功（中止/失败）：草稿归属已定（回填或撤销），清掉待清标记，
    // 避免残留的标记让之后的重新生成/编辑重发误删新草稿
    if (draft.messageId === null) draftPendingClear = null
    // 开流失败：撤掉没有回复的乐观用户消息
    if (rollbackId && draft.messageId === null) {
      messages.value = removeSubtree(messages.value, rollbackId)
      currentLeafId.value = defaultLeafId(tree.value)
    }
    rollbackId = null
  }
  // 受理即返回 true：开流之后的失败（网络 / 服务端拒绝）走上面的失败收尾，
  // 与「没受理」是两回事
  return true
}

async function send(payload: {
  content: string
  attachmentIds: string[]
  attachments?: ChatMessage['attachments']
  /** 发送来源（P2-7）：通话来源的发送失败不把识别文字回填输入框 */
  source?: 'call'
}) {
  // 在途判断以控制器为准：生成中与开流往返窗口内都不再开新流，
  // 否则会盖掉在途流的控制器、让被打断的旧流复活
  if (generating.value || streamController !== null) return
  const { content, attachmentIds } = payload
  // 通话来源不记 lastDraft：失败回填会把识别文字塞进输入框（P2-7），
  // 通话状态机自己留着文字可重试。显式清掉旧值——lastDraft 成功后不清空，
  // 只「不记录」的话失败回填的仍是上一次打字发送的内容（P2）
  if (payload.source !== 'call') {
    lastDraft = { content, attachmentIds, attachments: payload.attachments ?? [] }
    // B7 草稿待清标记只对打字发送生效：通话发送在窗口期切换会话时，不得把
    // 用户之前打字未发的草稿一并清掉（P3）
    draftPendingClear = conversationId.value
  } else {
    lastDraft = null
  }
  const parentId = parentForNewMessage(pathIds.value)
  const tempId = newTempId()
  upsert({
    id: tempId,
    conversationId: conversationId.value,
    parentMessageId: parentId,
    role: 'user',
    content,
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    // P2-10：带上本地附件信息，同步通道断开期间也能看到自己刚发的图
    attachments: payload.attachments ?? [],
    status: 'completed',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    createdAt: new Date().toISOString(),
  })
  currentLeafId.value = tempId
  await runStream({
    body: {
      content,
      ...(attachmentIds.length > 0 ? { attachment_ids: attachmentIds } : {}),
      // 空会话不带 parent_message_id（含义是「接在最新消息之后」）
      ...(parentId ? { parent_message_id: parentId } : {}),
    },
    parent: tempId,
    rollback: tempId,
  })
}

/** 重新生成：新消息与目标同父（兄弟节点），开始后自动切到新分支 */
function regenerate(messageId: string) {
  const target = messages.value.get(messageId)
  if (!target || generating.value) return // 生成锁
  // 不属于 send() 发起的流：失败时不回填（P2-6）
  lastDraft = null
  void runStream({ regenerateMessageId: messageId, parent: target.parentMessageId }).then(
    (accepted) => {
      // 开流往返窗口（请求已发出、message.start 未到）内被拒：重新生成没有
      // 乐观消息可撤，点按钮没反应会让用户困惑，给一次生成锁提示
      if (!accepted) toast.error(t('chat.generatingLock'))
    },
  )
}

/**
 * 编辑后重发（E5）：edit_of 指向被编辑消息，父节点由服务端计算。
 * 乐观消息必须在开流前入列——message.start 的回答占位挂在它下面，父缺失
 * 会变成孤儿根。开流被拒（往返窗口内已有流）时由 runStream 同步撤掉它
 */
function saveEdit(messageId: string, content: string) {
  const target = messages.value.get(messageId)
  if (!target || generating.value) return // 生成锁
  // 不属于 send() 发起的流：失败时不回填（P2-6）
  lastDraft = null
  const tempId = newTempId()
  upsert({
    id: tempId,
    conversationId: conversationId.value,
    // 与被编辑消息同级：父节点相同；首条消息编辑后成为根下新分支
    parentMessageId: target.parentMessageId,
    role: 'user',
    content,
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    createdAt: new Date().toISOString(),
  })
  currentLeafId.value = tempId
  void runStream({ body: { content, edit_of: messageId }, parent: tempId, rollback: tempId }).then(
    (accepted) => {
      // 往返窗口（请求已发出、message.start 未到）内被拒：乐观消息已由
      // runStream 同步撤掉，但编辑内容不能静默丢弃——像「重新生成」一样
      // 给一次生成锁提示；输入框为空时把编辑正文放回输入框可直接重发，
      // 已有草稿 / 待发附件时回填会覆盖用户正在输入的内容，改把编辑正文
      // 并进提示（ChatInput 不向外暴露输入状态，按自身根元素里的 DOM 判断）
      if (!accepted) {
        if (chatInputEmpty()) {
          chatInputRef.value?.restoreDraft(content, [])
          toast.error(t('chat.generatingLock'))
        } else {
          toast.error(`${t('chat.generatingLock')}：${content}`)
        }
      }
    },
  )
}

/** 输入框是否为空（没有草稿文字与待发附件）：被拒编辑是否回填的依据 */
function chatInputEmpty(): boolean {
  const root = (chatInputRef.value as unknown as { $el?: HTMLElement } | null)?.$el
  if (!root) return true
  const textarea = root.querySelector('textarea')
  if (textarea instanceof HTMLTextAreaElement && textarea.value.trim()) return false
  return root.querySelectorAll('[data-testid="image-chip"], [data-testid="document-chip"]')
    .length === 0
}

/** 停止请求在途标记：Esc 与停止按钮并发触发时只发一次 POST（P2） */
let stopRequestInFlight = false

async function stop() {
  if (!conversation.value || !generating.value || stopRequestInFlight) return
  stopRequestInFlight = true
  // 停止生成同时停止朗读（W7）：先停本地播放与在途合成，再通知服务端收尾
  stopSpeech()
  // await 之后流可能已自行收尾、新一轮可能已开跑：先记下两个流的控制器，
  // 之后只在还是同一个流时才置位与回写——慢响应的 204 不得覆盖已对账的
  // 落库快照，也不得把新一轮刚收到的确认卡直接置成已停止（P2）
  const streamAtCall = streamController
  const joinAtCall = joinController
  try {
    await apiStopGeneration(conversation.value.id)
  } catch (error) {
    // 请求失败时服务端仍在等确认、生成仍在跑：确认卡保持待确认原状（按钮
    // 还在，用户可以批准或再次停止），提前置停会让用户对仍在执行的操作失控
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
    return
  } finally {
    stopRequestInFlight = false
  }
  if (streamController === streamAtCall) {
    // 停止时在途的敏感操作确认一律按拒绝（服务端语义）：确认停止请求已被
    // 受理后才把确认卡置为已停止；tool.result（摘要「用户拒绝了本次操作」）
    // 到达后卡片收起为普通过程行
    draft = markConfirmsStopped(draft)
    patchStreamingMessage()
  }
  if (joinController === joinAtCall) {
    joinDraft = markConfirmsStopped(joinDraft)
    patchJoinedMessage()
  }
  // 流会以 message.done（finish_reason=cancelled）收尾
}

function onBranch(messageId: string, siblingId: string) {
  if (generating.value) return
  const next = switchBranch(tree.value, siblingId)
  if (next && next.length > 0) currentLeafId.value = next[next.length - 1]!
}

// ---- 删除消息（E1） ----

const deleteMessageTarget = ref<ChatMessage | null>(null)

async function submitDeleteMessage() {
  const target = deleteMessageTarget.value
  if (!target) return
  try {
    await apiDeleteMessage(target.id)
    messages.value = removeSubtree(messages.value, target.id)
    deleteMessageTarget.value = null
    if (!currentLeafId.value || !tree.value.nodes.has(currentLeafId.value)) {
      currentLeafId.value = defaultLeafId(tree.value)
    }
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  }
}

// ---- 反馈（E6） ----

async function rate(messageId: string, rating: FeedbackRating) {
  const message = messages.value.get(messageId)
  if (!message) return
  const previous = message.rating
  upsert({ ...message, rating })
  try {
    await apiRateMessage(messageId, rating)
  } catch (error) {
    upsert({ ...message, rating: previous })
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  }
}

// ---- 上下文面板数据 ----

watch(
  [conversation, path, generating],
  () => {
    chatContext.setConversation(conversation.value)
    chatContext.setCitations(
      path.value.flatMap((message) => (message.role === 'assistant' ? message.citations : [])),
    )
    chatContext.setMeta(path.value.length, generating.value)
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  unsubscribeSync()
  unsubscribeSyncAppended()
  unsubscribeSyncUpdated()
  unsubscribeAgentUpdated()
  streamController?.abort()
  coalescer.dispose()
  // 费用行：焦点监听与延迟刷新一并撤掉，不留后台请求
  window.removeEventListener('focus', onWindowFocus)
  if (usageTimer) clearTimeout(usageTimer)
  // 关闭页面 / 离开会话：朗读停止（G4）
  stopSpeech()
  // B7：发送已提交但开流结果未知时离开会话，草稿按「用户 + 会话」清掉，
  // 不依赖输入框实例（此时输入框可能已先卸载，onStreamStarted 路径走不到），
  // 也不读 route.params（卸载时可能已切到新路由）
  if (draftPendingClear && auth.user?.id) {
    clearDraft(auth.user.id, draftPendingClear)
  }
  chatContext.clear()
})

const currentAgentName = computed(
  () => conversation.value?.agent.name ?? conversation.value?.title ?? t('chat.titleFallback'),
)
</script>

<template>
  <div class="flex h-full min-h-0 flex-col">
    <!-- 会话头部：对话页唯一的顶栏（全局 TopBar 在对话路由不渲染）。
         左侧：窄屏菜单按钮（同原顶栏，唤起移动端抽屉）+ 标题 + 智能体切换（E4）+ 状态；
         右侧：TopBarActions（铃铛/主题/快捷键/上下文面板），与各页顶栏一致 -->
    <div class="flex h-12 shrink-0 items-center gap-2 border-b border-line px-2 md:px-4">
      <button
        type="button"
        class="inline-flex size-9 shrink-0 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg md:hidden"
        :aria-label="t('topbar.menu')"
        data-testid="conversation-menu-button"
        @click="ui.openMobileSidebar()"
      >
        <Icon name="menu" :size="18" />
      </button>
      <h2
        class="min-w-0 flex-1 truncate text-14 font-medium text-fg"
        data-testid="conversation-title"
      >
        {{ conversation?.title ?? t('chat.titleFallback') }}
      </h2>
      <span
        v-if="reconnecting"
        class="inline-flex items-center gap-1 text-12 text-fg-secondary"
        data-testid="reconnecting-badge"
      >
        <Spinner :size="12" />
        {{ t('chat.reconnecting') }}
      </span>
      <span
        v-else-if="generating"
        class="inline-flex items-center gap-1 text-12 text-primary"
        data-testid="generating-badge"
      >
        <Spinner :size="12" />
        {{ t('chat.generatingBadge') }}
      </span>
      <DropdownMenuRoot :open="agentMenuOpen" @update:open="(open) => (agentMenuOpen = open)">
        <DropdownMenuTrigger
          class="inline-flex h-8 max-w-44 items-center gap-1.5 rounded-control border border-line bg-panel px-2.5 text-13 text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :style="agentAccentVars(currentAgentTheme)"
          :aria-label="t('chat.switchAgent')"
          data-testid="agent-switcher"
        >
          <AgentAvatar
            :name="conversation?.agent.name ?? ''"
            :avatar-url="conversation?.agent.avatarUrl ?? null"
            :theme-color="currentAgentTheme"
            :size="18"
          />
          <span class="truncate" :class="currentAgentTheme ? 'text-primary' : ''">{{
            currentAgentName
          }}</span>
          <Icon name="chevronDown" :size="13" />
        </DropdownMenuTrigger>
        <DropdownMenuPortal>
          <DropdownMenuContent
            align="end"
            :side-offset="4"
            class="z-50 min-w-44 rounded-card border border-line bg-panel p-1 shadow-e3"
          >
            <DropdownMenuItem
              v-for="agent in agents"
              :key="agent.id"
              class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
              :class="agent.id === conversation?.agentId ? 'text-primary' : ''"
              :data-testid="`agent-option-${agent.id}`"
              @select="switchAgent(agent.id)"
            >
              <span class="truncate">{{ agent.name }}</span>
              <span v-if="agent.isBuiltin" class="ml-auto text-11 text-fg-placeholder">
                {{ t('agents.builtinBadge') }}
              </span>
            </DropdownMenuItem>
            <p v-if="agents.length === 0" class="px-2.5 py-1.5 text-12 text-fg-placeholder">
              {{ t('chat.noAgentsHint') }}
            </p>
          </DropdownMenuContent>
        </DropdownMenuPortal>
      </DropdownMenuRoot>
      <TopBarActions />
    </div>

    <!-- 加载 / 错误 / 会话主体 -->
    <div v-if="loading" class="flex flex-1 items-center justify-center">
      <Spinner :size="20" />
    </div>
    <div v-else-if="loadError" class="flex flex-1 flex-col items-center justify-center gap-3 p-6">
      <p class="text-14 text-fg-secondary">{{ loadError }}</p>
      <Button variant="secondary" @click="router.push({ name: 'home' })">
        {{ t('chat.backHome') }}
      </Button>
    </div>
    <template v-else>
      <!-- 主对话说明条（T1）：首次进入显示，关闭后不再显示（本地存储） -->
      <div
        v-if="showMainBanner"
        class="flex h-10 shrink-0 items-center gap-2 border-b border-line bg-primary-soft px-4 text-13 text-fg-secondary"
        data-testid="main-conversation-banner"
        role="note"
      >
        <Icon name="sparkles" :size="14" class="shrink-0 text-primary" />
        <span class="min-w-0 flex-1 truncate">{{ t('chat.mainConversationBanner') }}</span>
        <button
          type="button"
          class="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('common.close')"
          data-testid="main-banner-dismiss"
          @click="dismissMainBanner"
        >
          <Icon name="x" :size="14" />
        </button>
      </div>
      <div class="min-h-0 flex-1">
        <MessageList
          :path="path"
          :branches="branches"
          :streaming-id="streamingId ?? joinMessageId"
          :conversation-generating="generating || joining || callEntryBlocked"
          :agent-theme-color="currentAgentTheme"
          :loading-earlier="loadingEarlier"
          :has-earlier="hasEarlier"
          @load-earlier="loadEarlier"
          @regenerate="regenerate"
          @delete="(id) => (deleteMessageTarget = messages.get(id) ?? null)"
          @feedback="rate"
          @branch="onBranch"
          @edit-save="saveEdit"
        />
      </div>
      <!-- 会话费用行（usage-billing）：输入栏上方，拉取失败 / 未拉到时不渲染 -->
      <UsageCostLine :summary="usageSummary" />
      <ChatInput
        ref="chatInputRef"
        :generating="generating"
        :joining="joining"
        :call-blocked="callEntryBlocked"
        :draft-key="conversationId"
        @send="send"
        @stop="stop"
        @call="openVoiceCall"
      />
    </template>

    <!-- 语音通话全屏弹层（G5）：role="dialog" 让全局「Esc 停止生成」让行，
         打开时 Esc 只结束通话；切换会话 / 卸载由上面的 watch 自动关闭。
         deps 由 openVoiceCall 每次通话现建（P2-8：设备实例不跨通话复用） -->
    <VoiceCallOverlay v-if="voiceCallOpen && callDeps" :deps="callDeps" @close="endVoiceCall" />

    <!-- 删除消息确认（E1：连后代一起删） -->
    <Dialog
      :open="deleteMessageTarget !== null"
      :title="t('chat.deleteMessageTitle')"
      :description="t('chat.deleteMessageBody')"
      @update:open="(open) => (open ? null : (deleteMessageTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" @click="deleteMessageTarget = null">{{
          t('common.cancel')
        }}</Button>
        <Button variant="danger" data-testid="delete-message-confirm" @click="submitDeleteMessage">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
