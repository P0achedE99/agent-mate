<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import {
  Alert,
  Button,
  Checkbox,
  Dialog,
  Input,
  Label,
  PasswordInput,
  Select,
} from '@/components/ui'
import { ApiError } from '@/api/client'
import {
  apiCreateProvider,
  apiUpdateProvider,
  type Provider,
  type ProviderCapability,
  type ProviderModel,
  type ProviderSpeechVoice,
  type ProviderType,
} from '@/api/providers'

/** 空状态预置按钮带进来的初始值（不含密钥） */
export interface ProviderPreset {
  name: string
  type: ProviderType
  baseUrl: string
  capabilities: ProviderCapability[]
}

const props = defineProps<{
  open: boolean
  /** null 表示新建 */
  provider: Provider | null
  preset?: ProviderPreset | null
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  saved: [Provider]
  /** 保存失败时把错误抛给父级（用户渠道页用它识别 11208 并隐藏新建入口） */
  'save-error': [unknown]
}>()

const { t } = useI18n()

const TYPE_OPTIONS = [
  'openai_compatible',
  'anthropic',
  'gemini',
  'deepseek_tools',
] as ProviderType[]
const CAPABILITIES = [
  'chat',
  'embedding',
  'rerank',
  'asr',
  'tts',
  'search',
  'fetch',
  'ocr',
  'image_generation',
  'video_generation',
] as ProviderCapability[]

interface ModelRow {
  modelId: string
  displayName: string
  capabilities: ProviderCapability[]
}

/** 「不设置」的表单哨兵：下拉组件不允许空字符串选项值，用 'none' 表示未配置 */
const SPEECH_VOICE_UNSET = 'none'
type FormSpeechVoice = typeof SPEECH_VOICE_UNSET | ProviderSpeechVoice

const form = reactive({
  name: '',
  type: 'openai_compatible' as ProviderType,
  baseUrl: '',
  apiKey: '',
  capabilities: [] as ProviderCapability[],
  models: [] as ModelRow[],
  /** 渠道语音合成的默认音色；'none' = 不设置（服务端 null，合成回退内置星遥） */
  speechVoice: SPEECH_VOICE_UNSET as FormSpeechVoice,
})

const errors = reactive<{ name?: string; baseUrl?: string; capabilities?: string; form?: string }>(
  {},
)
const saving = ref(false)
const editing = computed(() => props.provider !== null)

/** 只有勾了语音合成能力才出现「默认音色」；否则提交音色会被 422/11211 拒绝 */
const hasTts = computed(() => form.capabilities.includes('tts'))

const speechVoiceItems = computed(() => [
  { value: SPEECH_VOICE_UNSET, label: t('providers.speechVoiceUnset') },
  { value: 'stella', label: t('providers.speechVoiceStella') },
  { value: 'tide', label: t('providers.speechVoiceTide') },
])

// 取消勾选语音合成时自动清空默认音色：渠道没有 tts 能力就不允许再带音色
watch(
  () => form.capabilities.includes('tts'),
  (hasVoiceCapability) => {
    if (!hasVoiceCapability && form.speechVoice !== SPEECH_VOICE_UNSET) {
      form.speechVoice = SPEECH_VOICE_UNSET
    }
  },
)

/** 打开时按 渠道 / 预置 / 全新 三种来源初始化表单；关闭后立刻清掉密钥，
 * 不让明文密钥留在内存里等下一次打开 */
watch(
  () => props.open,
  (open) => {
    if (!open) {
      form.apiKey = ''
      return
    }
    errors.form = undefined
    if (props.provider) {
      form.name = props.provider.name
      form.type = props.provider.type
      form.baseUrl = props.provider.baseUrl
      form.capabilities = [...props.provider.capabilities]
      form.models = props.provider.models.map((m) => ({
        modelId: m.modelId,
        displayName: m.displayName,
        capabilities: [...m.capabilities],
      }))
      form.speechVoice = (props.provider.speechVoice ?? SPEECH_VOICE_UNSET) as FormSpeechVoice
    } else if (props.preset) {
      form.name = props.preset.name
      form.type = props.preset.type
      form.baseUrl = props.preset.baseUrl
      form.capabilities = [...props.preset.capabilities]
      form.models = []
      form.speechVoice = SPEECH_VOICE_UNSET
    } else {
      form.name = ''
      form.type = 'openai_compatible'
      form.baseUrl = ''
      form.capabilities = []
      form.models = []
      form.speechVoice = SPEECH_VOICE_UNSET
    }
    form.apiKey = ''
  },
  // 挂载时可能已经带 open=true，也要初始化
  { immediate: true },
)

