<script setup lang="ts">
/**
 * 笔记新建/编辑弹层：标题、正文（编辑/预览切换，预览复用对话的 Markdown
 * 渲染）、标签输入（回车添加，最多 10 个、每个 ≤ 20 字，逗号/顿号/分号/
 * 换行可一次拆多个）。标签解析与校验逻辑在 api/notes（parseTagInput /
 * addNoteTag），本组件只负责交互。
 */
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Button, Dialog, Input, Label, Textarea } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'
import { addNoteTag, parseTagInput } from '@/api/notes'
import type { NoteFormState } from './noteForm'

const props = defineProps<{
  open: boolean
  title: string
  submitLabel: string
  busy: boolean
  initial: NoteFormState
}>()

const emit = defineEmits<{
  'update:open': [open: boolean]
  submit: [form: NoteFormState]
}>()

const { t } = useI18n()

const form = ref<NoteFormState>({ title: '', content: '', tags: [] })
/** 'edit' 编辑 / 'preview' 预览；预览只在打开后手动切换时渲染 */
const mode = ref<'edit' | 'preview'>('edit')
const tagInput = ref('')
const tagError = ref('')

watch(
  () => props.open,
  (open) => {
    if (!open) return
    form.value = { ...props.initial, tags: [...props.initial.tags] }
    mode.value = 'edit'
    tagInput.value = ''
    tagError.value = ''
  },
)

const canSubmit = computed(() => form.value.title.trim().length > 0 && form.value.content.trim().length > 0)

function close(): void {
  emit('update:open', false)
}

/** 回车添加：也支持一次粘贴「a, b、c」这类多段输入（逗号/顿号/分号/换行拆分） */
function addTagFromInput(): void {
  const candidates = parseTagInput(tagInput.value)
  tagInput.value = ''
  if (candidates.length === 0) return
  for (const candidate of candidates) {
    const result = addNoteTag(candidate, form.value.tags)
    if (!result.ok) {
      tagError.value = t(`notes.tagError.${result.error}`)
      return
    }
    tagError.value = ''
    form.value.tags = [...form.value.tags, result.tag]
  }
}

function removeTag(tag: string): void {
  form.value.tags = form.value.tags.filter((existing) => existing !== tag)
  if (tagError.value) tagError.value = ''
}

function submit(): void {
  if (!canSubmit.value || props.busy) return
  emit('submit', {
    title: form.value.title.trim(),
    content: form.value.content,
    tags: form.value.tags,
  })
}
</script>

<template>
  <Dialog :open="open" :title="title" @update:open="(v) => !v && close()">
    <form class="space-y-4" data-testid="note-form" @submit.prevent="submit">
      <div class="space-y-1">
        <Label for="note-form-title">{{ t('notes.fieldTitle') }}</Label>
        <Input
          id="note-form-title"
          v-model="form.title"
          :placeholder="t('notes.fieldTitlePlaceholder')"
          :aria-label="t('notes.fieldTitle')"
          maxlength="200"
          data-testid="note-form-title"
        />
      </div>

      <div class="space-y-1">
        <div class="flex items-center justify-between">
          <Label for="note-form-content">{{ t('notes.fieldContent') }}</Label>
          <!-- 编辑/预览切换 -->
          <div class="flex items-center gap-1 rounded-control border border-line bg-panel p-0.5">
            <button
              type="button"
              class="rounded-control px-2 py-0.5 text-12 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
              :class="mode === 'edit' ? 'bg-primary-soft text-primary' : 'text-fg-secondary hover:text-fg'"
              :aria-pressed="mode === 'edit'"
              data-testid="note-form-mode-edit"
              @click="mode = 'edit'"
            >
              {{ t('notes.contentTab') }}
            </button>
            <button
              type="button"
              class="rounded-control px-2 py-0.5 text-12 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
              :class="mode === 'preview' ? 'bg-primary-soft text-primary' : 'text-fg-secondary hover:text-fg'"
              :aria-pressed="mode === 'preview'"
              data-testid="note-form-mode-preview"
              @click="mode = 'preview'"
            >
              {{ t('notes.previewTab') }}
            </button>
          </div>
        </div>
        <Textarea
          v-if="mode === 'edit'"
          id="note-form-content"
          v-model="form.content"
          :placeholder="t('notes.fieldContentPlaceholder')"
          :aria-label="t('notes.fieldContent')"
          class="min-h-44"
          data-testid="note-form-content"
        />
        <div
          v-else
          class="min-h-44 rounded-card border border-line bg-panel px-3 py-2"
          data-testid="note-form-preview"
        >
          <MarkdownContent v-if="form.content.trim()" :text="form.content" />
          <p v-else class="text-13 text-fg-placeholder">{{ t('notes.previewEmpty') }}</p>
        </div>
      </div>

      <div class="space-y-1">
        <Label for="note-form-tag-input">{{ t('notes.tagLabel') }}</Label>
        <div class="flex flex-wrap items-center gap-1.5 rounded-card border border-line bg-panel px-2 py-1.5">
          <span
            v-for="tag in form.tags"
            :key="tag"
            class="inline-flex items-center gap-1 rounded-control bg-primary-soft px-1.5 py-0.5 text-12 text-primary"
            :data-testid="`note-form-tag-${tag}`"
          >
            {{ tag }}
            <button
              type="button"
              class="outline-none focus-visible:ring-2 focus-visible:ring-primary/40"
              :aria-label="t('notes.tagRemove', { tag })"
              :data-testid="`note-form-tag-remove-${tag}`"
              @click="removeTag(tag)"
            >
              <Icon name="x" :size="12" />
            </button>
          </span>
          <input
            id="note-form-tag-input"
            v-model="tagInput"
            type="text"
            class="h-6 min-w-32 flex-1 bg-transparent text-13 text-fg outline-none placeholder:text-fg-placeholder"
            :placeholder="t('notes.tagPlaceholder')"
            :aria-label="t('notes.tagLabel')"
            maxlength="60"
            data-testid="note-form-tag-input"
            @keydown.enter.prevent="addTagFromInput"
          />
        </div>
        <p class="text-12 text-fg-placeholder">{{ t('notes.tagHint') }}</p>
        <p v-if="tagError" class="text-12 text-danger" data-testid="note-form-tag-error">
          {{ tagError }}
        </p>
      </div>

      <div class="flex justify-end gap-2">
        <Button variant="secondary" type="button" :disabled="busy" @click="close">
          {{ t('common.cancel') }}
        </Button>
        <Button type="submit" :loading="busy" :disabled="!canSubmit" data-testid="note-form-submit">
          {{ submitLabel }}
        </Button>
      </div>
    </form>
  </Dialog>
</template>
