<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Button, Dialog, Input, Label, Select, Switch, Textarea } from '@/components/ui'
import ChunkingFields from './ChunkingFields.vue'
import { ApiError } from '@/api/client'
import {
  apiCreateKnowledgeBase,
  apiUpdateKnowledgeBase,
  type ChunkingConfig,
  type KnowledgeBase,
  type KnowledgeBasePatch,
  type KnowledgeBaseVisibility,
} from '@/api/knowledge'

/** 向量渠道下拉的选项来源：只含具备 embedding 能力的渠道及其向量模型 */
export interface EmbeddingProviderOption {
  id: string
  name: string
  models: { id: string; label: string }[]
}

/**
 * 知识库新建 / 设置（PATCH）对话框。新建时 embedding 与 chunking 建库即锁定；
 * 编辑时改向量模型会清空全部分块并自动重新索引全部文档——显著警告。
 */
const props = defineProps<{
  open: boolean
  /** null 表示新建 */
  kb: KnowledgeBase | null
  providers: EmbeddingProviderOption[]
  /** 渠道列表拉取失败的原因；null 表示正常。失败时给提示与重试，不静默成空 */
  providersError?: string | null
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  saved: [KnowledgeBase]
  /** 用户点击「重试」拉取渠道列表 */
  retryProviders: []
}>()

const { t } = useI18n()

const VISIBILITIES: KnowledgeBaseVisibility[] = ['private', 'shared']

const form = reactive({
  name: '',
  description: '',
  visibility: 'private' as KnowledgeBaseVisibility,
  /** 空字符串表示用默认向量渠道与模型（payload 省略 embedding 字段） */
  providerId: '',
  model: '',
  chunking: {
    strategy: 'fixed',
    chunkSize: 800,
    overlap: 120,
    separator: '\n\n',
  } as ChunkingConfig,
  rerank: true,
})

const errors = reactive<{ name?: string; model?: string; form?: string }>({})
const saving = ref(false)
const chunkingFields = ref<InstanceType<typeof ChunkingFields> | null>(null)

const editing = computed(() => props.kb !== null)

// reka-ui 的 SelectItem 不允许空字符串 value：「使用默认」用哨兵值表示
const DEFAULT_PROVIDER = '__default__'

const providerOptions = computed(() => {
  const channelOptions = props.providers.map((p) => ({ value: p.id, label: p.name }))
  // 编辑模式不带「使用默认」：向量配置建库时已锁定为具体渠道，选「使用默认」
  // 不会算改动、提交也不带 embedding，提示成功但模型其实没换，只会误导
  if (editing.value) return channelOptions
  return [{ value: DEFAULT_PROVIDER, label: t('knowledge.embedding.useDefault') }, ...channelOptions]
})

const selectedProvider = computed(() =>
  props.providers.find((p) => p.id === form.providerId) ?? null,
)

/** 知识库绑定的向量渠道不在可用列表里：多半是后来被停用（列表只列启用的），
 * 也可能已删除。不提示的话用户只看到模型下拉莫名消失 */
const selectedProviderUnavailable = computed(
  () =>
    Boolean(form.providerId) &&
    form.providerId !== DEFAULT_PROVIDER &&
    !props.providers.some((p) => p.id === form.providerId),
)

const modelOptions = computed(() =>
  selectedProvider.value ? selectedProvider.value.models.map((m) => ({ value: m.id, label: m.label })) : [],
)

/** 编辑模式下向量模型是否被改动（决定是否带警告、是否提交 embedding） */
const embeddingChanged = computed(() => {
  if (!props.kb) return false
  if (!form.providerId || !form.model) return false
  return form.providerId !== props.kb.embedding.providerId || form.model !== props.kb.embedding.model
})

