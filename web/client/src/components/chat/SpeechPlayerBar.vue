<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'

/**
 * 朗读状态条（G3/G4）：挂在助手消息下方，显示「正在朗读 第 N 句」与
 * 暂停/继续、停止控制；失败时给出重试入口。
 * 音量/暂停/播放图标在这里内联（描边风格与 Icon.ts 一致）：
 * Icon.ts 不在本次改动范围内，朗读相关的三个图标就地内联。
 */
const props = defineProps<{
  status: 'speaking' | 'paused' | 'error'
  /** 正在朗读第几句（1 起）；错误态可能为 0 */
  segmentIndex: number
  /** 失败原因（已翻译可直接展示）；空串时用通用失败文案 */
  errorMessage?: string
  /** 失败是否可重试（手动朗读可重试，流式跟随不展示重试按钮） */
  retryable?: boolean
}>()

const emit = defineEmits<{ pause: []; resume: []; stop: []; retry: [] }>()

const { t } = useI18n()

const statusText = computed(() => {
  if (props.status === 'error') return props.errorMessage || t('chat.speech.speakFailed')
  if (props.status === 'paused') return t('chat.speech.speakPaused')
  return t('chat.speech.speakingSegment', { n: props.segmentIndex })
})
</script>

<template>
  <div
    class="flex items-center gap-2 rounded-card border border-primary/30 bg-primary-soft/60 px-3 py-1.5 text-12 text-fg-secondary"
    data-testid="speech-bar"
    :data-status="status"
  >
    <!-- 音量图标（内联，描边风格与 Icon.ts 一致） -->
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
      :class="status === 'error' ? 'text-danger' : 'text-primary'"
    >
      <path d="M11 5 6 9H3v6h3l5 4V5z" />
      <path v-if="status !== 'error'" d="M15.5 8.5a5 5 0 0 1 0 7" />
      <path v-if="status === 'speaking'" d="M18.2 6a8.5 8.5 0 0 1 0 12" />
      <path v-if="status === 'error'" d="m16 9 6 6M22 9l-6 6" />
    </svg>

    <span class="min-w-0 flex-1 truncate" data-testid="speech-status-text">{{ statusText }}</span>

    <!-- 暂停 / 继续 -->
    <button
      v-if="status !== 'error'"
      type="button"
      class="inline-flex size-6 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
      :aria-label="status === 'paused' ? t('chat.speech.resumeSpeaking') : t('chat.speech.pauseSpeaking')"
      :title="status === 'paused' ? t('chat.speech.resumeSpeaking') : t('chat.speech.pauseSpeaking')"
      data-testid="speech-pause-toggle"
      @click="status === 'paused' ? emit('resume') : emit('pause')"
    >
      <!-- 暂停（两竖线）/ 播放（三角）内联图标 -->
      <svg
        v-if="status !== 'paused'"
        viewBox="0 0 24 24"
        width="13"
        height="13"
        fill="none"
        stroke="currentColor"
        stroke-width="2"
        stroke-linecap="round"
        stroke-linejoin="round"
        aria-hidden="true"
      >
        <path d="M9 5v14M15 5v14" />
      </svg>
      <svg
        v-else
        viewBox="0 0 24 24"
        width="13"
        height="13"
        fill="none"
        stroke="currentColor"
        stroke-width="2"
        stroke-linecap="round"
        stroke-linejoin="round"
        aria-hidden="true"
      >
        <path d="m8 5 11 7-11 7V5z" />
      </svg>
    </button>

    <!-- 失败重试 -->
    <button
      v-if="status === 'error' && retryable"
      type="button"
      class="inline-flex size-6 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
      :aria-label="t('chat.speech.speakRetry')"
      :title="t('chat.speech.speakRetry')"
      data-testid="speech-retry"
      @click="emit('retry')"
    >
      <Icon name="refresh" :size="13" />
    </button>

    <!-- 停止 -->
    <button
      type="button"
      class="inline-flex size-6 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
      :aria-label="t('chat.speech.stopSpeaking')"
      :title="t('chat.speech.stopSpeaking')"
      data-testid="speech-stop"
      @click="emit('stop')"
    >
      <Icon name="x" :size="13" />
    </button>
  </div>
</template>
