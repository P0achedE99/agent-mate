<script setup lang="ts">
/**
 * 速记详情（V3）：逐段回听对照、全文与复制、交给助手整理（处理中轮询）、
 * 编辑标题与标签、失败重试、删除（二次确认）；会议纪要（生成/编辑/建待办）。
 *
 * 契约只有整篇的 text（段与段之间用换行拼接），没有逐段文字接口，
 * 逐段对照按换行拆分全文做近似展示。转写/润色未到终态时每 3 秒轮询详情。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Input, Label, Skeleton, Textarea } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiDeleteVoiceNote,
  apiGetVoiceNote,
  apiRefineVoiceNote,
  apiRetryVoiceNote,
  apiUpdateVoiceNote,
  type VoiceNoteItem,
  type VoiceNoteRefineStatus,
  type VoiceNoteStatus,
  type VoiceNoteUpdateInput,
} from '@/api/voiceNotes'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'
import { formatDateTime } from '@/lib/datetime'
import { formatDurationMs, parseTagsInput, splitSegmentLines } from './format'
import VoiceNoteMinutesCard from './VoiceNoteMinutesCard.vue'

const props = withDefaults(
  defineProps<{
    noteId: string
    /** 轮询间隔（毫秒）；测试可调小，真实环境 3 秒 */
    pollIntervalMs?: number
  }>(),
  { pollIntervalMs: 3000 },
)

const emit = defineEmits<{ back: []; deleted: [] }>()

const { t } = useI18n()

const note = ref<VoiceNoteItem | null>(null)
const loading = ref(true)
const loadError = ref<string | null>(null)
const notFound = ref(false)

// ---- 轮询（非终态 3 秒一次，到终态或离开页面即停） ----
let pollTimer: ReturnType<typeof setTimeout> | null = null
let pollInFlight = false
let disposed = false
/** 轮询连续失败次数：只在连续失败的第一条给提示，避免每轮都刷一条 toast */
let pollFailures = 0

/** 转写或润色任一还在排队/处理中就算非终态 */
function isBusy(item: VoiceNoteItem): boolean {
  return (
    item.status === 'pending' ||
    item.status === 'transcribing' ||
    item.refineStatus === 'pending' ||
    item.refineStatus === 'processing'
  )
}

async function refresh(): Promise<void> {
  try {
    note.value = await apiGetVoiceNote(props.noteId)
    audioFetchedAt = Date.now()
    loadError.value = null
    notFound.value = false
    pollFailures = 0
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) {
      notFound.value = true
      note.value = null
      return
    }
    // 轮询中偶发的网络错误不打断页面：保留旧数据，下轮再试
    loadError.value = e instanceof ApiError ? e.message : t('common.error')
    // 还有旧数据可看时轮询失败：提示「正在重试」而不是让页面无声地停在旧数据上；
    // 连续失败只提示一次，恢复成功后重新计数
    if (note.value) {
      pollFailures += 1
      if (pollFailures === 1) toast.error(t('voiceNote.refreshFailedRetry'))
    }
  }
}

function schedulePoll(): void {
  if (disposed || pollTimer) return
  if (!note.value || !isBusy(note.value)) return
  pollTimer = setTimeout(async () => {
    pollTimer = null
    if (disposed) return
    if (pollInFlight) {
      schedulePoll()
      return
    }
    pollInFlight = true
    await refresh()
    pollInFlight = false
    schedulePoll()
  }, props.pollIntervalMs)
}

/** 首次加载失败（非 404）的重试入口：回到加载态重新拉详情 */
async function retryLoad(): Promise<void> {
  loading.value = true
  await refresh()
  loading.value = false
  schedulePoll()
}

onMounted(async () => {
  await refresh()
  loading.value = false
  schedulePoll()
})

onBeforeUnmount(() => {
  disposed = true
  if (pollTimer) clearTimeout(pollTimer)
  pollTimer = null
})

/** 动作后的统一刷新：立刻拉一次并恢复轮询（若仍未到终态） */
async function refreshAndPoll(): Promise<void> {
  await refresh()
  schedulePoll()
}