watch(
  () => props.open,
  (open) => {
    if (!open) return
    errors.name = undefined
    errors.model = undefined
    errors.form = undefined
    if (props.kb) {
      form.name = props.kb.name
      form.description = props.kb.description
      form.visibility = props.kb.visibility
      form.providerId = props.kb.embedding.providerId
      form.model = props.kb.embedding.model
      form.chunking = { ...props.kb.chunking }
      form.rerank = props.kb.rerank
    } else {
      form.name = ''
      form.description = ''
      form.visibility = 'private'
      form.providerId = ''
      form.model = ''
      form.chunking = { strategy: 'fixed', chunkSize: 800, overlap: 120, separator: '\n\n' }
      form.rerank = true
    }
  },
  { immediate: true },
)

/** 切换渠道时模型跟着重置：默认渠道清空模型，具体渠道取第一个向量模型 */
function onProviderChange(value: string) {
  form.providerId = value === DEFAULT_PROVIDER ? '' : value
  const provider = props.providers.find((p) => p.id === value)
  form.model = provider?.models[0]?.id ?? ''
}

function validate(): boolean {
  errors.name = form.name.trim() ? undefined : t('knowledge.errorNameRequired')
  errors.model = selectedProvider.value && !form.model ? t('knowledge.errorModelRequired') : undefined
  const chunkingErrors = chunkingFields.value?.errors ?? {}
  return !errors.name && !errors.model && Object.keys(chunkingErrors).length === 0
}

