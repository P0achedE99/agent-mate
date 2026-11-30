<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Button, Card, Label, Skeleton, Switch, Textarea } from '@/components/ui'
import { ApiError } from '@/api/client'
import { apiGetPreferences, apiUpdatePreferences, type ReplyTone } from '@/api/auth'
import { usePreferencesStore } from '@/stores/preferences'

/**
 * 对话偏好：用户级对话行为设置，当前有「回复语气」与「调试模式」两组；
 * 页面按分组卡片组织，后续偏好继续往下加卡片。偏好接口是整体提交，
 * 两张卡片各自的保存都会回传全部键，互相不会重置对方的取值。
 */
const { t } = useI18n()

const preferencesStore = usePreferencesStore()

/** 契约 ReplyTone 的取值与文案键一一对应（静态键，便于文案守护） */
const TONE_OPTIONS: { value: ReplyTone; labelKey: string; descKey: string }[] = [
  { value: 'auto', labelKey: 'settings.chat.toneAuto', descKey: 'settings.chat.toneAutoDesc' },
  { value: 'warm', labelKey: 'settings.chat.toneWarm', descKey: 'settings.chat.toneWarmDesc' },
  {
    value: 'professional',
    labelKey: 'settings.chat.toneProfessional',
    descKey: 'settings.chat.toneProfessionalDesc',
  },
  {
    value: 'concise',
    labelKey: 'settings.chat.toneConcise',
    descKey: 'settings.chat.toneConciseDesc',
  },
  {
    value: 'playful',
    labelKey: 'settings.chat.tonePlayful',
    descKey: 'settings.chat.tonePlayfulDesc',
  },
  { value: 'gentle', labelKey: 'settings.chat.toneGentle', descKey: 'settings.chat.toneGentleDesc' },
  { value: 'custom', labelKey: 'settings.chat.toneCustom', descKey: 'settings.chat.toneCustomDesc' },
]

const form = reactive({ tone: 'auto' as ReplyTone, toneCustom: '', debugMode: false })
const loading = ref(false)
const loadError = ref<string | null>(null)
const saving = ref(false)
const saveError = ref<string | null>(null)
const toneCustomError = ref<string | null>(null)
const debugSaving = ref(false)
const debugSaveError = ref<string | null>(null)

onMounted(loadPreferences)

