<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Icon } from '@/components/icons/Icon'
import { Spinner } from '@/components/ui'
import { ApiError } from '@/api/client'
import { MicDeviceError } from '@/lib/audio'
import { createWebAudioEngine } from '@/lib/audio/speech'
import {
  CallSession,
  type CallHint,
  type CallSessionDeps,
  type CallSnapshot,
} from '@/lib/audio/call-session'
import { configureSpeechPlayback, useSpeechPlaybackState } from '@/lib/audio/speech-playback'
import { getMicSensitivity, setMicSensitivity, type MicSensitivity } from '@/lib/audio/call-prefs'

/**
 * 语音通话全屏弹层（G5 / W7）：轮替式「聆听 → 思考 → 播报」的界面壳。
 *
 * 状态与断句全部在 CallSession（纯逻辑）里，这里只负责：
 * - 把会话快照渲染成状态文案、波形、字幕与计时；
 * - 打断入口：点击屏幕、空格 / 回车（焦点不在控件上时）；Esc 结束通话——
 *   本弹层带 role="dialog"，全局快捷键按「有弹层打开」让行，Esc 只关通话；
 * - 焦点管理（P2-9）：打开即聚焦弹层根元素（不是结束按钮——否则按提示用
 *   空格 / 回车打断会「按下」聚焦中的结束按钮直接把通话结束掉），Tab 在弹层
 *   内圈定，关闭时由对话视图把焦点还给入口按钮；
 * - 听筒 / 扬声器切换：播放走 Web Audio（SpeechPlayer），真正生效的切换是
 *   AudioContext.setSinkId；不可用时隐藏入口（并用说明文案替代）。设备清单
 *   等麦克风授权完成后再枚举（首次授权前 label 为空），并监听 devicechange；
 * - 结束 / 失败 / 轻提示的 toast（挂在应用根上，弹层关闭后依然可见）；
 * - 麦克风灵敏度切换：断句阈值由档位决定（不做自适应），通话中切档即时生效
 *   并写回 localStorage，下一次通话沿用。
 */
const props = defineProps<{
  /** 会话依赖（设备、识别、发送、停止生成、播放控制），由对话视图注入 */
  deps: CallSessionDeps
}>()

const emit = defineEmits<{ close: [] }>()

const { t } = useI18n()

/** 麦克风设备错误的展示文案（复用语音输入的四个原因键） */
function micText(error: unknown): string {
  if (error instanceof MicDeviceError) {
    const keys: Record<string, string> = {
      denied: 'chat.speech.micDenied',
      notFound: 'chat.speech.micNotFound',
      busy: 'chat.speech.micBusy',
      unsupported: 'chat.speech.micUnsupported',
    }
    if (keys[error.reason]) return t(keys[error.reason])
  }
  return t('chat.call.endedByMic')
}

const snap = ref<CallSnapshot | null>(null)
const levels = ref<number[]>([])
const LEVEL_BARS = 40

const rootRef = ref<HTMLElement | null>(null)

const session = new CallSession(props.deps, {
  onChange: (next) => {
    snap.value = next
    if (next.state === 'listening' && !next.muted) {
      levels.value = [...levels.value.slice(-(LEVEL_BARS - 1)), next.level]
    } else if (levels.value.length > 0) {
      levels.value = []
    }
  },
  onEnded: (reason) => {
    // toast 挂在应用根上，弹层关闭后依然可见
    if (reason === 'failures') {
      toast.error(t('chat.call.endedByFailures'))
    } else if (reason === 'mic') {
      toast.error(micText(session.snapshot().micError))
    } else if (reason === 'user') {
      toast.info(t('chat.call.endedByUser'))
    }
    emit('close')
  },
  onHint: (hint) => toast.info(t(hintText(hint))),
})

/** 轻提示的文案键（状态机不感知文案） */
function hintText(hint: CallHint): string {
  // 已是最低档时「请调低灵敏度」不成立：换成换环境 / 靠近麦克风的指引。
  // 读弹层当前的档位而非会话内部值，切换档位后弹出的提示按新档位措辞
  if (sensitivity.value === 'low') {
    if (hint === 'noisyEnvironment') return 'chat.call.hintNoisyEnvironmentLow'
    if (hint === 'capSubmitted') return 'chat.call.hintCapSubmittedLow'
    if (hint === 'consecutiveEmpty') return 'chat.call.hintConsecutiveEmptyLow'
  }
  const keys: Record<CallHint, string> = {
    emptyTranscript: 'chat.call.hintEmptyTranscript',
    noisyEnvironment: 'chat.call.hintNoisyEnvironment',
    consecutiveEmpty: 'chat.call.hintConsecutiveEmpty',
    capSubmitted: 'chat.call.hintCapSubmitted',
    quietVoice: 'chat.call.hintQuietVoice',
  }
  return keys[hint]
}

