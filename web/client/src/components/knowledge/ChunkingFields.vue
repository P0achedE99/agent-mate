<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Input, Label, Select } from '@/components/ui'
import type { ChunkingConfig, ChunkingStrategy } from '@/api/knowledge'

/**
 * 分块配置表单字段（策略 / 块大小 / 重叠 / 分隔符）+ 实时校验与一句解释。
 * 新建、设置与分块预览共用，保证三处参数口径一致。
 */
const props = defineProps<{ modelValue: ChunkingConfig }>()

const emit = defineEmits<{ 'update:modelValue': [ChunkingConfig] }>()

const { t } = useI18n()

const STRATEGIES: ChunkingStrategy[] = ['fixed', 'separator']

const strategyOptions = computed(() =>
  STRATEGIES.map((s) => ({ value: s, label: t(`knowledge.chunking.strategy.${s}`) })),
)

function patch(part: Partial<ChunkingConfig>) {
  emit('update:modelValue', { ...props.modelValue, ...part })
}

function toInt(value: string, fallback: number): number {
  const parsed = Number(value)
  return Number.isFinite(parsed) ? Math.trunc(parsed) : fallback
}

const errors = computed(() => {
  const out: { chunkSize?: string; overlap?: string; separator?: string } = {}
  const { chunkSize, overlap, separator, strategy } = props.modelValue
  if (!Number.isInteger(chunkSize) || chunkSize < 200 || chunkSize > 4000) {
    out.chunkSize = t('knowledge.chunking.errorChunkSize')
  }
  if (!Number.isInteger(overlap) || overlap < 0 || overlap > 2000) {
    out.overlap = t('knowledge.chunking.errorOverlapRange')
  } else if (overlap >= chunkSize) {
    out.overlap = t('knowledge.chunking.errorOverlapLess')
  }
  if (strategy === 'separator' && !separator) {
    out.separator = t('knowledge.chunking.errorSeparatorRequired')
  }
  return out
})

defineExpose({ errors })
</script>

<template>
  <div class="space-y-4" data-testid="chunking-fields">
    <div class="grid gap-4 sm:grid-cols-3">
      <div class="space-y-1.5">
        <Label for="chunking-strategy">{{ t('knowledge.chunking.strategyLabel') }}</Label>
        <Select
          id="chunking-strategy"
          :model-value="modelValue.strategy"
          :items="strategyOptions"
          :aria-label="t('knowledge.chunking.strategyLabel')"
          data-testid="chunking-strategy"
          @update:model-value="(v) => patch({ strategy: v as ChunkingStrategy })"
        />
      </div>
      <div class="space-y-1.5">
        <Label for="chunking-size">{{ t('knowledge.chunking.chunkSize') }}</Label>
        <Input
          id="chunking-size"
          :model-value="String(modelValue.chunkSize)"
          type="number"
          :min="200"
          :max="4000"
          :invalid="Boolean(errors.chunkSize)"
          data-testid="chunking-size"
          @update:model-value="(v) => patch({ chunkSize: toInt(v, modelValue.chunkSize) })"
        />
        <p v-if="errors.chunkSize" class="text-12 text-danger" data-testid="chunking-size-error">
          {{ errors.chunkSize }}
        </p>
      </div>
      <div class="space-y-1.5">
        <Label for="chunking-overlap">{{ t('knowledge.chunking.overlap') }}</Label>
        <Input
          id="chunking-overlap"
          :model-value="String(modelValue.overlap)"
          type="number"
          :min="0"
          :max="2000"
          :invalid="Boolean(errors.overlap)"
          data-testid="chunking-overlap"
          @update:model-value="(v) => patch({ overlap: toInt(v, modelValue.overlap) })"
        />
        <p v-if="errors.overlap" class="text-12 text-danger" data-testid="chunking-overlap-error">
          {{ errors.overlap }}
        </p>
      </div>
    </div>
    <div v-if="modelValue.strategy === 'separator'" class="space-y-1.5">
      <Label for="chunking-separator">{{ t('knowledge.chunking.separator') }}</Label>
      <Input
        id="chunking-separator"
        :model-value="modelValue.separator"
        :invalid="Boolean(errors.separator)"
        data-testid="chunking-separator"
        @update:model-value="(v) => patch({ separator: v })"
      />
      <p
        v-if="errors.separator"
        class="text-12 text-danger"
        data-testid="chunking-separator-error"
      >
        {{ errors.separator }}
      </p>
    </div>
    <p class="text-12 text-fg-secondary">
      {{
        modelValue.strategy === 'fixed'
          ? t('knowledge.chunking.hintFixed')
          : t('knowledge.chunking.hintSeparator')
      }}
    </p>
  </div>
</template>