async function submit() {
  errors.form = undefined
  if (!validate()) return
  saving.value = true
  try {
    let saved: KnowledgeBase
    if (props.kb) {
      // 只发改动过的字段：原样回传没动的字段既多余，也可能在并发编辑时
      // 用旧值覆盖别人刚保存的改动
      const patch: KnowledgeBasePatch = {}
      const name = form.name.trim()
      if (name !== props.kb.name) patch.name = name
      const description = form.description.trim()
      if (description !== props.kb.description) patch.description = description
      if (form.visibility !== props.kb.visibility) patch.visibility = form.visibility
      // 向量模型只在改动时提交：没改就不触发清空分块与全量重建
      if (embeddingChanged.value) {
        patch.embedding = { providerId: form.providerId, model: form.model }
      }
      const base = props.kb.chunking
      const chunk = form.chunking
      if (
        chunk.strategy !== base.strategy ||
        chunk.chunkSize !== base.chunkSize ||
        chunk.overlap !== base.overlap ||
        chunk.separator !== base.separator
      ) {
        patch.chunking = chunk
      }
      if (form.rerank !== props.kb.rerank) patch.rerank = form.rerank
      // 一处都没改就不发请求，直接关掉对话框
      if (Object.keys(patch).length === 0) {
        emit('update:open', false)
        return
      }
      saved = await apiUpdateKnowledgeBase(props.kb.id, patch)
      toast.success(t('knowledge.updatedToast'))
    } else {
      saved = await apiCreateKnowledgeBase({
        name: form.name.trim(),
        description: form.description.trim() || undefined,
        visibility: form.visibility,
        embedding:
          form.providerId && form.model ? { providerId: form.providerId, model: form.model } : undefined,
        chunking: form.chunking,
        rerank: form.rerank,
      })
      toast.success(t('knowledge.createdToast'))
    }
    emit('saved', saved)
    emit('update:open', false)
  } catch (e) {
    errors.form = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t(editing ? 'knowledge.settingsTitle' : 'knowledge.createTitle')"
    :description="t(editing ? 'knowledge.settingsDescription' : 'knowledge.createDescription')"
    @update:open="(v) => emit('update:open', v)"
  >
    <form class="space-y-5" novalidate @submit.prevent="submit">
      <div class="space-y-1.5">
        <Label for="kb-name">{{ t('knowledge.fieldName') }}</Label>
        <Input
          id="kb-name"
          v-model="form.name"
          :maxlength="128"
          :placeholder="t('knowledge.namePlaceholder')"
          :invalid="Boolean(errors.name)"
          data-testid="kb-name"
        />
        <p v-if="errors.name" class="text-12 text-danger" data-testid="kb-name-error">
          {{ errors.name }}
        </p>
      </div>

      <div class="space-y-1.5">
        <Label for="kb-description">{{ t('knowledge.fieldDescription') }}</Label>
        <Textarea
          id="kb-description"
          v-model="form.description"
          :rows="3"
          :maxlength="2000"
          :placeholder="t('knowledge.descriptionPlaceholder')"
          data-testid="kb-description"
        />
      </div>

      <div class="space-y-1.5">
        <Label for="kb-visibility">{{ t('knowledge.fieldVisibility') }}</Label>
        <Select
          id="kb-visibility"
          :model-value="form.visibility"
          :items="VISIBILITIES.map((v) => ({ value: v, label: t(`knowledge.visibility.${v}`) }))"
          :aria-label="t('knowledge.fieldVisibility')"
          data-testid="kb-visibility"
          @update:model-value="(v) => (form.visibility = v as KnowledgeBaseVisibility)"
        />
        <p class="text-12 text-fg-secondary">
          {{ t(`knowledge.visibilityHint.${form.visibility}`) }}
        </p>
      </div>

      <div class="space-y-1.5">
        <Label for="kb-provider">{{ t('knowledge.embedding.label') }}</Label>
        <Alert
          v-if="providersError"
          variant="warning"
          :title="t('knowledge.providersLoadFailed', { error: providersError })"
          data-testid="kb-providers-error"
        >
          <Button variant="secondary" data-testid="kb-providers-retry" @click="emit('retryProviders')">
            {{ t('common.retry') }}
          </Button>
        </Alert>
        <Select
          id="kb-provider"
          :model-value="form.providerId || DEFAULT_PROVIDER"
          :items="providerOptions"
          :aria-label="t('knowledge.embedding.label')"
          data-testid="kb-provider"
          @update:model-value="onProviderChange"
        />
        <p class="text-12 text-fg-secondary">{{ t('knowledge.embedding.hint') }}</p>
        <p
          v-if="selectedProviderUnavailable"
          class="text-12 text-warning"
          data-testid="kb-provider-disabled"
        >
          {{ t('providers.disabledSelected') }}
        </p>
      </div>

      <div v-if="selectedProvider" class="space-y-1.5">
        <Label for="kb-model">{{ t('knowledge.embedding.modelLabel') }}</Label>
        <Select
          id="kb-model"
          :model-value="form.model"
          :items="modelOptions"
          :aria-label="t('knowledge.embedding.modelLabel')"
          :invalid="Boolean(errors.model)"
          data-testid="kb-model"
          @update:model-value="(v) => (form.model = v)"
        />
        <p v-if="errors.model" class="text-12 text-danger">{{ errors.model }}</p>
      </div>

      <!-- 修改向量模型的显著警告：清空全部分块并自动重建索引 -->
      <Alert
        v-if="embeddingChanged"
        variant="warning"
        :title="t('knowledge.embeddingChangeWarning')"
        data-testid="kb-embedding-warning"
      />

      <fieldset class="space-y-3">
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('knowledge.chunking.title') }}
        </legend>
        <ChunkingFields ref="chunkingFields" v-model="form.chunking" />
        <p v-if="editing" class="text-12 text-warning">
          {{ t('knowledge.chunking.editHint') }}
        </p>
      </fieldset>

      <div class="flex items-start justify-between gap-4">
        <div class="min-w-0">
          <p class="text-14 font-medium text-fg" data-testid="kb-rerank-label">
            {{ t('knowledge.rerank.label') }}
          </p>
          <p class="mt-1 text-12 text-fg-secondary">{{ t('knowledge.rerank.hint') }}</p>
        </div>
        <Switch
          :model-value="form.rerank"
          :aria-label="t('knowledge.rerank.label')"
          data-testid="kb-rerank"
          @update:checked="(on: boolean) => (form.rerank = on)"
        />
      </div>

      <Alert v-if="errors.form" variant="danger" :title="errors.form" />
    </form>

    <template #footer>
      <Button variant="ghost" :disabled="saving" @click="emit('update:open', false)">
        {{ t('common.cancel') }}
      </Button>
      <Button :loading="saving" data-testid="kb-form-submit" @click="submit">
        {{ t(editing ? 'common.save' : 'knowledge.createSubmit') }}
      </Button>
    </template>
  </Dialog>
</template>