// ---- 麦克风灵敏度 ----

/** 当前档位：进通话读本地偏好；切换即时生效并写回偏好 */
const sensitivity = ref<MicSensitivity>(getMicSensitivity())

function onSensitivityChange(event: Event) {
  // 读事件目标的值而不是 v-model 的 ref：指令监听与 @change 的执行次序是实现
  // 细节，依赖它会在某些版本里拿到旧档位。会话只改判定参数（不重开麦克风，
  // 对后续帧立即生效）；偏好跨通话保留
  const value = (event.target as HTMLSelectElement).value as MicSensitivity
  session.setSensitivity(value)
  setMicSensitivity(value)
}

// ---- 全局朗读状态 → 会话桥接：播完回聆听、朗读失败给提示 ----

const playback = useSpeechPlaybackState()

// 三个 effect 同时依赖朗读状态与通话快照：无论哪边后变化，条件成立即通知
// 状态机（覆盖「生成先收尾、朗读后播完」与「先播完、生成后收尾」两种次序）
watchEffect(() => {
  if (
    snap.value?.state === 'speaking' &&
    playback.status === 'idle' &&
    playback.messageId === null &&
    playback.kind === null
  ) {
    session.notifyPlaybackFinished()
  }
})
watchEffect(() => {
  if (snap.value?.state === 'speaking' && playback.status === 'error') {
    session.notifyPlaybackError(playback.error)
  }
})

// ---- 生命周期 ----

function onPageHide() {
  // 关标签页 / 刷新 / 进休眠快照：按用户结束收尾，释放麦克风与在途请求
  void session.end('user')
}

function onDeviceChange() {
  void loadOutputs()
}

onMounted(() => {
  void session.start()
  window.addEventListener('keydown', onKeydown)
  window.addEventListener('pagehide', onPageHide)
  navigator.mediaDevices?.addEventListener?.('devicechange', onDeviceChange)
  // 全屏弹层接管键盘：打开即把焦点落进弹层根元素。不能聚焦结束按钮——
  // 提示文案让用户按空格 / 回车打断，焦点在按钮上时这两个键会把它按下，
  // 直接把通话结束掉（P3）
  rootRef.value?.focus()
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
  window.removeEventListener('pagehide', onPageHide)
  navigator.mediaDevices?.removeEventListener?.('devicechange', onDeviceChange)
  if (timer !== null) clearInterval(timer)
  // 还原朗读的引擎注入（强制跟随的开关在会话 end 里还原）
  configureSpeechPlayback({ engineFactory: undefined })
  // 兜底结束：正常路径 end 已由 onEnded / Esc 调过，重复调用是空操作
  void session.end('user')
})

/** Esc 只结束通话（弹层带 role="dialog"，全局的「Esc 停止生成」已让行） */
function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape' && !event.defaultPrevented) {
    event.preventDefault()
    void session.end('user')
    return
  }
  if (event.key === 'Tab') {
    trapTabFocus(event)
    return
  }
  // 键盘打断：空格 / 回车等同「点击屏幕」，焦点落在控件上时交给控件本身
  if ((event.key === ' ' || event.key === 'Enter') && !event.repeat && busy.value) {
    const target = event.target as HTMLElement | null
    if (target?.closest('button, select, input, textarea, a[href]')) return
    event.preventDefault()
    session.interrupt()
  }
}

/** Tab 焦点圈定：全屏弹层的焦点只能在弹层内的可聚焦元素间循环（P2-9） */
function trapTabFocus(event: KeyboardEvent) {
  const root = rootRef.value
  if (!root) return
  const focusables = Array.from(
    root.querySelectorAll<HTMLElement>(
      'button:not([disabled]), select:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])',
    ),
  )
  if (focusables.length === 0) {
    event.preventDefault()
    root.focus()
    return
  }
  const first = focusables[0]!
  const last = focusables[focusables.length - 1]!
  const active = document.activeElement
  if (!active || !(root.contains(active) && active !== root)) {
    event.preventDefault()
    ;(event.shiftKey ? last : first).focus()
    return
  }
  if (event.shiftKey && active === first) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && active === last) {
    event.preventDefault()
    first.focus()
  }
}

