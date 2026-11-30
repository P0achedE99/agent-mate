<script setup lang="ts">
/**
 * 录音面板（V1/V2）：开始/停止录音、实时波形与时长、满 120 秒自动切段、
 * 逐段上传 → 创建速记。任一步失败不清空已录内容，可重试上传/重试创建。
 *
 * 底层设备经 deviceFactory 注入（缺省真实麦克风），测试用假设备喂采样。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { onBeforeRouteLeave, useRouter, type RouteLocationNormalized } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Button, Card, Dialog } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import { apiUploadFile } from '@/api/files'
import { apiCreateVoiceNote, type VoiceNoteItem } from '@/api/voiceNotes'
import {
  createMicrophoneDevice,
  MAX_SEGMENTS,
  MicDeviceError,
  VoiceRecorder,
  type AudioDevice,
  type RecordedSegment,
} from '@/lib/audio'
import { formatDurationMs } from './format'

const props = defineProps<{
  /** 设备工厂注入点；缺省真实麦克风（AudioWorklet，ScriptProcessor 兜底） */
  deviceFactory?: () => AudioDevice
}>()

const emit = defineEmits<{ created: [note: VoiceNoteItem] }>()

const { t } = useI18n()

/** 面板阶段：录音前 → 申请设备 → 录音中 → 停止封口 → 上传 → 创建；失败停在 failed 等重试 */
const phase = ref<'idle' | 'starting' | 'recording' | 'sealing' | 'uploading' | 'creating' | 'failed'>(
  'idle',
)
const permissionDenied = ref(false)
const micError = ref<string | null>(null)
const uploadError = ref<string | null>(null)
const createError = ref<string | null>(null)
const emptyRecording = ref(false)

/** 实时波形：保留最近 N 帧电平（0–1），用柱条高度呈现 */
const LEVEL_BARS = 48
const levels = ref<number[]>([])
const durationMs = ref(0)
const segmentCount = ref(0)

/** 待上传的段：上传状态逐段推进，失败的段保留录音等重试 */
interface PendingSegment extends RecordedSegment {
  status: 'pending' | 'uploading' | 'done' | 'failed'
  fileId: string | null
}
const pendingSegments = ref<PendingSegment[]>([])

const discardOpen = ref(false)
const discarding = ref(false)

let recorder: VoiceRecorder | null = null

const recording = computed(() => phase.value === 'recording')
/** 上传/创建任一步进行中都算提交中（按钮禁用与文案用） */
const submitting = computed(() => phase.value === 'uploading' || phase.value === 'creating')
const doneCount = computed(() => pendingSegments.value.filter((s) => s.status === 'done').length)

function errorMessage(e: unknown): string {
  return e instanceof ApiError ? e.message : t('common.error')
}

/** 波形柱高：RMS 通常在 0.05–0.3，放大后夹到 0–1 保证可见 */
function normalizeLevel(level: number): number {
  return Math.min(1, Math.max(0.04, level * 5))
}

async function startRecording() {
  permissionDenied.value = false
  micError.value = null
  emptyRecording.value = false
  // 上一次「确认放弃后放行」可能因导航失败没消耗掉放行标记：新一轮录音必须重新受守卫保护
  leaveConfirmed = false
  phase.value = 'starting'
  const active = new VoiceRecorder({
    device: props.deviceFactory ? props.deviceFactory() : createMicrophoneDevice(),
    onLevel: (level) => {
      levels.value = [...levels.value, normalizeLevel(level)].slice(-LEVEL_BARS)
    },
    onTick: (tick) => {
      durationMs.value = tick.durationMs
      segmentCount.value = tick.segmentCount
    },
    onAutoCut: ({ segmentIndex }) => {
      toast.info(t('voiceNote.record.autoCutToast', { n: segmentIndex }))
    },
    onLimitReached: () => {
      toast.info(t('voiceNote.record.limitToast'))
      // 契约单篇最多 20 段：录满即自动停，进入上传流程
      void stopRecording()
    },
  })
  recorder = active
  try {
    await active.start()
    // 申请设备期间这段录音已被放弃/卸载（recorder 换人或置空）：落地的
    // 结果不再写回状态，否则界面停在「录音中」，停止按钮点了没有任何效果
    if (recorder !== active) return
    phase.value = 'recording'
  } catch (error) {
    if (recorder !== active) return
    phase.value = 'idle'
    if (error instanceof MicDeviceError) {
      if (error.permissionDenied) permissionDenied.value = true
      else micError.value = t(`voiceNote.record.micError.${error.reason}`)
      return
    }
    micError.value = t('voiceNote.record.micError.unknown')
  }
}

