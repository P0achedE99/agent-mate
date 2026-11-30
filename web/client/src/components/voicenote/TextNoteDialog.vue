<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Dialog, Input, Label, Textarea } from '@/components/ui'
import { parseTagsInput } from './format'

/**
 * 「写文字速记」弹层：标题（可选）、正文（必填，1–4000 字）、标签（可选，
 * 逗号分隔，与详情编辑同一套解析）。只做本地校验（正文为空 / 超长、标签
 * 上限），通过后把输入抛给父组件调 POST /voice-notes/from-text；提交中的
 * 禁用与失败提示（后端中文）由父组件管理。
 */
const props = defineProps<{
  open: boolean
  /** 提交请求进行中：按钮转圈并防重复提交 */
  busy: boolean
}>()

const emit = defineEmits<{
  'update:open': [open: boolean]
  submit: [input: { title: string; text: string; tags: string[] }]
}>()

const { t } = useI18n()

const TEXT_MAX = 4000

const title = ref('')
const text = ref('')
const tagsRaw = ref('')
/** 本地校验失败的文案键；null 表示通过 */
const errorKey = ref<string | null>(null)

// 每次打开重置：上次输入不残留
watch(
  () => props.open,
  (open) => {
    if (!open) return
    title.value = ''
    text.value = ''
    tagsRaw.value = ''
    errorKey.value = null
  },
)

function submit(): void {
  if (props.busy) return
  const body = text.value.trim()
  if (!body) {
    errorKey.value = 'voiceNote.text.errorTextRequired'
    return
  }
  if (body.length > TEXT_MAX) {
    errorKey.value = 'voiceNote.text.errorTextTooLong'
    return
  }
  const trimmedTitle = title.value.trim()
  if (trimmedTitle.length > 200) {
    errorKey.value = 'voiceNote.errorTitleInvalid'
    return
  }
  const tags = parseTagsInput(tagsRaw.value)
  if (tags.length > 20) {
    errorKey.value = 'voiceNote.errorTagsTooMany'
    return
  }
  if (tags.some((tag) => tag.length > 30)) {
    errorKey.value = 'voiceNote.errorTagTooLong'
    return
  }
  errorKey.value = null
  emit('submit', { title: trimmedTitle, text: body, tags })
}

function close(): void {
  if (props.busy) return
  emit('update:open', false)
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t('voiceNote.text.title')"
    :description="t('voiceNote.text.description')"
    @update:open="(v) => (!v && !busy ? close() : null)"
  >
    <form class="space-y-4" data-testid="text-note-form" @submit.prevent="submit">
      <div class="space-y-1">
        <Label for="text-note-title">{{ t('voiceNote.fieldTitle') }}</Label>
        <Input
          id="text-note-title"
          v-model="title"
          :placeholder="t('voiceNote.text.titlePlaceholder')"
          :maxlength="200"
          :aria-label="t('voiceNote.fieldTitle')"
          data-testid="text-note-title"
        />
      </div>

      <div class="space-y-1">
        <Label for="text-note-text">
          {{ t('voiceNote.text.textLabel') }}
          <span class="text-danger">*</span>
        </Label>
        <Textarea
          id="text-note-text"
          v-model="text"
          :rows="8"
          :maxlength="TEXT_MAX"
          show-count
          :placeholder="t('voiceNote.text.textPlaceholder')"
          :aria-label="t('voiceNote.text.textLabel')"
          data-testid="text-note-text"
        />
      </div>

      <div class="space-y-1">
        <Label for="text-note-tags">{{ t('voiceNote.fieldTags') }}</Label>
        <Input
          id="text-note-tags"
          v-model="tagsRaw"
          :placeholder="t('voiceNote.tagsPlaceholder')"
          :aria-label="t('voiceNote.fieldTags')"
          data-testid="text-note-tags"
        />
        <p class="text-12 text-fg-placeholder">{{ t('voiceNote.tagsHint') }}</p>
      </div>

      <Alert v-if="errorKey" variant="danger" :title="t(errorKey)" data-testid="text-note-error" />

      <div class="flex justify-end gap-2">
        <Button variant="secondary" type="button" :disabled="busy" data-testid="text-note-cancel" @click="close">
          {{ t('common.cancel') }}
        </Button>
        <Button type="submit" :loading="busy" data-testid="text-note-submit">
          {{ t('voiceNote.text.submit') }}
        </Button>
      </div>
    </form>
  </Dialog>
</template>