// ---- 计时 ----

const startedAt = Date.now()
const elapsedMs = ref(0)
let timer: ReturnType<typeof setInterval> | null = null

onMounted(() => {
  timer = setInterval(() => {
    elapsedMs.value = Date.now() - startedAt
  }, 500)
})

function clockText(ms: number): string {
  const total = Math.floor(ms / 1000)
  const minutes = Math.floor(total / 60)
  const seconds = total % 60
  return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`
}

// ---- 界面状态 ----

const busy = computed(() => snap.value?.state === 'thinking' || snap.value?.state === 'speaking')
const listening = computed(() => snap.value !== null && snap.value.state === 'listening')
const liveWave = computed(() => listening.value === true && snap.value?.muted === false)

const statusText = computed(() => {
  const s = snap.value
  if (!s) return ''
  switch (s.state) {
    case 'requesting':
      return t('chat.call.requesting')
    case 'listening':
      return s.muted ? t('chat.call.muted') : t('chat.call.listening')
    case 'transcribing':
      return t('chat.call.transcribing')
    case 'thinking':
      return t('chat.call.thinking')
    case 'speaking':
      return t('chat.call.speaking')
    default:
      return ''
  }
})

const failureText = computed(() => {
  const failure = snap.value?.failure
  if (!failure) return ''
  if (failure.error instanceof ApiError && failure.error.message) return failure.error.message
  const kind = failure.kind
  return t(`chat.call.failed${kind.charAt(0).toUpperCase()}${kind.slice(1)}`)
})

function barHeight(level: number): string {
  // RMS 电平映射成条高：正常说话约 0.05–0.3，×300 让波形有明显起伏
  return `${Math.max(8, Math.min(100, Math.round(level * 300)))}%`
}

function onSurfaceClick() {
  // 思考 / 播报中点击任意处打断；其余状态由会话自行忽略
  session.interrupt()
}

function toggleMute() {
  void session.setMuted(!(snap.value?.muted === true))
}

function endCall() {
  void session.end('user')
}

function retryLast() {
  void session.retryLastFailure()
}

// ---- 听筒 / 扬声器切换 ----

/** AudioContext.setSinkId 的最小类型（TS DOM 库尚未收录） */
interface SinkIdContext {
  setSinkId?: (sinkId: string) => Promise<void>
}

function supportsOutputSelection(): boolean {
  if (typeof navigator.mediaDevices?.enumerateDevices !== 'function') return false
  const proto =
    typeof AudioContext !== 'undefined'
      ? (AudioContext.prototype as unknown as SinkIdContext)
      : null
  return typeof proto?.setSinkId === 'function'
}

const sinkSupported = ref(supportsOutputSelection())
const outputs = ref<MediaDeviceInfo[]>([])
const sinkId = ref('')
let liveContext: AudioContext | null = null

async function applySinkId(context: AudioContext, id: string): Promise<void> {
  const sinkable = context as AudioContext & SinkIdContext
  if (typeof sinkable.setSinkId !== 'function') return
  try {
    await sinkable.setSinkId(id)
  } catch {
    toast.error(t('chat.call.outputSwitchFailed'))
  }
}

// 装配期就接管朗读的引擎创建：朗读会话的 AudioContext 由这里创建并记下引用，
// 换输出设备时对活跃上下文现场切换；之后新建的上下文（下一轮朗读）在创建时
// 套用当前选择。卸载时还原（engineFactory 置回缺省）
if (sinkSupported.value) {
  configureSpeechPlayback({
    engineFactory: () =>
      createWebAudioEngine(() => {
        const context = new AudioContext()
        liveContext = context
        if (sinkId.value) void applySinkId(context, sinkId.value)
        return context
      }),
  })
}

async function loadOutputs() {
  if (!sinkSupported.value) return
  try {
    const devices = await navigator.mediaDevices.enumerateDevices()
    outputs.value = devices.filter((device) => device.kind === 'audiooutput')
  } catch {
    outputs.value = []
    return
  }
  // 所选设备已被拔掉：选择复位为系统默认（残留的 sinkId 会让 setSinkId 一直
  // 对不存在的设备失败），活跃上下文也立即切回默认输出
  if (sinkId.value && !outputs.value.some((device) => device.deviceId === sinkId.value)) {
    sinkId.value = ''
    if (liveContext && liveContext.state !== 'closed') void applySinkId(liveContext, '')
  }
}

// 首次授权前 enumerateDevices 拿不到设备名（label 为空）：等麦克风就绪后再枚举
watch(
  () => snap.value?.state,
  (state) => {
    if (state === 'listening' && outputs.value.length === 0) void loadOutputs()
  },
)

async function onPickOutput() {
  // 上一轮朗读结束后上下文已 close：残留引用不再 setSinkId（closed 上下文上
  // 调用必然抛错、误报「切换输出设备失败」），下一轮朗读的引擎创建时会套用
  // 当前选择
  if (liveContext && liveContext.state !== 'closed') {
    await applySinkId(liveContext, sinkId.value)
  }
}
</script>

<template>
  <Teleport to="body">
    <div
      ref="rootRef"
      class="fixed inset-0 z-[80] flex flex-col bg-app text-fg outline-none"
      role="dialog"
      aria-modal="true"
      tabindex="-1"
      :aria-label="t('chat.call.title')"
      data-testid="voice-call-overlay"
      @click="onSurfaceClick"
    >
      <!-- 顶栏：计时 + 输出设备 + 静音 + 结束（不参与打断点击） -->
      <header class="flex shrink-0 items-center gap-2 border-b border-line px-4 py-3" @click.stop>
        <h2 class="min-w-0 text-14 font-medium text-fg">{{ t('chat.call.title') }}</h2>
        <span
          class="font-mono text-13 tabular-nums text-fg-secondary"
          data-testid="voice-call-timer"
        >
          {{ clockText(elapsedMs) }}
        </span>
        <div class="ml-auto flex items-center gap-2">
          <label v-if="sinkSupported" class="flex items-center gap-1.5 text-12 text-fg-secondary">
            <span class="hidden sm:inline">{{ t('chat.call.output') }}</span>
            <select
              v-model="sinkId"
              class="h-8 max-w-36 rounded-control border border-line bg-panel px-1.5 text-12 text-fg outline-none focus-visible:ring-2 focus-visible:ring-primary/40"
              data-testid="voice-call-output"
              :aria-label="t('chat.call.output')"
              @change="onPickOutput"
            >
              <option value="">{{ t('chat.call.outputDefault') }}</option>
              <option v-for="device in outputs" :key="device.deviceId" :value="device.deviceId">
                {{ device.label || t('chat.call.outputUnnamed') }}
              </option>
            </select>
          </label>
          <span v-else class="hidden text-11 text-fg-placeholder md:inline">
            {{ t('chat.call.outputUnavailable') }}
          </span>
          <button
            v-if="listening"
            type="button"
            class="inline-flex h-8 items-center gap-1.5 rounded-control border border-line bg-panel px-2.5 text-12 text-fg outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
            :aria-pressed="snap?.muted === true"
            :aria-label="snap?.muted ? t('chat.call.unmute') : t('chat.call.mute')"
            data-testid="voice-call-mute"
            @click="toggleMute"
          >
            <Icon name="mic" :size="13" />
            {{ snap?.muted ? t('chat.call.unmute') : t('chat.call.mute') }}
          </button>
          <button
            type="button"
            class="inline-flex h-8 items-center gap-1.5 rounded-control border border-danger/40 bg-panel px-2.5 text-12 text-danger outline-none transition-colors duration-150 hover:bg-danger/10 focus-visible:ring-2 focus-visible:ring-primary/40"
            :aria-label="t('chat.call.end')"
            data-testid="voice-call-end"
            @click="endCall"
          >
            <Icon name="stop" :size="13" />
            {{ t('chat.call.end') }}
          </button>
          <!-- 灵敏度放在结束按钮之后：Tab 圈定的第一个可聚焦控件保持为静音按钮
               （打开弹层即聚焦根元素后的第一站不变），切档对后续帧立即生效 -->
          <label class="flex items-center gap-1.5 text-12 text-fg-secondary">
            <span class="hidden md:inline">{{ t('chat.call.sensitivity') }}</span>
            <select
              v-model="sensitivity"
              class="h-8 w-16 rounded-control border border-line bg-panel px-1.5 text-12 text-fg outline-none focus-visible:ring-2 focus-visible:ring-primary/40"
              data-testid="voice-call-sensitivity"
              :aria-label="t('chat.call.sensitivity')"
              @change="onSensitivityChange"
            >
              <option value="high">{{ t('chat.call.sensitivityHigh') }}</option>
              <option value="medium">{{ t('chat.call.sensitivityMedium') }}</option>
              <option value="low">{{ t('chat.call.sensitivityLow') }}</option>
            </select>
          </label>
        </div>
      </header>

      <!-- 中部：状态大按钮 + 波形 + 字幕（点击任意处 = 打断） -->
      <main class="flex min-h-0 flex-1 flex-col items-center justify-center gap-6 px-6 py-8">
        <div class="relative flex size-32 items-center justify-center" aria-hidden="true">
          <span
            v-if="liveWave"
            class="absolute inline-flex size-24 animate-ping rounded-full bg-primary/25"
          />
          <span
            v-else-if="busy"
            class="absolute inline-flex size-24 animate-ping rounded-full bg-primary/15"
          />
          <span
            class="relative inline-flex size-24 items-center justify-center rounded-full border border-line bg-panel text-fg-secondary"
            :class="liveWave ? 'border-primary/50 bg-primary/10 text-primary' : ''"
          >
            <Spinner
              v-if="!snap || snap.state === 'requesting' || snap.state === 'transcribing'"
              :size="28"
            />
            <Icon v-else-if="snap.state === 'listening'" name="mic" :size="34" />
            <Icon v-else name="sparkles" :size="34" />
          </span>
        </div>

        <p
          class="text-17 font-medium"
          :class="liveWave ? 'text-primary' : 'text-fg'"
          data-testid="voice-call-status"
          aria-live="polite"
        >
          {{ statusText }}
        </p>

        <!-- 聆听中的实时波形与本句时长 -->
        <div v-if="liveWave" class="flex flex-col items-center gap-2">
          <div
            class="flex h-14 items-center justify-center gap-1"
            data-testid="voice-call-wave"
            aria-hidden="true"
          >
            <div
              v-for="(level, index) in levels"
              :key="index"
              class="w-1.5 rounded-full bg-primary/70"
              :style="{ height: barHeight(level) }"
            />
          </div>
          <span class="font-mono text-12 tabular-nums text-fg-placeholder">
            {{ t('chat.call.turnSeconds', { seconds: ((snap?.speechMs ?? 0) / 1000).toFixed(1) }) }}
          </span>
        </div>

        <!-- 本轮字幕：用户句与助手句（live region：读屏跟随通话内容） -->
        <div
          v-if="snap?.userText || snap?.assistantText"
          class="flex w-full max-w-xl flex-col gap-2 text-left"
          aria-live="polite"
          data-testid="voice-call-captions"
        >
          <p v-if="snap.userText" class="text-14 leading-5 text-fg-secondary">
            <span class="mr-2 text-12 text-fg-placeholder">{{ t('chat.call.you') }}</span>
            <span data-testid="voice-call-caption-user">{{ snap.userText }}</span>
          </p>
          <p v-if="snap.assistantText" class="text-14 leading-5 text-fg">
            <span class="mr-2 text-12 text-fg-placeholder">{{ t('chat.call.assistant') }}</span>
            <span data-testid="voice-call-caption-assistant">{{ snap.assistantText }}</span>
          </p>
        </div>

        <!-- 失败提示 + 重试上一句 -->
        <div v-if="failureText" class="flex items-center gap-2 text-13" @click.stop>
          <Icon name="alertCircle" :size="15" class="shrink-0 text-danger" />
          <span class="text-danger" data-testid="voice-call-failure">{{ failureText }}</span>
          <button
            v-if="listening && snap?.muted !== true"
            type="button"
            class="inline-flex h-7 items-center gap-1 rounded-control border border-line bg-panel px-2 text-12 text-fg outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
            data-testid="voice-call-retry"
            @click="retryLast"
          >
            <Icon name="refresh" :size="12" />
            {{ t('chat.call.retryLast') }}
          </button>
        </div>

        <!-- 提示行：打断 / 耳机 / 静音 -->
        <p v-if="busy" class="text-13 text-fg-placeholder">
          {{ t('chat.call.interruptHint') }}
        </p>
        <p
          v-else-if="liveWave"
          class="text-12 text-fg-placeholder"
          data-testid="voice-call-headphone-hint"
        >
          {{ t('chat.call.headphoneHint') }}
        </p>
        <p v-else-if="listening" class="text-12 text-fg-placeholder">
          {{ t('chat.call.mutedHint') }}
        </p>
      </main>
    </div>
  </Teleport>
</template>