async function stopRecording() {
  if (!recorder || phase.value !== 'recording') return
  phase.value = 'sealing'
  let segments: RecordedSegment[]
  try {
    segments = await recorder.stop()
  } catch {
    segments = []
  }
  recorder = null
  if (segments.length === 0) {
    // 一帧都没录到：不给创建入口，回到初始态让用户重录
    emptyRecording.value = true
    resetToIdle()
    return
  }
  pendingSegments.value = segments.map((segment) => ({
    ...segment,
    status: 'pending',
    fileId: null,
  }))
  await uploadAndCreate()
}

/** 从第一个未完成的段续传，全部成功后创建速记 */
async function uploadAndCreate() {
  uploadError.value = null
  createError.value = null
  // 契约单篇最多 20 段：超量在上传前就拦下（可见可恢复），不让用户把录音
  // 全部传完才发现创建被守卫静默跳过、整篇卡在「上传中」
  if (pendingSegments.value.length > MAX_SEGMENTS) {
    uploadError.value = t('voiceNote.record.limitExceeded')
    phase.value = 'failed'
    return
  }
  phase.value = 'uploading'
  const stamp = new Date().toISOString().slice(0, 19).replace(/[-:T]/g, '')
  for (let i = 0; i < pendingSegments.value.length; i += 1) {
    const segment = pendingSegments.value[i]
    if (segment.status === 'done') continue
    segment.status = 'uploading'
    try {
      // Blob 包成 File 才能走 multipart 表单；文件名只作展示，服务端嗅探真实格式
      const file = new File([segment.blob], `recording-${stamp}-${i + 1}.wav`, {
        type: 'audio/wav',
      })
      const meta = await apiUploadFile(file, 'audio')
      segment.fileId = meta.id
      segment.status = 'done'
    } catch (e) {
      segment.status = 'failed'
      uploadError.value = errorMessage(e)
      // 退出发送中状态：录音保留，等待用户点重试
      phase.value = 'failed'
      return
    }
  }
  await submitCreate()
}

async function submitCreate() {
  const segments = pendingSegments.value
  // 契约单篇 1–20 段：兜底守卫，防止异常路径把超量的段提交给服务端
  if (segments.length === 0 || segments.length > MAX_SEGMENTS) return
  if (segments.some((s) => !s.fileId)) return
  phase.value = 'creating'
  try {
    const note = await apiCreateVoiceNote({
      segments: segments.map((s) => ({ fileId: s.fileId as string, durationMs: s.durationMs })),
    })
    // 创建成功先清空已录内容再通知外层跳转：离开守卫按未提交内容拦截，
    // 带着内容 emit 会被自己的守卫挡下，弹「放弃录音」挡住进详情页的自动跳转
    resetRecordedState()
    emit('created', note)
  } catch (e) {
    createError.value = errorMessage(e)
    phase.value = 'failed'
  }
}

/** 清空已录内容与错误并回到初始态（创建成功与放弃录音共用） */
function resetRecordedState(): void {
  pendingSegments.value = []
  uploadError.value = null
  createError.value = null
  emptyRecording.value = false
  resetToIdle()
}

/** 失败重试入口：从第一个失败处继续（已上传的段不重传） */
async function retrySubmit() {
  if (submitting.value) return
  await uploadAndCreate()
}

function resetToIdle() {
  phase.value = 'idle'
  levels.value = []
  durationMs.value = 0
  segmentCount.value = 0
}

/** 放弃录音：确认后清掉已录段，回到初始态 */
async function confirmDiscard() {
  discarding.value = true
  try {
    if (recorder) {
      try {
        await recorder.stop()
      } catch {
        /* 放弃路径：封口失败也照样丢弃 */
      }
      recorder = null
    }
    resetRecordedState()
    discardOpen.value = false
    // 这次放弃是被离开守卫拦下的：放行挂起的导航。放行失败（目标路由被
    // 其他守卫拦截等）时面板已回到初始态，用户可以直接重录而不是停在死按钮上
    if (pendingLeave) {
      const to = pendingLeave
      pendingLeave = null
      leaveConfirmed = true
      void router.push(to)
    }
  } finally {
    discarding.value = false
  }
}

