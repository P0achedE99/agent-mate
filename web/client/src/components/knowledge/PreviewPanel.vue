<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Card, Label, Skeleton, Textarea } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import ChunkingFields from './ChunkingFields.vue'
import { ApiError } from '@/api/client'
import { apiUploadFile } from '@/api/files'
import {
  apiPreviewKnowledgeChunks,
  type ChunkingConfig,
  type KnowledgeChunk,
} from '@/api/knowledge'

/**
 * 分块预览面板：粘贴一段文字或选一个文件，用当前库的分块配置
 * （可在表单里临时改参数做对比）调用预览接口，按顺序展示分块。
 * 预览不落库。
 */
const props = defineProps<{
  kbId: string
  /** 当前库的分块配置，作为临时参数的初始值 */
  chunking: ChunkingConfig
}>()

const { t } = useI18n()

const mode = ref<'text' | 'file'>('text')
const text = ref('')
const fileInput = ref<HTMLInputElement | null>(null)
const fileName = ref('')
/** 选中的文件在上传成功前暂存；预览时才上传换 file_id */
let pickedFile: File | null = null
/** 已上传的 file_id 按文件缓存：同一个文件预览多次不再重复上传 */
const uploadedFileIds = new Map<File, string>()

// 用 ref 而不是 const reactive：v-model 赋值的是绑定本身（chunking = $event），
// 声明成 const 会触发编译器警告；ref 的 .value 赋值没有这个问题
const chunking = ref<ChunkingConfig>({ ...props.chunking })

const error = ref<string | null>(null)
const previewing = ref(false)
const previewed = ref(false)
const chunks = ref<KnowledgeChunk[]>([])

const sourceError = ref<string | null>(null)

function pickFile() {
  fileInput.value?.click()
}

function onFileChange(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0] ?? null
  pickedFile = file
  fileName.value = file?.name ?? ''
  input.value = ''
}

function switchMode(next: 'text' | 'file') {
  mode.value = next
  sourceError.value = null
}

// 预览请求序号：连点两次预览时，晚到的旧响应不得覆盖新结果
let previewSeq = 0

async function preview() {
  if (previewing.value) return
  error.value = null
  sourceError.value = null
  if (mode.value === 'text' && !text.value.trim()) {
    sourceError.value = t('knowledge.preview.errorTextRequired')
    return
  }
  if (mode.value === 'file' && !pickedFile) {
    sourceError.value = t('knowledge.preview.errorFileRequired')
    return
  }
  const seq = ++previewSeq
  previewing.value = true
  try {
    let fileId: string | undefined
    if (mode.value === 'file' && pickedFile) {
      // 预览用的文件同样要先以 document 用途上传换 file_id；同一文件复用缓存
      const cached = uploadedFileIds.get(pickedFile)
      if (cached) {
        fileId = cached
      } else {
        const meta = await apiUploadFile(pickedFile, 'document')
        uploadedFileIds.set(pickedFile, meta.id)
        fileId = meta.id
      }
    }
    const result = await apiPreviewKnowledgeChunks(props.kbId, {
      ...(mode.value === 'text' ? { text: text.value } : { fileId }),
      chunking: { ...chunking.value },
    })
    if (seq !== previewSeq) return
    chunks.value = result
    previewed.value = true
  } catch (e) {
    if (seq !== previewSeq) return
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    if (seq === previewSeq) previewing.value = false
  }
}
</script>

<template>
  <div class="space-y-4" data-testid="kb-preview-panel">
    <Card class="space-y-4 p-4">
      <!-- 来源：文字 / 文件 -->
      <div class="flex flex-wrap items-center gap-2">
        <Button
          :variant="mode === 'text' ? 'primary' : 'secondary'"
          data-testid="kb-preview-mode-text"
          @click="switchMode('text')"
        >
          {{ t('knowledge.preview.modeText') }}
        </Button>
        <Button
          :variant="mode === 'file' ? 'primary' : 'secondary'"
          data-testid="kb-preview-mode-file"
          @click="switchMode('file')"
        >
          {{ t('knowledge.preview.modeFile') }}
        </Button>
        <span v-if="fileName" class="text-13 text-fg-secondary" data-testid="kb-preview-file-name">
          {{ fileName }}
        </span>
      </div>

      <div v-if="mode === 'text'" class="space-y-1.5">
        <Label for="kb-preview-text">{{ t('knowledge.preview.textLabel') }}</Label>
        <Textarea
          id="kb-preview-text"
          v-model="text"
          :rows="6"
          :maxlength="100000"
          :placeholder="t('knowledge.preview.textPlaceholder')"
          data-testid="kb-preview-text"
        />
      </div>
      <input
        v-else
        ref="fileInput"
        type="file"
        class="hidden"
        accept=".pdf,.docx,.xlsx,.pptx,.txt,.md,.markdown,.html,.htm,.csv"
        :aria-label="t('knowledge.preview.modeFile')"
        data-testid="kb-preview-file-input"
        @change="onFileChange"
      />
      <Button v-if="mode === 'file'" variant="secondary" @click="pickFile">
        {{ t('knowledge.preview.pickFile') }}
      </Button>

      <fieldset class="space-y-3 border-t border-line pt-4">
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('knowledge.preview.paramsTitle') }}
        </legend>
        <ChunkingFields v-model="chunking" />
        <p class="text-12 text-fg-placeholder">{{ t('knowledge.preview.paramsHint') }}</p>
      </fieldset>

      <Alert v-if="sourceError" variant="danger" :title="sourceError" />
      <Button :loading="previewing" data-testid="kb-preview-submit" @click="preview">
        <Icon name="search" :size="16" />
        {{ t('knowledge.preview.submit') }}
      </Button>
    </Card>

    <Alert v-if="error" variant="danger" :title="error" />

    <template v-if="previewing">
      <Skeleton v-for="i in 3" :key="i" class="h-16 w-full" />
    </template>

    <template v-else-if="previewed">
      <p v-if="chunks.length === 0" class="py-6 text-center text-13 text-fg-secondary" data-testid="kb-preview-empty">
        {{ t('knowledge.preview.empty') }}
      </p>
      <p v-else class="text-13 text-fg-secondary" data-testid="kb-preview-count">
        {{ t('knowledge.preview.count', { count: chunks.length }) }}
      </p>
      <ul v-if="chunks.length > 0" class="space-y-2" data-testid="kb-preview-chunks">
        <li
          v-for="chunk in chunks"
          :key="chunk.chunkIndex"
          class="rounded-card border border-line bg-panel p-3"
        >
          <p class="mb-1 flex flex-wrap items-center gap-x-2 text-12 text-fg-secondary">
            <span class="font-medium text-fg">
              {{ t('knowledge.chunks.chunkMeta', { index: chunk.chunkIndex + 1 }) }}
            </span>
            <span v-if="chunk.page">{{ t('knowledge.chunks.page', { page: chunk.page }) }}</span>
            <span v-if="chunk.section">{{ chunk.section }}</span>
          </p>
          <p class="whitespace-pre-wrap font-mono text-12 leading-5 text-fg-secondary">
            {{ chunk.content }}
          </p>
        </li>
      </ul>
    </template>
  </div>
</template>