const URL_PATTERN = /^https?:\/\/\S+$/

function validate(): boolean {
  errors.name = form.name.trim() ? undefined : t('providers.errorNameRequired')
  if (!form.baseUrl.trim()) errors.baseUrl = t('providers.errorBaseUrlRequired')
  else
    errors.baseUrl = URL_PATTERN.test(form.baseUrl.trim())
      ? undefined
      : t('providers.errorBaseUrlInvalid')
  errors.capabilities = form.capabilities.length
    ? undefined
    : t('providers.errorCapabilitiesRequired')
  return !errors.name && !errors.baseUrl && !errors.capabilities
}

function addModelRow() {
  // 新模型行默认勾上渠道已选的能力，符合"默认勾选该渠道的能力"
  form.models.push({ modelId: '', displayName: '', capabilities: [...form.capabilities] })
}

function removeModelRow(index: number) {
  form.models.splice(index, 1)
}

function toggleCapability(list: ProviderCapability[], value: ProviderCapability, on: boolean) {
  const next = on ? [...list, value] : list.filter((c) => c !== value)
  return next
}

async function save() {
  errors.form = undefined
  if (!validate()) return
  saving.value = true
  try {
    const models: ProviderModel[] = form.models
      .filter((m) => m.modelId.trim())
      .map((m) => ({
        modelId: m.modelId.trim(),
        displayName: m.displayName.trim() || m.modelId.trim(),
        capabilities: m.capabilities,
      }))
    // 哨兵还原成「未设置」（服务端 null）；新建时未设置不下发
    const selectedVoice: ProviderSpeechVoice | null =
      form.speechVoice === SPEECH_VOICE_UNSET ? null : form.speechVoice
    let saved: Provider
    if (props.provider) {
      // status 不在表单里，启停由列表行操作
      const patch = {
        name: form.name.trim(),
        type: form.type,
        baseUrl: form.baseUrl.trim(),
        // 留空表示不改密钥
        ...(form.apiKey ? { apiKey: form.apiKey } : {}),
        capabilities: form.capabilities,
        models,
        // 默认音色只在改动时提交；改回「不设置」提交 null 表示清除（不传 = 不改）
        ...(selectedVoice !== (props.provider.speechVoice ?? null)
          ? { speechVoice: selectedVoice }
          : {}),
      }
      saved = await apiUpdateProvider(props.provider.id, patch)
    } else {
      const input = {
        name: form.name.trim(),
        type: form.type,
        baseUrl: form.baseUrl.trim(),
        apiKey: form.apiKey,
        capabilities: form.capabilities,
        models,
        // 未设置不下发（服务端缺省 null；请求里出现空串会被 422 拒绝）
        ...(selectedVoice ? { speechVoice: selectedVoice } : {}),
      }
      saved = await apiCreateProvider(input)
    }
    toast.success(t(editing.value ? 'providers.saveSuccess' : 'providers.createSuccess'))
    // 保存成功即关框：先把密钥从内存清掉再关，关闭分支的清空只兜「打开过但没提交」的情况
    form.apiKey = ''
    emit('saved', saved)
    emit('update:open', false)
  } catch (e) {
    errors.form = e instanceof ApiError ? e.message : t('common.error')
    emit('save-error', e)
  } finally {
    saving.value = false
  }
}

