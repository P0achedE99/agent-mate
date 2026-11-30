<script setup lang="ts">
/**
 * 「存为笔记」小弹层（对话 → 笔记）：展示将要保存的内容范围（划选片段或
 * 整条回答），标签可填（回车添加，与笔记页同一套解析与上限）。标题不在此
 * 填——后端缺省取内容前 40 字。excerpt 的子串校验在打开前完成
 * （resolveNoteExcerpt），mode/reason 由调用方传入。
 */
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Button, Dialog } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { addNoteTag, parseTagInput } from '@/api/notes'

const props = defineProps<{
  open: boolean
  /** excerpt 划选片段 / whole 整条回答 */
  scopeMode: 'excerpt' | 'whole'
  /** whole 时的原因（none 没有选区、tooLong 超长、notSubstring 对不上） */
  scopeReason: 'none' | 'tooLong' | 'notSubstring'
  /** 将保存的内容预览（截前两行展示） */
  previewText: string
  busy: boolean
}>()

const emit = defineEmits<{
  'update:open': [open: boolean]
  submit: [tags: string[]]
}>()

const { t } = useI18n()

const tags = ref<string[]>([])
const tagInput = ref('')
const tagError = ref('')

watch(
  () => props.open,
  (open) => {
    if (!open) return
    tags.value = []
    tagInput.value = ''
    tagError.value = ''
  },
)

function addTagFromInput(): void {
  const candidates = parseTagInput(tagInput.value)
  tagInput.value = ''
  if (candidates.length === 0) return
  for (const candidate of candidates) {
    const result = addNoteTag(candidate, tags.value)
    if (!result.ok) {
      tagError.value = t(`notes.tagError.${result.error}`)
      return
    }
    tagError.value = ''
    tags.value = [...tags.value, result.tag]
  }
}

function removeTag(tag: string): void {
  tags.value = tags.value.filter((existing) => existing !== tag)
  if (tagError.value) tagError.value = ''
}

function hintKey(): string {
  if (props.scopeMode === 'excerpt') return 'chat.saveNoteScopeExcerpt'
  if (props.scopeReason === 'notSubstring') return 'chat.saveNoteScopeNotSubstring'
  if (props.scopeReason === 'tooLong') return 'chat.saveNoteScopeTooLong'
  return 'chat.saveNoteScopeWhole'
}

function submit(): void {
  if (props.busy) return
  emit('submit', [...tags.value])
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t('chat.saveNoteTitle')"
    @update:open="(v) => !v && emit('update:open', v)"
  >
    <form class="space-y-4" data-testid="save-note-form" @submit.prevent="submit">
      <div class="space-y-1">
        <p
          class="text-13 font-medium"
          :class="scopeMode === 'excerpt' ? 'text-primary' : 'text-fg-secondary'"
          data-testid="save-note-scope"
        >
          {{ t(hintKey()) }}
        </p>
        <p
          class="line-clamp-2 whitespace-pre-wrap rounded-card border border-line bg-panel px-3 py-2 text-13 leading-5 text-fg-secondary"
          data-testid="save-note-preview"
        >
          {{ previewText }}
        </p>
      </div>

      <div class="space-y-1">
        <label for="save-note-tag-input" class="text-13 font-medium text-fg">
          {{ t('notes.tagLabel') }}
        </label>
        <div class="flex flex-wrap items-center gap-1.5 rounded-card border border-line bg-panel px-2 py-1.5">
          <span
            v-for="tag in tags"
            :key="tag"
            class="inline-flex items-center gap-1 rounded-control bg-primary-soft px-1.5 py-0.5 text-12 text-primary"
            :data-testid="`save-note-tag-${tag}`"
          >
            {{ tag }}
            <button
              type="button"
              class="outline-none focus-visible:ring-2 focus-visible:ring-primary/40"
              :aria-label="t('notes.tagRemove', { tag })"
              :data-testid="`save-note-tag-remove-${tag}`"
              @click="removeTag(tag)"
            >
              <Icon name="x" :size="12" />
            </button>
          </span>
          <input
            id="save-note-tag-input"
            v-model="tagInput"
            type="text"
            class="h-6 min-w-32 flex-1 bg-transparent text-13 text-fg outline-none placeholder:text-fg-placeholder"
            :placeholder="t('notes.tagPlaceholder')"
            :aria-label="t('notes.tagLabel')"
            maxlength="60"
            data-testid="save-note-tag-input"
            @keydown.enter.prevent="addTagFromInput"
          />
        </div>
        <p v-if="tagError" class="text-12 text-danger" data-testid="save-note-tag-error">
          {{ tagError }}
        </p>
      </div>

      <div class="flex justify-end gap-2">
        <Button variant="secondary" type="button" :disabled="busy" @click="emit('update:open', false)">
          {{ t('common.cancel') }}
        </Button>
        <Button type="submit" :loading="busy" data-testid="save-note-submit">
          {{ t('chat.saveNoteSubmit') }}
        </Button>
      </div>
    </form>
  </Dialog>
</template>