// ---- 回听对照 ----
/** 预签名地址名义 10 分钟有效；提前 1 分钟视为过期，回听前重新拉详情换新地址 */
const AUDIO_TTL_MS = 10 * 60 * 1000
const AUDIO_REFRESH_MARGIN_MS = 60 * 1000
let audioFetchedAt = 0

const audioRef = ref<HTMLAudioElement | null>(null)
const playingIndex = ref<number | null>(null)
const loadingAudioIndex = ref<number | null>(null)
/** 当前载入 audio 元素的段序号：error 事件不带上下文，据此定位不可播的段 */
let activeSegmentIndex = -1
/**
 * 已确认不可回听的段：回听地址为空（服务端把过期录音的地址置 null），或
 * 播放请求被上游 410 拒绝。语音纳入 7 天保留期后这些段的音频文件已清理，
 * 重试必然再失败，故本会话内直接禁用播放入口、不再反复重试。
 */
const expiredSegments = ref(new Set<number>())

/** 翻转为过期态：该段的播放入口随即禁用（页面不刷新时格子即时变化） */
function confirmSegmentExpired(index: number): void {
  if (expiredSegments.value.has(index)) return
  const next = new Set(expiredSegments.value)
  next.add(index)
  expiredSegments.value = next
}

/** 是否按过期占位渲染：地址为空即视为过期（服务端只对过期录音置 null） */
function isSegmentExpired(index: number): boolean {
  return expiredSegments.value.has(index) || segmentUrl(index) === null
}

/** 逐段文字：全文按换行拆出来对齐到段；转写未完成时为空 */
const segmentLines = computed(() =>
  note.value ? splitSegmentLines(note.value.text, note.value.segmentCount) : [],
)

function segmentUrl(index: number): string | null {
  return note.value?.audioUrls[index] ?? null
}

async function togglePlay(index: number): Promise<void> {
  if (playingIndex.value === index) {
    audioRef.value?.pause()
    playingIndex.value = null
    return
  }
  loadingAudioIndex.value = index
  try {
    // 地址快过期就先重新拉详情：点播放时拿到的一定是新鲜预签名地址
    if (Date.now() - audioFetchedAt > AUDIO_TTL_MS - AUDIO_REFRESH_MARGIN_MS) {
      await refresh()
    }
    const url = segmentUrl(index)
    const audio = audioRef.value
    if (!url || !audio) return
    activeSegmentIndex = index
    audio.src = url
    try {
      await audio.play()
    } catch (e) {
      playingIndex.value = null
      // 自动播放策略拦截与资源不可用都走这里：只有后者（预签名地址被 410
      // 拒绝、解码失败等）按过期占位处理；权限拒绝的文件本身可能还在，
      // 仍提示用户重试而不是误标过期
      if (e instanceof DOMException && e.name === 'NotAllowedError') {
        toast.error(t('voiceNote.playFailed'))
        return
      }
      confirmSegmentExpired(index)
      return
    }
    playingIndex.value = index
  } finally {
    loadingAudioIndex.value = null
  }
}

function onAudioEnded(): void {
  playingIndex.value = null
}

/**
 * 媒体加载/播放中途出错（error 事件）：预签名地址被服务端 410 拒绝会落到
 * 这里，按过期占位处理并复位回听状态，按钮不卡在「停止回听」。
 */
function onAudioError(): void {
  if (activeSegmentIndex >= 0) {
    confirmSegmentExpired(activeSegmentIndex)
    activeSegmentIndex = -1
  }
  playingIndex.value = null
}

// ---- 全文与复制 ----
const copying = ref(false)

async function copyText(text: string): Promise<void> {
  copying.value = true
  try {
    await navigator.clipboard.writeText(text)
    toast.success(t('voiceNote.copied'))
  } catch {
    toast.error(t('voiceNote.copyFailed'))
  } finally {
    copying.value = false
  }
}

// ---- 编辑标题与标签 ----
const editOpen = ref(false)
const editForm = ref({ title: '', tagsRaw: '' })
const editError = ref<string | null>(null)
const editing = ref(false)