// ---- 离开守卫：录音中/未提交完就导航走会静默丢录音，必须先确认 ----
const router = useRouter()
/** 守卫拦下的目标路由：确认放弃后恢复导航 */
let pendingLeave: RouteLocationNormalized | null = null
/** 确认放弃后的恢复导航放行一次，不再拦 */
let leaveConfirmed = false

/** 录音还没停，或已录内容还没提交成功：离开丢的都是用户讲的话 */
function needsLeaveConfirm(): boolean {
  return (
    phase.value === 'starting' ||
    phase.value === 'recording' ||
    phase.value === 'sealing' ||
    pendingSegments.value.length > 0
  )
}

onBeforeRouteLeave((to) => {
  if (leaveConfirmed) {
    leaveConfirmed = false
    return true
  }
  if (!needsLeaveConfirm()) return true
  pendingLeave = to
  discardOpen.value = true
  return false
})

/** 关闭/刷新标签页走不到路由守卫：用原生确认兜底（无文案可给） */
function onBeforeUnload(event: BeforeUnloadEvent): void {
  if (!needsLeaveConfirm()) return
  event.preventDefault()
  event.returnValue = ''
}

function cancelDiscard(): void {
  discardOpen.value = false
  pendingLeave = null
}

onMounted(() => window.addEventListener('beforeunload', onBeforeUnload))

// 卸载时兜底释放麦克风，避免页面切换后设备仍被占用
onBeforeUnmount(() => {
  window.removeEventListener('beforeunload', onBeforeUnload)
  if (recorder) {
    void recorder.stop().catch(() => undefined)
    recorder = null
  }
})

const durationText = computed(() => formatDurationMs(durationMs.value))
const progressText = computed(() =>
  t('voiceNote.record.uploadProgress', { done: doneCount.value, total: pendingSegments.value.length }),
)
</script>

