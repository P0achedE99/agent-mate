<script setup lang="ts">
import { computed, inject, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import {
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuPortal,
  DropdownMenuRoot,
  DropdownMenuTrigger,
} from 'reka-ui'
import { matchedRouteKey, onBeforeRouteLeave, onBeforeRouteUpdate } from 'vue-router'
import { Icon } from '@/components/icons/Icon'
import { Spinner } from '@/components/ui'
import WhiteboardDialog from './WhiteboardDialog.vue'
import { apiUploadFile } from '@/api/files'
import { ApiError } from '@/api/client'
import { apiListVoices, apiTranscribe, type SpeechVoice } from '@/api/voice'
import type { Attachment } from '@/api/conversations'
import { isSupportedImage, MAX_IMAGE_BYTES, prepareImageFile } from '@/lib/chat/image'
import {
  checkDocumentFile,
  isImageAttachment,
  formatBytes,
  MAX_DOCUMENT_COUNT,
  DOCUMENT_ACCEPT,
} from '@/lib/chat/document'
import { loadDraft, saveDraft, type DraftAttachment } from '@/lib/chat/draft-store'
import { MicDeviceError, VoiceRecorder, createMicrophoneDevice } from '@/lib/audio'
import { unlockSpeechAudio } from '@/lib/audio/speech-playback'
import {
  clearSpeechVoice,
  getSpeechVoice,
  isAutoReadEnabled,
  setAutoReadEnabled,
  setSpeechVoice,
  type SpeechVoicePref,
} from '@/lib/audio/speech-prefs'
import { debounce } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth'

/**
 * 输入栏（B1）：自动增高；Enter 发送、Shift+Enter 换行（组字中不触发）；
 * 图片附件（选图 / 粘贴 / 拖入，先上传再随消息发送，最多 9 张，
 * 超 4 MB 本地压缩）；文档附件（附加文档按钮，pdf/docx 等八类，单文件
 * 20 MB、每条消息 3 个，超限本地预判不发请求，失败可重试）；
 * 生成中切换为「停止」按钮。
 * 草稿自动保存（B7）：传入 draftKey 后，没发出去的文字与已上传附件
 * 按「用户 + 会话」落 localStorage，重新进入同一会话时恢复。
 * 语音输入（G3）：按住说话（快速点按切换为点按开始/再点结束），录音时
 * 显示实时音量与时长，接近 2 分钟契约上限提前自动停止；松开后上传识别，
 * 文字追加到输入框（识别失败保留原文可重试，不清空已输入内容）。
 * 语音设置（W7）：输入栏旁小菜单放朗读音色与「边生成边朗读」开关——
 * 设置页路由不在本次改动范围，且开关本就要求在输入栏旁，音色放同一处内聚。
 * 语音通话入口（G5）：输入栏旁的「通话」按钮只发信号；全屏通话弹层与状态机
 * 挂在对话视图上（发送要复用视图现有的发送路径）。权限被拒 / 正在生成 /
 * 语音输入占用麦克风时入口禁用并说明原因。
 * 手绘白板（S20）：输入栏旁「手绘」按钮打开画板弹层，「加入对话」把画布导出
 * 成 PNG 后走与选图同一条路径（数量上限、压缩、上传）进待发送列表。
 */
const props = defineProps<{
  /** 会话正在生成：输入保留、发送按钮变停止 */
  generating: boolean
  /** E7 旁观：正在接收其他设备触发的生成（停止可用，发送仍可尝试得到 409） */
  joining?: boolean
  /**
   * 开流往返窗口（发送请求已发出、message.start 未到）：此刻 generating 仍为
   * false、只看它判断不出来，通话入口一并禁用（P3）
   */
  callBlocked?: boolean
  /** 草稿归属的会话 ID；不传则不做草稿保存 */
  draftKey?: string | null
}>()

const emit = defineEmits<{
  send: [
    payload: {
      content: string
      attachmentIds: string[]
      /** P2-10：附件元数据，供乐观消息立即展示（同步通道断开时也可见） */
      attachments: Attachment[]
    },
  ]
  stop: []
  /** 语音通话入口（G5）：只发信号，通话界面与状态机由对话视图挂载 */
  call: []
}>()

const { t } = useI18n()
const auth = useAuthStore()

const MAX_ATTACHMENTS = 9

const content = ref('')
const textarea = ref<HTMLTextAreaElement | null>(null)
const fileInput = ref<HTMLInputElement | null>(null)
const docInput = ref<HTMLInputElement | null>(null)
const composing = ref(false)

interface PendingAttachment {
  /** 本地临时键 */
  key: string
  fileName: string
  /** 上传成功后的文件 ID */
  fileId: string | null
  status: 'uploading' | 'done' | 'error'
  /** 是否经过本地压缩（仅图片） */
  compressed: boolean
  /** 图片或文档：决定 chip 图标、大小展示与数量上限口径 */
  kind: 'image' | 'document'
  /** 原始大小（chip 展示用） */
  sizeBytes: number | null
}

const attachments = ref<PendingAttachment[]>([])
let attachmentSeq = 0
/** 原始文件的类型与大小（P2-10：乐观消息展示用） */
const rawMime = new Map<string, string>()
const rawSize = new Map<string, number>()
/** 原始文件（文档上传失败重试用；恢复的草稿附件拿不回原始文件） */
const rawFile = new Map<string, File>()

const uploading = computed(() => attachments.value.some((a) => a.status === 'uploading'))
const documentCount = () => attachments.value.filter((a) => a.kind === 'document').length
const canSend = computed(
  () =>
    !props.generating &&
    // 开流往返窗口（请求已发出、message.start 未到）一并禁用：此刻 generating
    // 仍为 false，视图按在途流拒绝新流，输入在这里保住不被清空
    !props.callBlocked &&
    (content.value.trim().length > 0 || attachments.value.some((a) => a.status === 'done')),
)

// ---- 草稿自动保存（B7） ----

/** 已提交、还没等到开流结果的窗口期：期间不写草稿，等开流成功清除或失败回填 */
let awaitingStream = false

const draftEnabled = computed(() => Boolean(props.draftKey && auth.user?.id))

/** 已上传成功的附件元数据（恢复时直接复用文件 ID，不重复上传） */
function doneAttachments(): DraftAttachment[] {
  return attachments.value
    .filter((a) => a.status === 'done' && a.fileId)
    .map((a) => ({
      fileId: a.fileId!,
      fileName: a.fileName,
      mimeType: rawMime.get(a.key) ?? null,
      sizeBytes: rawSize.get(a.key) ?? null,
    }))
}

function writeDraftNow() {
  if (!draftEnabled.value) return
  const empty = !content.value.trim() && attachments.value.length === 0
  // 空内容 + 提交中：这个窗口期草稿的归属未定（成功→清除 / 失败→回填），不碰
  if (empty && awaitingStream) return
  saveDraft(auth.user!.id, props.draftKey!, {
    text: content.value,
    attachments: doneAttachments(),
  })
}

const persistDraft = debounce(writeDraftNow, 300)

watch([content, attachments], () => persistDraft())

/** 进入会话（或登录态就绪）时恢复：只在输入框为空时，不覆盖用户已输入的内容 */
function tryRestoreStoredDraft() {
  if (!draftEnabled.value) return
  if (content.value.trim() || attachments.value.length > 0) return
  const stored = loadDraft(auth.user!.id, props.draftKey!)
  if (!stored || (!stored.text && stored.attachments.length === 0)) return
  restoreDraft(stored.text, stored.attachments)
}

watch(
  () => [props.draftKey, auth.user?.id],
  () => tryRestoreStoredDraft(),
  { immediate: true },
)

/** 离开会话 / 关闭页面前把还没落盘的草稿立即写一次 */
function flushDraft() {
  persistDraft.cancel()
  writeDraftNow()
}

/**
 * 开流成功（视图在 message.start 调用）：只结束「已提交待开流」窗口期；
 * 草稿本身由视图按「用户 + 会话」直接清除，不依赖本实例存在（P2：卸载后依然成立）。
 */
function onStreamStarted() {
  persistDraft.cancel()
  awaitingStream = false
}

onMounted(() => {
  window.addEventListener('beforeunload', flushDraft)
  window.addEventListener('pagehide', flushDraft)
  window.addEventListener('beforeunload', onVoiceUnloadGuard)
})

onBeforeUnmount(() => {
  flushDraft()
  abandonVoiceInput()
  window.removeEventListener('beforeunload', flushDraft)
  window.removeEventListener('pagehide', flushDraft)
  window.removeEventListener('beforeunload', onVoiceUnloadGuard)
})

function onCompositionEnd() {
  composing.value = false
  void nextTick(autoGrow)
}

function autoGrow() {
  const el = textarea.value
  if (!el) return
  el.style.height = 'auto'
  el.style.height = `${Math.min(el.scrollHeight, 200)}px`
}

function onKeyDown(event: KeyboardEvent) {
  // 输入法组字期间的 Enter 是选字，不发送
  if (event.isComposing || composing.value) return
  if (event.key === 'Enter' && !event.shiftKey) {
    event.preventDefault()
    submit()
  }
}

function submit() {
  // P1-7：上传中按回车不再静默丢图
  if (uploading.value) {
    toast.info(t('chat.uploadingWait'))
    return
  }
  if (!canSend.value) return
  // B7：进入「已提交、等开流」窗口期，期间防抖不写草稿（见 writeDraftNow）
  awaitingStream = true
  persistDraft.cancel()
  emit('send', {
    content: content.value.trim(),
    attachmentIds: attachments.value.filter((a) => a.fileId).map((a) => a.fileId!),
    // 乐观消息的附件按客户端 Attachment 全量建模：提取状态尚未发生，三字段为空，
    // 之后由 attachment.status 事件按 file_id 原地更新；有效期字段同理（刚上传
    // 不可能过期，真实 expires_at 随落库快照回来）
    attachments: attachments.value
      .filter((a) => a.fileId)
      .map((a) => ({
        fileId: a.fileId!,
        fileName: a.fileName,
        mimeType: rawMime.get(a.key) ?? null,
        sizeBytes: rawSize.get(a.key) ?? null,
        textStatus: null,
        pageCount: null,
        charCount: null,
        expiresAt: null,
        expired: false,
      })),
  })
  content.value = ''
  attachments.value = []
  rawMime.clear()
  rawSize.clear()
  rawFile.clear()
  requestAnimationFrame(autoGrow)
}

/**
 * 开流失败时由对话视图把原文与附件放回输入框（P1-3）。
 * 附件复用已上传的文件 ID 直接回填（原始文件早已不在手上，重新上传既拿不回
 * 文件名等元数据，也会在服务端多存一份），回填后即为 done 态，可再次发送。
 */
function restoreDraft(
  text: string,
  restored: Array<{
    fileId: string
    fileName: string
    mimeType: string | null
    sizeBytes: number | null
  }>,
) {
  // B7：开流失败回填也走这里——窗口期结束，草稿内容由防抖重新落盘
  awaitingStream = false
  content.value = text
  rawMime.clear()
  rawSize.clear()
  rawFile.clear()
  attachments.value = restored.map((meta) => {
    const key = `pending-${++attachmentSeq}`
    if (meta.mimeType !== null) rawMime.set(key, meta.mimeType)
    if (meta.sizeBytes !== null) rawSize.set(key, meta.sizeBytes)
    return {
      key,
      fileName: meta.fileName,
      fileId: meta.fileId,
      status: 'done' as const,
      // 是否本地压缩过的痕迹不随元数据走，回填后不再显示压缩备注
      compressed: false,
      // 类型按 MIME 推断：回填的元数据都是已上传成功的文件
      kind: isImageAttachment({ mimeType: meta.mimeType })
        ? ('image' as const)
        : ('document' as const),
      sizeBytes: meta.sizeBytes,
    }
  })
  requestAnimationFrame(autoGrow)
}

defineExpose({ restoreDraft, onStreamStarted, flushDraft, focusCallEntry })

async function addFiles(list: FileList | File[]) {
  const files = Array.from(list)
  for (const raw of files) {
    // 按类型分流：图片走压缩上传管线，其余按文档预判后上传。
    // 两者都不支持时以文档口径提示（与后端 11517 文案一致）
    if (isSupportedImage(raw)) await addImageFile(raw)
    else addDocumentFile(raw)
  }
}

async function addImageFile(raw: File) {
  if (attachments.value.filter((a) => a.kind === 'image').length >= MAX_ATTACHMENTS) {
    toast.error(t('chat.attachmentLimit', { max: MAX_ATTACHMENTS }))
    return
  }
  const key = `pending-${++attachmentSeq}`
  rawMime.set(key, raw.type)
  rawSize.set(key, raw.size)
  attachments.value = [
    ...attachments.value,
    {
      key,
      fileName: raw.name,
      fileId: null,
      status: 'uploading',
      compressed: false,
      kind: 'image',
      sizeBytes: raw.size,
    },
  ]
  try {
    let file = raw
    if (raw.size > MAX_IMAGE_BYTES) {
      const prepared = await prepareImageFile(raw)
      file = prepared.file
      attachments.value = attachments.value.map((a) =>
        a.key === key ? { ...a, compressed: prepared.compressed } : a,
      )
    }
    const meta = await apiUploadFile(file, 'image')
    attachments.value = attachments.value.map((a) =>
      a.key === key ? { ...a, fileId: meta.id, status: 'done' } : a,
    )
  } catch (error) {
    attachments.value = attachments.value.map((a) =>
      a.key === key ? { ...a, status: 'error' } : a,
    )
    // 后端的 422 文案原样展示
    toast.error(error instanceof ApiError ? error.message : t('chat.attachmentFailed'))
  }
}

/**
 * 文档附件：先本地预判（扩展名 → 大小 → 数量），不发必败的请求；
 * 上传失败保留 chip 供重试（原始文件还在手上）。
 */
function addDocumentFile(raw: File) {
  const check = checkDocumentFile(raw)
  if (check === 'unsupported') {
    toast.error(t('chat.documentUnsupported'))
    return
  }
  if (check === 'tooLarge') {
    toast.error(t('chat.documentTooLarge'))
    return
  }
  if (documentCount() >= MAX_DOCUMENT_COUNT) {
    toast.error(t('chat.documentLimit', { max: MAX_DOCUMENT_COUNT }))
    return
  }
  const key = `pending-${++attachmentSeq}`
  rawMime.set(key, raw.type)
  rawSize.set(key, raw.size)
  rawFile.set(key, raw)
  attachments.value = [
    ...attachments.value,
    {
      key,
      fileName: raw.name,
      fileId: null,
      status: 'uploading',
      compressed: false,
      kind: 'document',
      sizeBytes: raw.size,
    },
  ]
  void uploadDocument(key)
}

async function uploadDocument(key: string) {
  const file = rawFile.get(key)
  if (!file) return
  attachments.value = attachments.value.map((a) =>
    a.key === key ? { ...a, status: 'uploading' } : a,
  )
  try {
    const meta = await apiUploadFile(file, 'document')
    attachments.value = attachments.value.map((a) =>
      a.key === key ? { ...a, fileId: meta.id, status: 'done' } : a,
    )
  } catch (error) {
    attachments.value = attachments.value.map((a) =>
      a.key === key ? { ...a, status: 'error' } : a,
    )
    // 后端 422 文案（11517/11518/11519 等）原样展示
    toast.error(error instanceof ApiError ? error.message : t('chat.documentUploadFailed'))
  }
}

function retryUpload(key: string) {
  void uploadDocument(key)
}

function onPaste(event: ClipboardEvent) {
  const files = event.clipboardData?.files
  if (files && files.length > 0) {
    event.preventDefault()
    void addFiles(files)
  }
}

function onDrop(event: DragEvent) {
  const files = event.dataTransfer?.files
  if (files && files.length > 0) {
    event.preventDefault()
    void addFiles(files)
  }
}

function removeAttachment(key: string) {
  attachments.value = attachments.value.filter((a) => a.key !== key)
  rawMime.delete(key)
  rawSize.delete(key)
  rawFile.delete(key)
}

// ---- 手绘白板（S20）：画布导出的 PNG 复用选图路径 ----

const whiteboardOpen = ref(false)

/** 白板「加入对话」：与选择图片同一条路径（上限检查 → 压缩 → 上传 → 待发送），焦点回输入框 */
function onWhiteboardSubmit(file: File) {
  whiteboardOpen.value = false
  void addImageFile(file)
  void nextTick(() => textarea.value?.focus())
}

// ---- 语音输入（G3）：按住说话 → 上传识别 → 追加到输入框 ----

/** 契约上限：识别接口单段最长 120 秒；自动停止提前 1 秒，留编码与上传余量 */
const VOICE_AUTO_STOP_MS = 119_000
/** 按住时长低于该值视为「点按」，切换成点按开始/再点结束模式 */
const VOICE_TOGGLE_PRESS_MS = 350
/** 录音时长展示的最短阈值：低于它的录音按空录音处理，不发识别请求 */
const VOICE_MIN_MS = 300

type VoiceInputState = 'idle' | 'starting' | 'recording' | 'transcribing' | 'error'

const voiceState = ref<VoiceInputState>('idle')
const voiceLevel = ref(0)
const voiceDurationMs = ref(0)
/** 错误文案键 + 是否权限被拒（决定是否展示「去设置授权」的说明） */
const voiceErrorKey = ref('')
const voiceErrorDenied = ref(false)
const voiceMenuOpen = ref(false)
const voices = ref<SpeechVoice[]>([])
/** 音色清单请求失败的痕迹：菜单里退回内置两个音色，不反复重试 */
const voicesLoadFailed = ref(false)

let recorder: VoiceRecorder | null = null
/** 识别失败留下的录音分段（接近上限会切段）：重试时复用，不重新录音 */
const pendingSegments = ref<Array<{ blob: Blob; durationMs: number }>>([])
/** 识别请求的中断源：卸载时取消在途识别，不留后台请求 */
let transcribeController: AbortController | null = null
/** 识别失败的原因（ApiError 的中文文案可直接展示；空串时用通用文案） */
const voiceErrorMessage = ref('')
let pressStartedAt = 0
/** 快速点按进入的「点按开始/再点结束」模式 */
const clickToggleMode = ref(false)
/** 按住模式中（等待全局 pointerup 松开） */
let holdMode = false
/** 启动期间已松手：start 落定后立即收尾，快速点按不会变成无人按住却一直录 */
let releasedDuringStart = false
/** 满 120 秒自动停止的守卫：onTick 连续触发，只停一次 */
let autoStopping = false
/** 卸载时置位：申请设备期间被放弃的录音，start 落定后立即关闭麦克风 */
let voiceAbandoned = false

const voiceBusy = computed(() => voiceState.value !== 'idle')
const voiceLevelPercent = computed(() => {
  // RMS 电平映射成条宽：正常说话约 0.05–0.3，×350 让条形有明显起伏
  return `${Math.min(100, Math.round(voiceLevel.value * 350))}%`
})

function voiceDurationText(ms: number): string {
  const total = Math.floor(ms / 1000)
  const minutes = Math.floor(total / 60)
  const seconds = total % 60
  return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`
}

function mapMicError(error: unknown): { key: string; denied: boolean } {
  if (error instanceof MicDeviceError) {
    const keys: Record<string, string> = {
      denied: 'chat.speech.micDenied',
      notFound: 'chat.speech.micNotFound',
      busy: 'chat.speech.micBusy',
      unsupported: 'chat.speech.micUnsupported',
    }
    if (keys[error.reason]) return { key: keys[error.reason], denied: error.reason === 'denied' }
  }
  return { key: 'chat.speech.micUnknown', denied: false }
}

async function startVoiceRecording() {
  if (voiceBusy.value) return
  voiceState.value = 'starting'
  voiceLevel.value = 0
  voiceDurationMs.value = 0
  voiceErrorKey.value = ''
  voiceErrorMessage.value = ''
  voiceErrorDenied.value = false
  autoStopping = false
  clickToggleMode.value = false
  voiceAbandoned = false
  releasedDuringStart = false
  const current = new VoiceRecorder({
    device: createMicrophoneDevice(),
    onLevel: (level) => {
      voiceLevel.value = level
    },
    onTick: (tick) => {
      voiceDurationMs.value = tick.durationMs
      // 提前 1 秒自动停止（识别接口拒收超长段）：守卫避免 onTick 连续触发多次 stop
      if (tick.durationMs >= VOICE_AUTO_STOP_MS && !autoStopping) {
        autoStopping = true
        toast.info(t('chat.speech.voiceInputAutoStop'))
        void finishVoiceRecording()
      }
    },
  })
  recorder = current
  try {
    await current.start()
    if (voiceAbandoned) {
      // 卸载发生在申请设备期间：麦克风刚打开就关闭，不留热麦克风
      if (current.status === 'recording') await current.stop().catch(() => undefined)
      else current.reset()
      return
    }
    if (releasedDuringStart) {
      // 启动慢（权限弹窗等）时已经松手：录到的内容接近 0，直接走收尾
      // （过短会被拒），不留下无人按住却持续录音的状态
      if (current.status === 'recording') {
        voiceState.value = 'recording'
        await finishVoiceRecording()
      } else {
        current.reset()
        voiceState.value = 'idle'
      }
      return
    }
    voiceState.value = 'recording'
  } catch (error) {
    recorder = null
    releaseVoicePointerListeners()
    const mapped = mapMicError(error)
    voiceErrorKey.value = mapped.key
    voiceErrorDenied.value = mapped.denied
    voiceState.value = 'error'
  }
}

/** 结束录音并上传识别；识别失败保留全部分段供重试 */
async function finishVoiceRecording() {
  const current = recorder
  if (!current || voiceState.value !== 'recording') return
  releaseVoicePointerListeners()
  voiceState.value = 'transcribing'
  try {
    const segments = await current.stop()
    recorder = null
    // 多段（接近上限切段）逐段识别后拼接，任何一段都不丢
    const usable = segments.filter((segment) => segment.durationMs >= VOICE_MIN_MS)
    if (usable.length === 0) {
      voiceState.value = 'idle'
      toast.info(t('chat.speech.voiceInputTooShort'))
      return
    }
    pendingSegments.value = usable
    await transcribeRecording()
  } catch (error) {
    recorder = null
    releaseVoicePointerListeners()
    const mapped = mapMicError(error)
    voiceErrorKey.value = mapped.key
    voiceErrorDenied.value = mapped.denied
    voiceState.value = 'error'
  }
}

async function transcribeRecording() {
  if (pendingSegments.value.length === 0) return
  voiceState.value = 'transcribing'
  transcribeController = new AbortController()
  try {
    const texts: string[] = []
    for (const segment of pendingSegments.value) {
      const result = await apiTranscribe(segment.blob, undefined, transcribeController.signal)
      texts.push(result.text.trim())
    }
    appendTranscript(texts.join(' '))
    pendingSegments.value = []
    voiceState.value = 'idle'
  } catch (error) {
    // 卸载触发的取消：组件已在收尾，不回写错误态
    if (transcribeController?.signal.aborted) return
    // 识别失败不清已输入的文字，录音留着可重试；ApiError 的中文文案直接展示
    voiceErrorMessage.value = error instanceof ApiError && error.message ? error.message : ''
    voiceErrorKey.value = ''
    voiceErrorDenied.value = false
    voiceState.value = 'error'
  } finally {
    transcribeController = null
  }
}

function retryVoiceTranscribe() {
  if (pendingSegments.value.length > 0) void transcribeRecording()
}

function dismissVoiceError() {
  pendingSegments.value = []
  voiceErrorKey.value = ''
  voiceErrorMessage.value = ''
  voiceErrorDenied.value = false
  voiceState.value = 'idle'
}

/** 识别出的文字追加到输入框：保留已输入内容，接一处空格再拼 */
function appendTranscript(text: string) {
  const trimmed = text.trim()
  if (!trimmed) return
  const existing = content.value.replace(/\s+$/, '')
  content.value = existing ? `${existing} ${trimmed}` : trimmed
  void nextTick(autoGrow)
}

function onVoicePointerDown(event: PointerEvent) {
  // 只响应主键：右键/中键不开始录音（合成测试事件可能没有 button，按主键处理）
  if (event.button !== 0 && event.button !== undefined) return
  // 阻止按住时选中/拖拽与textarea失焦后的奇怪行为
  event.preventDefault()
  if (voiceState.value === 'recording' && clickToggleMode.value) {
    // 点按模式中的第二次按下：结束并上传
    clickToggleMode.value = false
    void finishVoiceRecording()
    return
  }
  if (voiceBusy.value) return
  pressStartedAt = Date.now()
  holdMode = true
  releasedDuringStart = false
  // 监听必须在启动前挂上：启动慢（权限弹窗）时快速点按的松开不能漏接
  window.addEventListener('pointerup', onVoicePointerUp)
  window.addEventListener('pointercancel', onVoicePointerCancel)
  void startVoiceRecording()
}

/** 键盘可达性：Enter/空格等同「点按开始 / 再点结束」 */
function onVoiceKeyToggle(event?: KeyboardEvent) {
  // 按住不放会派发自动重复的 keydown：起录后第一条重复事件会把刚起的录音
  // 立刻结束（只弹「没有录到内容」），重复事件直接忽略
  if (event?.repeat) return
  if (voiceState.value === 'recording') {
    clickToggleMode.value = false
    void finishVoiceRecording()
    return
  }
  if (voiceBusy.value) return
  void startVoiceRecording()
  // 键盘起录与鼠标快速点按同为「再触发一次就结束」的切换语义：置点按模式，
  // 随后鼠标按下麦克风按钮也能收尾，否则键盘起录的录音鼠标结束不了
  clickToggleMode.value = true
}

function onVoicePointerUp(event: PointerEvent) {
  if (!holdMode) return
  // 只认主键松开：按住左键时先松开右键（多键手势）不当成收尾，
  // 主键松开才算；合成事件没有 button 时按主键处理
  if (event.button !== 0 && event.button !== undefined) return
  if (voiceState.value === 'recording') {
    releaseVoicePointerListeners()
    if (Date.now() - pressStartedAt < VOICE_TOGGLE_PRESS_MS) {
      // 快速点按：进入点按模式，录音继续，等下一次按下结束
      clickToggleMode.value = true
      return
    }
    void finishVoiceRecording()
    return
  }
  if (voiceState.value === 'starting') {
    // 启动还没完成就松手：记下意图，start 落定后立即收尾
    releasedDuringStart = true
    releaseVoicePointerListeners()
  }
}

/** 系统接管手势（手指滑动触发滚动等）：按住模式结束，已在录就当松手收尾 */
function onVoicePointerCancel() {
  if (!holdMode) return
  if (voiceState.value === 'recording') {
    releaseVoicePointerListeners()
    void finishVoiceRecording()
    return
  }
  if (voiceState.value === 'starting') {
    releasedDuringStart = true
    releaseVoicePointerListeners()
  }
}

function releaseVoicePointerListeners() {
  holdMode = false
  window.removeEventListener('pointerup', onVoicePointerUp)
  window.removeEventListener('pointercancel', onVoicePointerCancel)
}

/** 卸载时丢弃进行中的录音与待重试的识别（不留热麦克风、不留后台请求） */
function abandonVoiceInput() {
  releaseVoicePointerListeners()
  if (recorder) {
    if (recorder.status === 'recording') void recorder.stop().catch(() => undefined)
    // 还在申请设备（权限弹窗未返回）：startVoiceRecording 里的 abandoned
    // 分支会在 start 落定后立即关闭，这里只置位
    voiceAbandoned = true
    recorder = null
  }
  pendingSegments.value = []
  transcribeController?.abort()
  transcribeController = null
  voiceState.value = 'idle'
  voiceErrorKey.value = ''
  voiceErrorMessage.value = ''
}

// ---- 离开守卫：录音中 / 识别还没落地就导航走，会静默丢掉整段录音 ----

/** 录音进行中，或识别失败后录音还在手上：离开丢的都是用户讲的话 */
function needsVoiceLeaveConfirm(): boolean {
  return (
    voiceState.value === 'starting' ||
    voiceState.value === 'recording' ||
    voiceState.value === 'transcribing' ||
    pendingSegments.value.length > 0
  )
}

// 守卫只在 RouterView 树内注册（有 matched route record 才有挂靠点；
// 独立挂载本组件的宿主没有路由记录，注册只会白警告一次）
if (inject(matchedRouteKey, null)) {
  // 录音中/识别在途时导航走会静默丢录音：拦一道让用户确认
  const confirmVoiceLeave = () => {
    if (!needsVoiceLeaveConfirm()) return true
    return window.confirm(t('chat.speech.voiceInputLeaveGuard'))
  }
  onBeforeRouteLeave(confirmVoiceLeave)
  // 会话路由是单条记录（/c/:id），vue-router 对同记录的参数变化只触发 update
  // 守卫、不触发 leave 守卫：侧栏点另一个会话时只有这里能拦住（AppLayout 会
  // 重挂载视图，本组件随即卸载进入 abandonVoiceInput，录音就被静默丢弃了）
  onBeforeRouteUpdate((to, from) => {
    // 按 fullPath 比较：AppLayout 用 fullPath 作视图 key，同一会话内 query /
    // hash 变化也会重挂载视图、静默丢掉录音，同样要弹确认（P3）
    if (to.fullPath === from.fullPath) return true
    return confirmVoiceLeave()
  })
}

/** 路由守卫拦不到关标签页/刷新：用原生确认兜底 */
function onVoiceUnloadGuard(event: BeforeUnloadEvent) {
  if (!needsVoiceLeaveConfirm()) return
  event.preventDefault()
  event.returnValue = ''
}

// ---- 语音通话入口（G5 / W7）：只做入口与禁用态说明 ----

/** 麦克风权限被明确拒绝时提前禁用入口（Permissions API 不可用的环境照常可点，点了由通话流程报错） */
const micDenied = ref(false)

onMounted(() => {
  const permissions = navigator.permissions
  if (!permissions?.query) return
  permissions
    .query({ name: 'microphone' as PermissionName })
    .then((status) => {
      micDenied.value = status.state === 'denied'
      status.onchange = () => {
        micDenied.value = status.state === 'denied'
      }
    })
    .catch(() => undefined)
})

const callUnavailable = computed(
  () =>
    micDenied.value ||
    props.generating ||
    props.joining === true ||
    props.callBlocked === true ||
    voiceBusy.value,
)

/** 进入通话的点击是手势：通话的播报朗读依赖它解锁音频（自动播放策略） */
function onCallEntryClick() {
  unlockSpeechAudio()
  emit('call')
}

/** 通话入口按钮：全屏通话弹层关闭时把焦点还给这里（P2-9） */
const callEntryButton = ref<HTMLButtonElement | null>(null)

function focusCallEntry() {
  callEntryButton.value?.focus()
}

const callEntryTitle = computed(() => {
  if (micDenied.value) return t('chat.call.entryMicDenied')
  // 开流往返窗口与生成中同因：发送已受理、回答马上开始（不新增文案键）
  if (props.generating || props.joining || props.callBlocked) return t('chat.call.entryGenerating')
  if (voiceBusy.value) return t('chat.call.entryVoiceInput')
  return t('chat.call.entryHint')
})

// ---- 语音设置（W7）：音色 + 边生成边朗读开关 ----

// 当前朗读音色；null = 未设置（「跟随渠道」）：合成请求不带 voice，由服务端
// 用渠道配置的默认音色（渠道也没配时内置星遥）
const speechVoice = ref<SpeechVoicePref>(getSpeechVoice())
const autoReadEnabled = ref(isAutoReadEnabled())

function pickVoice(voice: SpeechVoicePref) {
  speechVoice.value = voice
  if (voice) setSpeechVoice(voice)
  else clearSpeechVoice()
}

function toggleAutoRead() {
  // 菜单点击本身就是手势：开关打开后跟随生成的音频从这次手势起已解锁
  unlockSpeechAudio()
  autoReadEnabled.value = !autoReadEnabled.value
  setAutoReadEnabled(autoReadEnabled.value)
  toast.success(autoReadEnabled.value ? t('chat.speech.autoReadOn') : t('chat.speech.autoReadOff'))
}

/** 菜单打开时懒加载音色清单；失败退回内置两个音色（契约固定两种） */
async function loadVoices() {
  if (voices.value.length > 0 || voicesLoadFailed.value) return
  try {
    const list = await apiListVoices()
    if (list.length > 0) voices.value = list
    else voicesLoadFailed.value = true
  } catch {
    voicesLoadFailed.value = true
  }
}

watch(voiceMenuOpen, (open) => {
  if (open) void loadVoices()
})

const voiceOptions = computed<SpeechVoice[]>(() => {
  if (voices.value.length > 0) return voices.value
  // 接口不可用时的兜底清单（openapi 契约：固定 stella/tide 两种），名称走 locales
  return [
    { id: 'stella', name: t('chat.speech.voiceStella'), description: null },
    { id: 'tide', name: t('chat.speech.voiceTide'), description: null },
  ]
})

defineOptions({ inheritAttrs: false })
</script>

<template>
  <div class="border-t border-line bg-app p-3 md:p-4" @dragover.prevent @drop="onDrop">
    <!-- 附件预览 -->
    <div v-if="attachments.length > 0" class="mb-2 flex flex-wrap gap-2">
      <span
        v-for="attachment in attachments"
        :key="attachment.key"
        class="inline-flex max-w-52 items-center gap-1.5 rounded-control border border-line bg-panel px-2 py-1 text-12 text-fg-secondary"
        :data-status="attachment.status"
        :data-testid="attachment.kind === 'document' ? 'document-chip' : 'image-chip'"
      >
        <Icon
          :name="
            attachment.status === 'error'
              ? 'alertCircle'
              : attachment.kind === 'image'
                ? 'image'
                : 'list'
          "
          :size="13"
          :class="attachment.status === 'error' ? 'text-danger' : 'text-fg-placeholder'"
        />
        <span class="truncate">{{ attachment.fileName }}</span>
        <span v-if="attachment.status === 'uploading'" class="text-11 text-fg-placeholder">
          {{ t('chat.uploading') }}
        </span>
        <span
          v-else-if="attachment.kind === 'document' && attachment.status !== 'error'"
          class="text-11 text-fg-placeholder"
        >
          {{ formatBytes(attachment.sizeBytes) }}
        </span>
        <span v-else-if="attachment.compressed" class="text-11 text-fg-placeholder">
          {{ t('chat.compressedNote') }}
        </span>
        <!-- 文档上传失败：原始文件还在，可原地重试（草稿恢复的附件拿不回文件，不出现） -->
        <button
          v-if="
            attachment.status === 'error' &&
            attachment.kind === 'document' &&
            rawFile.has(attachment.key)
          "
          type="button"
          class="inline-flex size-5 items-center justify-center rounded-control text-danger outline-none hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('chat.retryUpload')"
          :title="t('chat.retryUpload')"
          data-testid="attachment-retry"
          @click="retryUpload(attachment.key)"
        >
          <Icon name="refresh" :size="12" />
        </button>
        <button
          type="button"
          class="inline-flex size-5 items-center justify-center rounded-control outline-none hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('chat.removeAttachment')"
          @click="removeAttachment(attachment.key)"
        >
          <Icon name="x" :size="12" />
        </button>
      </span>
    </div>

    <!-- 语音输入状态条（G3）：录音中 / 识别中 / 出错（可重试） -->
    <div
      v-if="voiceState !== 'idle'"
      class="mb-2 flex flex-wrap items-center gap-2 rounded-card border px-3 py-2 text-13"
      :class="voiceState === 'error' ? 'border-danger/40 bg-danger/10' : 'border-line bg-panel'"
      data-testid="voice-panel"
    >
      <!-- 录音中：脉冲点 + 时长 + 实时音量条 + 模式提示 -->
      <template v-if="voiceState === 'recording' || voiceState === 'starting'">
        <span class="relative flex size-2.5 shrink-0">
          <span
            v-if="voiceState === 'recording'"
            class="absolute inline-flex size-full animate-ping rounded-full bg-danger/60"
          />
          <span class="relative inline-flex size-2.5 rounded-full bg-danger" />
        </span>
        <span
          class="font-mono tabular-nums text-fg"
          data-testid="voice-duration"
          :aria-label="t('chat.speech.durationLabel')"
        >
          {{ voiceDurationText(voiceDurationMs) }}
        </span>
        <div
          class="h-1.5 max-w-40 min-w-24 flex-1 overflow-hidden rounded-full bg-panel-secondary"
          role="img"
          :aria-label="t('chat.speech.levelLabel')"
          data-testid="voice-level-bar"
        >
          <div
            class="h-full rounded-full bg-primary transition-[width] duration-100"
            :style="{ width: voiceLevelPercent }"
          />
        </div>
        <span class="text-12 text-fg-secondary">
          {{
            clickToggleMode
              ? t('chat.speech.voiceInputClickStop')
              : t('chat.speech.voiceInputRecording')
          }}
        </span>
      </template>

      <!-- 识别中 -->
      <template v-else-if="voiceState === 'transcribing'">
        <Spinner :size="14" />
        <span class="text-fg-secondary" data-testid="voice-transcribing">
          {{ t('chat.speech.voiceInputTranscribing') }}
        </span>
      </template>

      <!-- 出错：权限被拒给说明；识别失败可重试（录音还在），不清已输入内容 -->
      <template v-else>
        <Icon name="alertCircle" :size="15" class="shrink-0 text-danger" />
        <div class="min-w-0 flex-1">
          <p class="text-fg" data-testid="voice-error">
            {{
              voiceErrorMessage ||
              (voiceErrorKey ? t(voiceErrorKey) : t('chat.speech.voiceInputFailed'))
            }}
          </p>
          <p v-if="voiceErrorDenied" class="mt-0.5 text-12 text-fg-secondary">
            {{ t('chat.speech.micPermissionBody') }}
          </p>
        </div>
        <button
          v-if="pendingSegments.length > 0"
          type="button"
          class="inline-flex h-8 items-center gap-1.5 rounded-control border border-line bg-panel px-2.5 text-12 text-fg outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('chat.speech.voiceInputRetry')"
          data-testid="voice-retry"
          @click="retryVoiceTranscribe"
        >
          <Icon name="refresh" :size="13" />
          {{ t('chat.speech.voiceInputRetry') }}
        </button>
        <button
          type="button"
          class="inline-flex size-7 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('common.close')"
          data-testid="voice-cancel"
          @click="dismissVoiceError"
        >
          <Icon name="x" :size="14" />
        </button>
      </template>
    </div>

    <div
      class="flex items-end gap-2 rounded-overlay border border-line bg-panel p-2 pl-3 shadow-e1 focus-within:border-primary/50"
    >
      <textarea
        ref="textarea"
        v-model="content"
        rows="1"
        class="max-h-52 min-h-10 flex-1 resize-none bg-transparent py-2 text-14 leading-5 text-fg outline-none placeholder:text-fg-placeholder"
        :placeholder="t('chat.placeholder')"
        :aria-label="t('chat.inputLabel')"
        @input="autoGrow"
        @keydown="onKeyDown"
        @paste="onPaste"
        @compositionstart="composing = true"
        @compositionend="onCompositionEnd"
      />
      <input
        ref="fileInput"
        type="file"
        accept="image/*"
        multiple
        class="hidden"
        :aria-hidden="true"
        @change="
          (event) => {
            const target = event.target as HTMLInputElement
            if (target.files) void addFiles(target.files)
            target.value = ''
          }
        "
      />
      <input
        ref="docInput"
        type="file"
        :accept="DOCUMENT_ACCEPT"
        multiple
        class="hidden"
        :aria-hidden="true"
        @change="
          (event) => {
            const target = event.target as HTMLInputElement
            if (target.files) void addFiles(target.files)
            target.value = ''
          }
        "
      />
      <!-- 语音输入（G3）：按住说话；快速点按切换为点按开始/再点结束。
           touch-action:none 防止按住时手指滑动触发滚动抢走指针（pointercancel） -->
      <button
        type="button"
        class="inline-flex size-10 shrink-0 touch-none items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
        :class="
          voiceState === 'recording' || voiceState === 'starting' ? 'text-danger' : 'hover:text-fg'
        "
        :aria-label="t('chat.speech.voiceInput')"
        :title="t('chat.speech.voiceInputHoldHint')"
        :aria-pressed="voiceState === 'recording'"
        data-testid="voice-input-button"
        @pointerdown="onVoicePointerDown"
        @keydown.enter.prevent="onVoiceKeyToggle"
        @keydown.space.prevent="onVoiceKeyToggle"
      >
        <Icon name="mic" :size="18" />
      </button>
      <!-- 语音通话入口（G5）：全屏通话界面挂在对话视图上，这里只发信号 -->
      <button
        ref="callEntryButton"
        type="button"
        class="inline-flex size-10 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40 disabled:pointer-events-none disabled:opacity-45"
        :aria-label="t('chat.call.entry')"
        :title="callEntryTitle"
        :disabled="callUnavailable"
        data-testid="voice-call-button"
        @click="onCallEntryClick"
      >
        <Icon name="mic" :size="18" />
      </button>
      <!-- 语音设置（W7）：朗读音色 + 边生成边朗读开关（输入栏旁小菜单） -->
      <DropdownMenuRoot v-model:open="voiceMenuOpen">
        <DropdownMenuTrigger
          class="inline-flex size-10 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('chat.speech.settingsTitle')"
          :title="t('chat.speech.settingsTitle')"
          data-testid="speech-settings-button"
        >
          <Icon name="settings" :size="18" />
        </DropdownMenuTrigger>
        <DropdownMenuPortal>
          <DropdownMenuContent
            align="end"
            :side-offset="4"
            class="z-50 min-w-60 rounded-card border border-line bg-panel p-1 shadow-e3"
          >
            <p class="px-2.5 py-1.5 text-12 text-fg-placeholder">
              {{ t('chat.speech.voiceLabel') }}
            </p>
            <!-- 「跟随渠道」= 未设置个人偏好：合成请求不带 voice，服务端用渠道默认音色 -->
            <DropdownMenuItem
              class="cursor-pointer rounded-control px-2.5 py-1.5 outline-none data-[highlighted]:bg-panel-secondary"
              data-testid="speech-voice-follow"
              @select="pickVoice(null)"
            >
              <div class="flex w-full items-center justify-between gap-3">
                <div class="min-w-0">
                  <p class="text-13 text-fg">{{ t('chat.speech.voiceFollow') }}</p>
                  <p class="mt-0.5 text-11 text-fg-placeholder">
                    {{ t('chat.speech.voiceFollowHint') }}
                  </p>
                </div>
                <Icon
                  v-if="speechVoice === null"
                  name="check"
                  :size="14"
                  class="shrink-0 text-primary"
                />
              </div>
            </DropdownMenuItem>
            <DropdownMenuItem
              v-for="voice in voiceOptions"
              :key="voice.id"
              class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
              :data-testid="`speech-voice-${voice.id}`"
              @select="pickVoice(voice.id)"
            >
              <span class="truncate">{{ voice.name }}</span>
              <span v-if="voice.description" class="truncate text-11 text-fg-placeholder">
                {{ voice.description }}
              </span>
              <Icon
                v-if="speechVoice === voice.id"
                name="check"
                :size="14"
                class="ml-auto shrink-0 text-primary"
              />
            </DropdownMenuItem>
            <div class="my-1 border-t border-line" />
            <!-- 规范的菜单项复选框写法：role="switch" 不允许嵌在 role="menuitem" 里 -->
            <DropdownMenuCheckboxItem
              class="cursor-pointer gap-0 rounded-control px-2.5 py-2 outline-none data-[highlighted]:bg-panel-secondary"
              :model-value="autoReadEnabled"
              data-testid="speech-auto-read"
              @select.prevent="toggleAutoRead"
            >
              <div class="flex w-full items-center justify-between gap-3">
                <div class="min-w-0">
                  <p class="text-13 text-fg">{{ t('chat.speech.autoReadLabel') }}</p>
                  <p class="mt-0.5 text-11 text-fg-placeholder">
                    {{ t('chat.speech.autoReadHint') }}
                  </p>
                </div>
                <Icon
                  v-if="autoReadEnabled"
                  name="check"
                  :size="14"
                  class="ml-auto shrink-0 text-primary"
                />
              </div>
            </DropdownMenuCheckboxItem>
          </DropdownMenuContent>
        </DropdownMenuPortal>
      </DropdownMenuRoot>
      <button
        type="button"
        class="inline-flex size-10 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
        :aria-label="t('chat.addImage')"
        :title="t('chat.addImage')"
        @click="fileInput?.click()"
      >
        <Icon name="image" :size="18" />
      </button>
      <!-- 文档附件入口：与添加图片并列的独立按钮。两个入口都是一步直达，
           菜单反而多一次点击；粘贴 / 拖入在 addFiles 里按类型自动分流 -->
      <button
        type="button"
        class="inline-flex size-10 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
        :aria-label="t('chat.addDocument')"
        :title="t('chat.addDocument')"
        data-testid="add-document"
        @click="docInput?.click()"
      >
        <Icon name="list" :size="18" />
      </button>
      <!-- 手绘白板入口（S20）：与附件按钮并列，弹层导出的 PNG 走选图路径 -->
      <button
        type="button"
        class="inline-flex size-10 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
        :aria-label="t('chat.whiteboard.entry')"
        :title="t('chat.whiteboard.entry')"
        data-testid="whiteboard-button"
        @click="whiteboardOpen = true"
      >
        <Icon name="brush" :size="18" />
      </button>
      <!-- E7 旁观接入：发送与停止并存（发送会得到 409，按现有逻辑提示） -->
      <button
        v-if="joining && !generating"
        type="button"
        class="inline-flex size-10 shrink-0 items-center justify-center rounded-control border border-line bg-panel text-fg outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
        :aria-label="t('chat.stop')"
        :title="t('chat.stop')"
        @click="emit('stop')"
      >
        <Icon name="stop" :size="16" />
      </button>
      <!-- 生成中是「停止」，否则是「发送」（品牌渐变是规划书允许的渐变场景） -->
      <button
        v-if="generating"
        type="button"
        data-testid="stop-button"
        class="inline-flex size-10 shrink-0 items-center justify-center rounded-control border border-line bg-panel text-fg outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
        :aria-label="t('chat.stop')"
        :title="t('chat.stop')"
        @click="emit('stop')"
      >
        <Icon name="stop" :size="16" />
      </button>
      <button
        v-else
        type="button"
        data-testid="send-button"
        class="inline-flex size-10 shrink-0 items-center justify-center rounded-control bg-gradient-to-br from-gradient-from to-gradient-to text-white outline-none transition-opacity duration-150 hover:opacity-90 focus-visible:ring-2 focus-visible:ring-primary/40 disabled:pointer-events-none disabled:opacity-45"
        :aria-label="t('chat.send')"
        :title="t('chat.send')"
        :disabled="!canSend || uploading"
        @click="submit"
      >
        <Icon name="send" :size="18" />
      </button>
    </div>
    <!-- 手绘白板弹层（S20）：reka-ui 传送门外渲染，「加入对话」回 onWhiteboardSubmit -->
    <WhiteboardDialog v-model:open="whiteboardOpen" @submit="onWhiteboardSubmit" />
  </div>
</template>
