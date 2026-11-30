<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Dialog, Label, Select, Spinner } from '@/components/ui'
import { ApiError } from '@/api/client'
import {
  apiTestProvider,
  type Provider,
  type ProviderCapability,
  type ProviderTestResult,
} from '@/api/providers'

/**
 * 连通性测试对话框：选能力（模型可不填）→ 发起一次最小调用 → 展示结果。
 */
const props = defineProps<{
  open: boolean
  provider: Provider
}>()

const emit = defineEmits<{ 'update:open': [boolean] }>()

const { t } = useI18n()

const capability = ref<ProviderCapability | ''>('')
const modelId = ref('')
const testing = ref(false)
const result = ref<ProviderTestResult | null>(null)
const error = ref<string | null>(null)

watch(
  () => props.open,
  (open) => {
    if (!open) return
    capability.value = props.provider.capabilities[0] ?? ''
    modelId.value = ''
    result.value = null
    error.value = null
  },
  // 挂载时可能已经带 open=true（测试或直接渲染），也要初始化
  { immediate: true },
)

const capabilityOptions = computed(() =>
  props.provider.capabilities.map((c) => ({ value: c, label: t(`providers.capability.${c}`) })),
)

/** 只列出具备所选能力的模型；可以不选（后端自动取第一个匹配的） */
const modelOptions = computed(() => {
  if (!capability.value) return []
  return props.provider.models
    .filter((m) => m.capabilities.includes(capability.value as ProviderCapability))
    .map((m) => ({ value: m.modelId, label: `${m.displayName}（${m.modelId}）` }))
})

async function run() {
  if (!capability.value) return
  testing.value = true
  error.value = null
  result.value = null
  try {
    result.value = await apiTestProvider(props.provider.id, {
      capability: capability.value as ProviderCapability,
      ...(modelId.value ? { modelId: modelId.value } : {}),
    })
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    testing.value = false
  }
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t('providers.testTitle', { name: provider.name })"
    :description="t('providers.testDescription')"
    @update:open="(v) => emit('update:open', v)"
  >
    <div class="space-y-4">
      <div class="space-y-1.5">
        <Label for="test-capability">{{ t('providers.testCapability') }}</Label>
        <Select
          id="test-capability"
          v-model="capability"
          :items="capabilityOptions"
          :aria-label="t('providers.testCapability')"
        />
      </div>

      <div v-if="modelOptions.length" class="space-y-1.5">
        <Label for="test-model">{{ t('providers.testModelOptional') }}</Label>
        <Select
          id="test-model"
          v-model="modelId"
          :items="modelOptions"
          :placeholder="t('providers.testModelAuto')"
          :aria-label="t('providers.testModelOptional')"
        />
      </div>

      <div class="flex items-center gap-3">
        <Button :loading="testing" :disabled="!capability" @click="run">
          {{ t('providers.testRun') }}
        </Button>
        <span v-if="testing" class="inline-flex items-center gap-2 text-13 text-fg-secondary">
          <Spinner :size="14" />
          {{ t('providers.testing') }}
        </span>
      </div>

      <Alert v-if="error" variant="danger" :title="error" />

      <div
        v-else-if="result"
        class="rounded-card border border-line p-4 text-14"
        :class="result.success ? 'bg-success-soft' : 'bg-danger-soft'"
      >
        <div class="flex items-center gap-2">
          <span class="font-medium" :class="result.success ? 'text-success' : 'text-danger'">
            {{ t(result.success ? 'providers.testSuccess' : 'providers.testFailure') }}
          </span>
          <span class="text-12 text-fg-secondary">
            {{ t('providers.testDuration', { ms: result.durationMs }) }}
          </span>
        </div>
        <p v-if="result.errorMessage" class="mt-2 text-13 text-fg break-words">
          {{ result.errorMessage }}
        </p>
        <p class="mt-2 text-12 text-fg-secondary">
          {{ result.modelId }} · {{ t(`providers.capability.${result.capability}`) }}
        </p>
      </div>
    </div>
  </Dialog>
</template>