<template>
  <Card class="p-4" data-testid="recorder-panel">
    <!-- 权限被拒：说明 + 重试入口（优先于引导态展示） -->
    <div v-if="permissionDenied" class="space-y-3" data-testid="record-permission-denied">
      <Alert variant="warning" :title="t('voiceNote.record.permissionTitle')">
        <p class="text-13 leading-6 text-fg-secondary">
          {{ t('voiceNote.record.permissionBody') }}
        </p>
      </Alert>
      <Button variant="secondary" size="sm" data-testid="record-permission-retry" @click="startRecording">
        <Icon name="refresh" :size="14" />
        {{ t('voiceNote.record.permissionRetry') }}
      </Button>
    </div>

    <!-- 其它麦克风错误（无设备/被占用等）：说明 + 重试 -->
    <div v-else-if="micError" class="space-y-3" data-testid="record-mic-error">
      <Alert variant="danger" :title="micError" />
      <Button variant="secondary" size="sm" data-testid="record-mic-retry" @click="startRecording">
        <Icon name="refresh" :size="14" />
        {{ t('common.retry') }}
      </Button>
    </div>

    <!-- 录音前的引导态 -->
    <div v-else-if="phase === 'idle'" class="flex flex-col items-center gap-3 py-2 text-center">
      <Button
        variant="primary"
        size="lg"
        data-testid="record-start"
        @click="startRecording"
      >
        <Icon name="mic" :size="18" />
        {{ t('voiceNote.record.start') }}
      </Button>
      <p class="max-w-xl text-13 leading-6 text-fg-secondary">{{ t('voiceNote.record.hint') }}</p>
      <Alert
        v-if="emptyRecording"
        variant="warning"
        :title="t('voiceNote.record.emptyRecording')"
        data-testid="record-empty"
      />
    </div>

    <!-- 申请设备中 -->
    <div v-else-if="phase === 'starting'" class="flex flex-col items-center gap-3 py-4">
      <p class="text-14 text-fg-secondary" data-testid="record-starting">
        {{ t('voiceNote.record.starting') }}
      </p>
    </div>

    <!-- 录音中：波形 + 时长 + 停止 -->
    <div v-else-if="recording || phase === 'sealing'" class="space-y-3">
      <div class="flex items-center gap-4">
        <Button
          variant="danger"
          data-testid="record-stop"
          :disabled="phase === 'sealing'"
          @click="stopRecording"
        >
          <Icon name="stop" :size="16" />
          {{ t('voiceNote.record.stop') }}
        </Button>
        <span class="font-mono text-20 font-semibold text-fg" data-testid="record-duration">
          {{ durationText }}
        </span>
        <span
          v-if="segmentCount > 0"
          class="text-13 text-fg-secondary"
          data-testid="record-segment-hint"
        >
          {{ t('voiceNote.record.segmentHint', { count: segmentCount }) }}
        </span>
        <Button
          variant="ghost"
          size="sm"
          class="ml-auto"
          :disabled="phase === 'sealing'"
          data-testid="record-discard"
          @click="discardOpen = true"
        >
          {{ t('voiceNote.record.discard') }}
        </Button>
      </div>
      <!-- 实时波形：柱条高度 = 帧电平，纯 div 实现，无需 canvas -->
      <div
        class="flex h-16 items-end gap-0.5 overflow-hidden rounded-control bg-panel-secondary px-2 py-1"
        data-testid="record-wave"
        :aria-label="t('voiceNote.record.waveLabel')"
      >
        <span
          v-for="(level, index) in levels"
          :key="index"
          class="flex-1 rounded-sm bg-primary/70"
          :style="{ height: `${Math.round(level * 100)}%` }"
        />
      </div>
      <p class="text-12 text-fg-placeholder">{{ t('voiceNote.record.recordingHint') }}</p>
    </div>

    <!-- 上传 / 创建中 / 失败重试：已录内容全程保留 -->
    <div v-else class="space-y-3" data-testid="record-submitting">
      <div class="flex items-center justify-between gap-3">
        <p class="text-14 font-medium text-fg">
          {{
            phase === 'uploading'
              ? progressText
              : phase === 'creating'
                ? t('voiceNote.record.creating')
                : t('voiceNote.record.segmentsReady', { count: pendingSegments.length })
          }}
        </p>
        <Button
          variant="ghost"
          size="sm"
          :disabled="submitting"
          data-testid="record-discard-done"
          @click="discardOpen = true"
        >
          {{ t('voiceNote.record.discard') }}
        </Button>
      </div>
      <ul class="space-y-1">
        <li
          v-for="(segment, index) in pendingSegments"
          :key="index"
          class="flex items-center gap-2 rounded-control bg-panel-secondary px-3 py-1.5 text-13"
          :data-testid="`record-segment-${index}`"
        >
          <Icon
            :name="segment.status === 'done' ? 'checkCircle' : segment.status === 'failed' ? 'alertCircle' : 'refresh'"
            :size="14"
            :class="segment.status === 'failed' ? 'text-danger' : 'text-fg-secondary'"
          />
          <span class="text-fg-secondary">
            {{ t('voiceNote.record.segmentItem', { index: index + 1, duration: formatDurationMs(segment.durationMs) }) }}
          </span>
          <span
            v-if="segment.status === 'done'"
            class="text-fg-placeholder"
          >
            {{ t('voiceNote.record.segmentDone') }}
          </span>
          <span v-else-if="segment.status === 'failed'" class="text-danger">
            {{ t('voiceNote.record.segmentFailed') }}
          </span>
          <span v-else class="text-fg-placeholder">
            {{ segment.status === 'uploading' ? t('voiceNote.record.segmentUploading') : t('voiceNote.record.segmentWaiting') }}
          </span>
        </li>
      </ul>
      <Alert v-if="uploadError" variant="danger" :title="t('voiceNote.record.uploadFailedTitle')">
        <p class="text-13 text-fg-secondary">{{ uploadError }}</p>
      </Alert>
      <Alert v-if="createError" variant="danger" :title="t('voiceNote.record.createFailedTitle')">
        <p class="text-13 text-fg-secondary">{{ createError }}</p>
      </Alert>
      <Button
        v-if="!submitting"
        data-testid="record-retry"
        @click="retrySubmit"
      >
        <Icon name="refresh" :size="16" />
        {{ t('voiceNote.record.uploadRetry') }}
      </Button>
      <p v-else class="text-13 text-fg-secondary" data-testid="record-submitting-hint">
        {{ t('voiceNote.record.submittingHint') }}
      </p>
    </div>
  </Card>

  <Dialog
    :open="discardOpen"
    :title="t('voiceNote.record.discardTitle')"
    :description="t('voiceNote.record.discardBody', { count: pendingSegments.length })"
    @update:open="(v) => (v ? null : cancelDiscard())"
  >
    <template #footer>
      <Button variant="ghost" :disabled="discarding" @click="cancelDiscard">
        {{ t('common.cancel') }}
      </Button>
      <Button
        variant="danger"
        :loading="discarding"
        data-testid="record-discard-confirm"
        @click="confirmDiscard"
      >
        {{ t('voiceNote.record.discard') }}
      </Button>
    </template>
  </Dialog>
</template>