function openEdit(): void {
  if (!note.value) return
  editForm.value = { title: note.value.title, tagsRaw: note.value.tags.join(', ') }
  editError.value = null
  editOpen.value = true
}

async function submitEdit(): Promise<void> {
  if (!note.value || editing.value) return
  editError.value = null
  const title = editForm.value.title.trim()
  // 契约允许空标题（展示回落正文首行），本地只拦超长
  if (title.length > 200) {
    editError.value = t('voiceNote.errorTitleInvalid')
    return
  }
  const tags = parseTagsInput(editForm.value.tagsRaw)
  // 超限给本地校验提示而不是静默截断：丢内容的事让用户自己决定
  if (tags.length > 20) {
    editError.value = t('voiceNote.errorTagsTooMany')
    return
  }
  if (tags.some((tag) => tag.length > 30)) {
    editError.value = t('voiceNote.errorTagTooLong')
    return
  }
  // 只带真正改动的字段：未改动的字段不发，避免无意义的整组替换
  const patch: VoiceNoteUpdateInput = {}
  if (title !== note.value.title) patch.title = title
  if (tags.join('\n') !== note.value.tags.join('\n')) patch.tags = tags
  // 空标题是合法改动（展示回落正文首行），判「无改动」必须按字段是否出现
  if (patch.title === undefined && patch.tags === undefined) {
    editOpen.value = false
    return
  }
  editing.value = true
  try {
    note.value = await apiUpdateVoiceNote(props.noteId, patch)
    editOpen.value = false
    toast.success(t('voiceNote.editSavedToast'))
  } catch (e) {
    editError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    editing.value = false
  }
}

// ---- 交给助手整理 ----
const refineInstruction = ref('')
const refining = ref(false)

const refineBusy = computed(
  () => note.value?.refineStatus === 'pending' || note.value?.refineStatus === 'processing',
)

async function submitRefine(): Promise<void> {
  if (!note.value || refining.value || refineBusy.value) return
  if (note.value.status !== 'ready') return
  refining.value = true
  try {
    note.value = await apiRefineVoiceNote(props.noteId, refineInstruction.value || undefined)
    toast.success(t('voiceNote.refineAcceptedToast'))
    await refreshAndPoll()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    refining.value = false
  }
}

// ---- 会议纪要：卡片自身管理加载与编辑，这里只负责回刷速记的 has_minutes ----
async function onMinutesChanged(): Promise<void> {
  await refresh()
  schedulePoll()
}

// ---- 转写失败重试 ----
const retrying = ref(false)

async function submitRetry(): Promise<void> {
  if (!note.value || retrying.value) return
  retrying.value = true
  try {
    note.value = await apiRetryVoiceNote(props.noteId)
    toast.success(t('voiceNote.retriedToast'))
    await refreshAndPoll()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    retrying.value = false
  }
}

// ---- 删除 ----
const deleteOpen = ref(false)
const deleting = ref(false)
async function submitDelete(): Promise<void> {
  if (!note.value || deleting.value) return
  deleting.value = true
  try {
    await apiDeleteVoiceNote(props.noteId)
    deleteOpen.value = false
    toast.success(t('voiceNote.deletedToast'))
    emit('deleted')
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    deleting.value = false
  }
}

// ---- 展示辅助 ----
function statusBadgeVariant(status: VoiceNoteStatus): 'primary' | 'warning' | 'danger' | 'neutral' {
  if (status === 'ready') return 'primary'
  if (status === 'failed') return 'danger'
  return 'warning'
}

function refineBadgeVariant(status: VoiceNoteRefineStatus): 'primary' | 'warning' | 'danger' | 'neutral' {
  if (status === 'ready') return 'primary'
  if (status === 'failed') return 'danger'
  return 'warning'
}