async function loadPreferences() {
  loading.value = true
  loadError.value = null
  try {
    const prefs = await apiGetPreferences()
    form.tone = prefs.tone
    form.toneCustom = prefs.toneCustom
    form.debugMode = prefs.debugMode
    // 与对话页共用同一份响应式来源，这里读到最新值即同步
    preferencesStore.setDebugMode(prefs.debugMode)
  } catch (e) {
    loadError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

function optionClass(active: boolean) {
  return [
    'flex w-full flex-col items-start gap-1 rounded-card border p-3 text-left outline-none transition-colors duration-150 ease-standard focus-visible:ring-2 focus-visible:ring-primary/40',
    active
      ? 'border-primary bg-primary-soft'
      : 'border-line bg-panel hover:bg-panel-secondary',
  ]
}

/** 整体提交偏好并回填：契约缺省的键会被服务端重置，两张卡片的保存都走这里回传全部键 */
async function putPreferences(payload: {
  tone: ReplyTone
  toneCustom: string
  debugMode: boolean
}) {
  // 用服务端返回的归一结果回填（非 custom 语气 tone_custom 会被清成空串）
  const saved = await apiUpdatePreferences(payload)
  form.tone = saved.tone
  form.toneCustom = saved.toneCustom
  form.debugMode = saved.debugMode
  // 与对话页共用同一份响应式来源，保存成功即同步
  preferencesStore.setDebugMode(saved.debugMode)
  toast.success(t('settings.chat.saved'))
}

async function saveTone() {
  saveError.value = null
  const trimmed = form.toneCustom.trim()
  if (form.tone === 'custom' && !trimmed) {
    toneCustomError.value = t('settings.chat.toneCustomRequired')
    return
  }
  toneCustomError.value = null
  saving.value = true
  try {
    await putPreferences({ tone: form.tone, toneCustom: trimmed, debugMode: form.debugMode })
  } catch (e) {
    // 失败就地展示，保留用户选择可直接重试
    saveError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    saving.value = false
  }
}

/** 调试模式开关的保存：语气与自定义描述按当前表单取值原样回传，互不重置 */
async function saveDebugMode() {
  debugSaveError.value = null
  debugSaving.value = true
  try {
    await putPreferences({
      tone: form.tone,
      toneCustom: form.toneCustom.trim(),
      debugMode: form.debugMode,
    })
  } catch (e) {
    debugSaveError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    debugSaving.value = false
  }
}
</script>

<template>
  <div class="space-y-5">
    <div>
      <h2 class="text-17 font-semibold text-fg">{{ t('settings.chat.title') }}</h2>
      <p class="mt-1 text-13 text-fg-secondary">{{ t('settings.chat.subtitle') }}</p>
    </div>

    <!-- 回复语气 -->
    <Card class="p-5">
      <fieldset data-testid="tone-group">
        <legend class="text-17 font-semibold text-fg">{{ t('settings.chat.toneTitle') }}</legend>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('settings.chat.toneSubtitle') }}</p>

        <Alert v-if="loadError" variant="danger" :title="loadError" class="mt-4">
          <Button variant="secondary" size="sm" :loading="loading" @click="loadPreferences">
            {{ t('common.retry') }}
          </Button>
        </Alert>

        <div v-if="loading && !loadError" class="mt-4 space-y-2">
          <Skeleton v-for="i in 3" :key="i" class="h-16 w-full" />
        </div>

        <div v-else class="mt-4 space-y-2" role="radiogroup" :aria-label="t('settings.chat.toneTitle')">
          <button
            v-for="option in TONE_OPTIONS"
            :key="option.value"
            type="button"
            role="radio"
            :aria-checked="form.tone === option.value"
            :data-testid="`tone-option-${option.value}`"
            :class="optionClass(form.tone === option.value)"
            @click="form.tone = option.value"
          >
            <span class="flex items-center gap-2 text-14 font-medium" :class="form.tone === option.value ? 'text-primary' : 'text-fg'">
              <span
                class="inline-flex size-4 shrink-0 items-center justify-center rounded-full border"
                :class="form.tone === option.value ? 'border-primary' : 'border-line'"
              >
                <span v-if="form.tone === option.value" class="size-2 rounded-full bg-primary" />
              </span>
              {{ t(option.labelKey) }}
            </span>
            <span class="text-12 text-fg-secondary">{{ t(option.descKey) }}</span>
          </button>
        </div>

        <!-- 自定义语气描述：只在选中「自定义」时出现 -->
        <div v-if="form.tone === 'custom'" class="mt-4 space-y-1.5">
          <Label for="tone-custom">{{ t('settings.chat.toneCustomLabel') }}</Label>
          <Textarea
            id="tone-custom"
            v-model="form.toneCustom"
            :rows="3"
            :maxlength="100"
            show-count
            :placeholder="t('settings.chat.toneCustomPlaceholder')"
            :invalid="Boolean(toneCustomError)"
            data-testid="tone-custom-input"
          />
          <p v-if="toneCustomError" class="text-12 text-danger">{{ toneCustomError }}</p>
        </div>

        <p class="mt-4 text-12 text-fg-placeholder">{{ t('settings.chat.scopeHint') }}</p>

        <Alert v-if="saveError" variant="danger" :title="saveError" class="mt-4" />
        <Button class="mt-4" :loading="saving" data-testid="tone-save" @click="saveTone">
          {{ t('common.save') }}
        </Button>
      </fieldset>
    </Card>

    <!-- 调试模式：打开后生成过程落库为运行轨迹，可在消息下方查看 -->
    <Card class="p-5">
      <div data-testid="debug-group">
        <div class="flex items-center justify-between gap-4">
          <div class="min-w-0">
            <p class="text-17 font-semibold text-fg" data-testid="debug-label">
              {{ t('settings.chat.debugTitle') }}
            </p>
            <p class="mt-1 max-w-2xl text-13 text-fg-secondary" data-testid="debug-hint">
              {{ t('settings.chat.debugHint') }}
            </p>
          </div>
          <Switch
            :model-value="form.debugMode"
            :aria-label="t('settings.chat.debugTitle')"
            data-testid="debug-switch"
            @update:checked="(on: boolean) => (form.debugMode = on)"
          />
        </div>

        <Alert v-if="debugSaveError" variant="danger" :title="debugSaveError" class="mt-4" />
        <Button class="mt-4" :loading="debugSaving" data-testid="debug-save" @click="saveDebugMode">
          {{ t('common.save') }}
        </Button>
      </div>
    </Card>
  </div>
</template>