function capabilityLabel(value: ProviderCapability) {
  return t(`providers.capability.${value}`)
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t(editing ? 'providers.editTitle' : 'providers.createTitle')"
    :description="t('providers.formDescription')"
    @update:open="(v) => emit('update:open', v)"
  >
    <form class="space-y-5" novalidate @submit.prevent="save">
      <div class="space-y-1.5">
        <Label for="provider-name">{{ t('providers.fieldName') }}</Label>
        <Input
          id="provider-name"
          v-model="form.name"
          :maxlength="64"
          :placeholder="t('providers.fieldNamePlaceholder')"
          :invalid="Boolean(errors.name)"
        />
        <p v-if="errors.name" class="text-12 text-danger">{{ errors.name }}</p>
      </div>

      <div class="grid gap-4 sm:grid-cols-2">
        <div class="space-y-1.5">
          <Label for="provider-type">{{ t('providers.fieldType') }}</Label>
          <Select
            id="provider-type"
            v-model="form.type"
            :items="TYPE_OPTIONS.map((v) => ({ value: v, label: t(`providers.type.${v}`) }))"
            :aria-label="t('providers.fieldType')"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="provider-base-url">{{ t('providers.fieldBaseUrl') }}</Label>
          <Input
            id="provider-base-url"
            v-model="form.baseUrl"
            type="url"
            placeholder="https://api.example.com/v1"
            :invalid="Boolean(errors.baseUrl)"
          />
          <p v-if="errors.baseUrl" class="text-12 text-danger">{{ errors.baseUrl }}</p>
        </div>
      </div>

      <div class="space-y-1.5">
        <Label for="provider-api-key">{{ t('providers.fieldApiKey') }}</Label>
        <PasswordInput
          id="provider-api-key"
          v-model="form.apiKey"
          autocomplete="off"
          :show-label="t('auth.showPassword')"
          :hide-label="t('auth.hidePassword')"
          :placeholder="
            editing
              ? t('providers.apiKeyKeep', { masked: provider?.apiKeyMasked ?? '' })
              : t('providers.apiKeyPlaceholder')
          "
          :aria-label="t('providers.fieldApiKey')"
        />
        <p class="text-12 text-fg-secondary">
          {{ t(editing ? 'providers.apiKeyEditHint' : 'providers.apiKeyHint') }}
        </p>
      </div>

      <fieldset class="space-y-2" data-testid="capabilities-fieldset">
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('providers.fieldCapabilities') }}
        </legend>
        <div class="grid grid-cols-2 gap-2 sm:grid-cols-3">
          <Checkbox
            v-for="cap in CAPABILITIES"
            :key="cap"
            :model-value="form.capabilities.includes(cap)"
            :label="capabilityLabel(cap)"
            @update:model-value="
              form.capabilities = toggleCapability(form.capabilities, cap, $event)
            "
          />
        </div>
        <p v-if="errors.capabilities" class="text-12 text-danger">{{ errors.capabilities }}</p>
      </fieldset>

      <!-- 渠道级默认音色：仅具备语音合成能力的渠道可配（合成请求未指定音色时使用） -->
      <div v-if="hasTts" class="space-y-1.5" data-testid="provider-speech-voice-field">
        <Label for="provider-speech-voice">{{ t('providers.speechVoiceLabel') }}</Label>
        <Select
          id="provider-speech-voice"
          v-model="form.speechVoice"
          :items="speechVoiceItems"
          :aria-label="t('providers.speechVoiceLabel')"
        />
        <p class="text-12 text-fg-secondary">{{ t('providers.speechVoiceHint') }}</p>
      </div>

      <fieldset class="space-y-2">
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('providers.fieldModels') }}
        </legend>
        <div class="space-y-3">
          <div
            v-for="(model, index) in form.models"
            :key="index"
            class="space-y-3 rounded-card border border-line p-3"
          >
            <div class="grid gap-3 sm:grid-cols-[1fr_1fr_auto]">
              <Input
                v-model="model.modelId"
                :placeholder="t('providers.modelIdPlaceholder')"
                :aria-label="t('providers.modelId')"
              />
              <Input
                v-model="model.displayName"
                :placeholder="t('providers.modelDisplayNamePlaceholder')"
                :aria-label="t('providers.modelDisplayName')"
              />
              <Button
                variant="ghost"
                size="sm"
                type="button"
                :aria-label="t('providers.removeModel')"
                :title="t('providers.removeModel')"
                @click="removeModelRow(index)"
              >
                ×
              </Button>
            </div>
            <div class="flex flex-wrap gap-x-4 gap-y-2">
              <Checkbox
                v-for="cap in CAPABILITIES"
                :key="cap"
                :model-value="model.capabilities.includes(cap)"
                :label="capabilityLabel(cap)"
                @update:model-value="
                  model.capabilities = toggleCapability(model.capabilities, cap, $event)
                "
              />
            </div>
          </div>
        </div>
        <Button variant="secondary" size="sm" type="button" @click="addModelRow">
          {{ t('providers.addModel') }}
        </Button>
      </fieldset>

      <Alert v-if="errors.form" variant="danger" :title="errors.form" />
    </form>

    <template #footer>
      <Button variant="ghost" :disabled="saving" @click="emit('update:open', false)">
        {{ t('common.cancel') }}
      </Button>
      <Button :loading="saving" @click="save">
        {{ t(editing ? 'common.save' : 'providers.create') }}
      </Button>
    </template>
  </Dialog>
</template>