const statusText = computed(() =>
  note.value ? t(`voiceNote.status.${note.value.status}`) : '',
)
const refineStatusText = computed(() =>
  note.value && note.value.refineStatus !== 'none'
    ? t(`voiceNote.refineStatus.${note.value.refineStatus}`)
    : '',
)
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="voice-note-detail">
    <div class="flex items-start gap-3">
      <Button variant="ghost" size="sm" data-testid="detail-back" @click="emit('back')">
        <Icon name="chevronLeft" :size="16" />
        {{ t('voiceNote.backToList') }}
      </Button>
    </div>

    <!-- 加载中 -->
    <template v-if="loading">
      <Skeleton class="h-10 w-2/3" />
      <Skeleton class="h-40 w-full" />
    </template>

    <!-- 不存在或已删除 -->
    <Card v-else-if="notFound" class="space-y-3 p-6 text-center" data-testid="detail-not-found">
      <Icon name="alertCircle" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('voiceNote.notFoundTitle') }}</p>
      <p class="text-13 text-fg-secondary">{{ t('voiceNote.notFoundBody') }}</p>
      <Button variant="secondary" size="sm" class="mx-auto" @click="emit('back')">
        {{ t('voiceNote.backToList') }}
      </Button>
    </Card>

    <!-- 首次加载失败（非 404）：还没有可展示的数据，给说明与重试而不是白屏 -->
    <Card
      v-else-if="loadError && !note"
      class="space-y-3 p-6 text-center"
      data-testid="detail-load-error"
    >
      <Icon name="alertCircle" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg" data-testid="detail-load-error-text">{{ loadError }}</p>
      <Button
        variant="secondary"
        size="sm"
        class="mx-auto"
        data-testid="detail-load-retry"
        @click="retryLoad"
      >
        {{ t('common.retry') }}
      </Button>
    </Card>

    <template v-else-if="note">
      <!-- 头部：标题、状态、元信息与操作 -->
      <div class="space-y-2" data-testid="detail-header">
        <div class="flex flex-wrap items-center gap-2">
          <h1 class="min-w-0 flex-1 truncate text-20 font-semibold text-fg" data-testid="detail-title">
            {{ note.title || note.text.split('\n')[0] || t('voiceNote.fallbackTitle') }}
          </h1>
          <Badge :variant="statusBadgeVariant(note.status)" data-testid="detail-status">
            {{ statusText }}
          </Badge>
          <!-- 文字速记：来源徽标；详情里不出现回听与录音相关区块 -->
          <Badge v-if="note.source === 'text'" variant="neutral" data-testid="detail-source">
            {{ t('voiceNote.sourceBadge') }}
          </Badge>
          <Badge
            v-if="refineStatusText"
            :variant="refineBadgeVariant(note.refineStatus)"
            data-testid="detail-refine-status"
          >
            {{ refineStatusText }}
          </Badge>
        </div>
        <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-12 text-fg-placeholder">
          <template v-if="note.source === 'audio'">
            <span data-testid="detail-duration">
              {{ t('voiceNote.fieldDuration') }} {{ formatDurationMs(note.durationMs) }}
            </span>
            <span>{{ t('voiceNote.segmentCount', { count: note.segmentCount }) }}</span>
          </template>
          <span>{{ t('voiceNote.fieldCreatedAt') }} {{ formatDateTime(note.createdAt) }}</span>
        </div>
        <div v-if="note.tags.length" class="flex flex-wrap gap-1.5" data-testid="detail-tags">
          <Badge v-for="tag in note.tags" :key="tag" variant="neutral">#{{ tag }}</Badge>
        </div>
        <div class="flex flex-wrap gap-2">
          <Button variant="secondary" size="sm" data-testid="detail-edit" @click="openEdit">
            <Icon name="pencil" :size="14" />
            {{ t('common.edit') }}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            data-testid="detail-delete"
            @click="deleteOpen = true"
          >
            <Icon name="trash" :size="14" />
            {{ t('common.delete') }}
          </Button>
        </div>
        <Alert
          v-if="note.status === 'failed'"
          variant="danger"
          :title="t('voiceNote.failedTitle')"
          data-testid="detail-error"
        >
          <p class="text-13 text-fg-secondary">{{ note.errorMessage || t('common.error') }}</p>
          <Button
            variant="secondary"
            size="sm"
            class="mt-2"
            :loading="retrying"
            data-testid="detail-retry"
            @click="submitRetry"
          >
            <Icon name="refresh" :size="14" />
            {{ t('voiceNote.retry') }}
          </Button>
        </Alert>
      </div>

      <!-- 逐段回听对照（录音速记才有；文字速记直接看下面的全文） -->
      <Card v-if="note.source === 'audio'" class="p-4" data-testid="detail-segments">
        <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.segmentsTitle') }}</p>
        <ul class="mt-2 space-y-2">
          <li
            v-for="(_, index) in note.segmentCount"
            :key="index"
            class="flex items-start gap-3 rounded-control bg-panel-secondary px-3 py-2"
            :data-testid="`segment-row-${index}`"
          >
            <!-- 已过期：占位 + 禁用的播放入口，不再发必然失败的请求
                （口径与对话附件的过期占位一致：语音只保留 7 天） -->
            <div
              v-if="isSegmentExpired(index)"
              class="flex shrink-0 items-center gap-2"
              :data-testid="`segment-expired-${index}`"
            >
              <Button
                variant="secondary"
                size="sm"
                disabled
                :aria-label="t('voiceNote.playSegment', { index: index + 1 })"
                :data-testid="`segment-play-${index}`"
              >
                <Icon name="chevronRight" :size="14" />
                {{ t('voiceNote.play') }}
              </Button>
              <span class="text-12 leading-5 text-fg-placeholder">
                {{ t('voiceNote.segmentExpired') }}
              </span>
            </div>
            <Button
              v-else-if="segmentUrl(index)"
              variant="secondary"
              size="sm"
              :loading="loadingAudioIndex === index"
              :aria-label="t('voiceNote.playSegment', { index: index + 1 })"
              :data-testid="`segment-play-${index}`"
              @click="togglePlay(index)"
            >
              <Icon :name="playingIndex === index ? 'stop' : 'chevronRight'" :size="14" />
              {{ playingIndex === index ? t('voiceNote.pause') : t('voiceNote.play') }}
            </Button>
            <p class="min-w-0 flex-1 text-14 leading-6 text-fg" :data-testid="`segment-text-${index}`">
              <template v-if="note.status === 'ready'">{{ segmentLines[index] || t('voiceNote.segmentEmptyText') }}</template>
              <template v-else-if="note.status === 'failed'">{{ t('voiceNote.segmentFailedText') }}</template>
              <template v-else>{{ t('voiceNote.segmentTranscribing') }}</template>
            </p>
          </li>
        </ul>
        <!-- 播放器：预签名 WAV 地址，元素常驻便于复用与测试 -->
        <audio
          ref="audioRef"
          class="hidden"
          data-testid="detail-audio"
          @ended="onAudioEnded"
          @error="onAudioError"
        />
      </Card>

      <!-- 全文 -->
      <Card class="space-y-3 p-4" data-testid="detail-text-card">
        <div class="flex items-center justify-between gap-3">
          <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.fullTextTitle') }}</p>
          <Button
            v-if="note.status === 'ready' && note.text"
            variant="ghost"
            size="sm"
            :disabled="copying"
            data-testid="copy-full-text"
            @click="copyText(note.text)"
          >
            <Icon name="copy" :size="14" />
            {{ t('voiceNote.copyFullText') }}
          </Button>
        </div>
        <p
          v-if="note.status === 'ready'"
          class="whitespace-pre-wrap text-14 leading-7 text-fg"
          data-testid="full-text"
        >
          {{ note.text }}
        </p>
        <div v-else-if="note.status === 'failed'" class="text-13 text-fg-secondary">
          {{ t('voiceNote.textUnavailableFailed') }}
        </div>
        <div v-else class="space-y-2" data-testid="text-loading">
          <Skeleton class="h-4 w-full" />
          <Skeleton class="h-4 w-5/6" />
          <Skeleton class="h-4 w-2/3" />
          <p class="pt-1 text-12 text-fg-placeholder">{{ t('voiceNote.transcribingHint') }}</p>
        </div>
      </Card>

      <!-- 交给助手整理 -->
      <Card class="space-y-3 p-4" data-testid="detail-refine">
        <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.refineTitle') }}</p>
        <template v-if="refineBusy">
          <p class="flex items-center gap-2 text-13 text-fg-secondary" data-testid="refine-processing">
            <Icon name="refresh" :size="14" class="animate-spin" />
            {{ t('voiceNote.refineProcessing') }}
          </p>
        </template>
        <template v-else>
          <div class="space-y-1.5">
            <Label for="refine-instruction">{{ t('voiceNote.refineInstructionLabel') }}</Label>
            <Textarea
              id="refine-instruction"
              v-model="refineInstruction"
              :maxlength="500"
              show-count
              :rows="3"
              :placeholder="t('voiceNote.refineInstructionPlaceholder')"
              :disabled="note.status !== 'ready'"
              data-testid="refine-instruction"
            />
          </div>
          <Button
            :loading="refining"
            :disabled="note.status !== 'ready'"
            data-testid="refine-submit"
            @click="submitRefine"
          >
            <Icon name="sparkles" :size="16" />
            {{ t('voiceNote.refineSubmit') }}
          </Button>
        </template>
        <div
          v-if="note.refineStatus === 'ready' && note.refinedText"
          class="space-y-2 rounded-card border border-line p-3"
          data-testid="refined-result"
        >
          <div class="flex items-center justify-between gap-3">
            <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.refineResultTitle') }}</p>
            <Button
              variant="ghost"
              size="sm"
              :disabled="copying"
              data-testid="copy-refined"
              @click="copyText(note.refinedText ?? '')"
            >
              <Icon name="copy" :size="14" />
              {{ t('voiceNote.copyFullText') }}
            </Button>
          </div>
          <!-- refined_text 可以是 Markdown：复用对话页的渲染组件（净化后的 HTML），不改它 -->
          <div data-testid="refined-text" class="text-14 leading-7 text-fg">
            <MarkdownContent :text="note.refinedText ?? ''" />
          </div>
        </div>
        <Alert
          v-if="note.refineStatus === 'failed'"
          variant="warning"
          :title="t('voiceNote.refineFailedHint')"
          data-testid="refine-failed"
        />
      </Card>

      <!-- 会议纪要（S17）：生成 / 展示 / 编辑 / 建待办，卡片内部自管状态 -->
      <VoiceNoteMinutesCard
        :note-id="props.noteId"
        :note-status="note.status"
        :has-minutes="note.hasMinutes"
        @changed="onMinutesChanged"
      />
    </template>

    <!-- 编辑标题与标签 -->
    <Dialog
      :open="editOpen"
      :title="t('voiceNote.editTitle')"
      @update:open="(v) => (v ? null : (editOpen = false))"
    >
      <div class="space-y-4">
        <Alert v-if="editError" variant="danger" :title="editError" data-testid="edit-error" />
        <div class="space-y-1.5">
          <Label for="voice-note-edit-title">{{ t('voiceNote.fieldTitle') }}</Label>
          <Input
            id="voice-note-edit-title"
            v-model="editForm.title"
            :maxlength="200"
            data-testid="edit-title"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="voice-note-edit-tags">{{ t('voiceNote.fieldTags') }}</Label>
          <Input
            id="voice-note-edit-tags"
            v-model="editForm.tagsRaw"
            :placeholder="t('voiceNote.tagsPlaceholder')"
            data-testid="edit-tags"
          />
          <p class="text-12 text-fg-placeholder">{{ t('voiceNote.tagsHint') }}</p>
        </div>
      </div>
      <template #footer>
        <Button variant="ghost" :disabled="editing" @click="editOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button :loading="editing" data-testid="edit-save" @click="submitEdit">
          {{ t('common.save') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除确认 -->
    <Dialog
      :open="deleteOpen"
      :title="t('voiceNote.deleteConfirmTitle')"
      :description="t('voiceNote.deleteConfirmBody', { title: note?.title ?? '' })"
      @update:open="(v) => (v ? null : (deleteOpen = false))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deleting" @click="deleteOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleting" data-testid="delete-confirm" @click="submitDelete">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
