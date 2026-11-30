<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Dialog, Skeleton } from '@/components/ui'
import ChunkContextView from './ChunkContextView.vue'
import { ApiError } from '@/api/client'
import {
  apiGetKnowledgeChunk,
  apiListKnowledgeDocumentChunks,
  type KnowledgeChunk,
  type KnowledgeChunkDetail,
  type KnowledgeDocument,
} from '@/api/knowledge'

/**
 * 分块查看器（对话框）：分页列出某文档的分块（序号、页码、所属标题、正文），
 * 点击一块拉取详情展示 上一块 / 本块 / 下一块 三段上下文。正文纯文本展示，
 * 保留换行，不当 Markdown 渲染。
 */
const props = defineProps<{
  open: boolean
  kbId: string
  doc: KnowledgeDocument | null
}>()

const emit = defineEmits<{ 'update:open': [boolean] }>()

const { t } = useI18n()

const PAGE_SIZE = 10

const chunks = ref<KnowledgeChunk[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(false)
const error = ref<string | null>(null)

const detail = ref<KnowledgeChunkDetail | null>(null)
const detailLoading = ref(false)
const detailError = ref<string | null>(null)

const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))

// 列表与详情的请求序号：快速翻页/连点分块时，晚到的旧响应不得覆盖新结果
let listSeq = 0
let detailSeq = 0

watch(
  () => props.open,
  (open) => {
    if (open) {
      page.value = 1
      detail.value = null
      detailError.value = null
      void load()
    }
  },
)

async function load() {
  if (!props.doc) return
  const seq = ++listSeq
  loading.value = true
  error.value = null
  try {
    const result = await apiListKnowledgeDocumentChunks(props.kbId, props.doc.id, {
      page: page.value,
      pageSize: PAGE_SIZE,
    })
    if (seq !== listSeq) return
    chunks.value = result.list
    total.value = result.total
  } catch (e) {
    if (seq !== listSeq) return
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    if (seq === listSeq) loading.value = false
  }
}

function goPage(next: number) {
  if (next < 1 || next > totalPages.value || next === page.value) return
  page.value = next
  void load()
}

async function openDetail(chunk: KnowledgeChunk) {
  const seq = ++detailSeq
  detailLoading.value = true
  detailError.value = null
  try {
    const result = await apiGetKnowledgeChunk(props.kbId, chunk.id)
    if (seq !== detailSeq) return
    detail.value = result
  } catch (e) {
    if (seq !== detailSeq) return
    detailError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    if (seq === detailSeq) detailLoading.value = false
  }
}

function backToList() {
  detail.value = null
  detailError.value = null
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t('knowledge.chunks.title', { title: doc?.title ?? '' })"
    :description="t('knowledge.chunks.description')"
    @update:open="(v) => emit('update:open', v)"
  >
    <!-- 三段上下文视图 -->
    <div v-if="detail">
      <Button
        variant="ghost"
        class="mb-3"
        data-testid="kb-chunks-back"
        @click="backToList"
      >
        {{ t('knowledge.chunks.backToList') }}
      </Button>
      <p class="mb-2 text-12 text-fg-secondary" data-testid="kb-chunk-detail-meta">
        {{ t('knowledge.chunks.chunkMeta', { index: detail.chunkIndex + 1 }) }}
        <template v-if="detail.page"> · {{ t('knowledge.chunks.page', { page: detail.page }) }}</template>
        <template v-if="detail.section"> · {{ detail.section }}</template>
      </p>
      <ChunkContextView
        :context-before="detail.contextBefore"
        :content="detail.content"
        :context-after="detail.contextAfter"
      />
    </div>

    <!-- 分块列表 -->
    <div v-else class="space-y-3">
      <Alert v-if="error" variant="danger" :title="error">
        <Button variant="secondary" @click="load">{{ t('common.retry') }}</Button>
      </Alert>
      <template v-else>
        <div v-if="loading" class="space-y-2">
          <Skeleton v-for="i in 3" :key="i" class="h-20 w-full" />
        </div>
        <p v-else-if="chunks.length === 0" class="py-6 text-center text-13 text-fg-secondary">
          {{ t('knowledge.chunks.empty') }}
        </p>
        <ul v-else class="space-y-2" data-testid="kb-chunk-list">
          <li v-for="chunk in chunks" :key="chunk.id">
            <button
              type="button"
              class="w-full rounded-card border border-line bg-panel p-3 text-left outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
              :data-testid="`kb-chunk-${chunk.id}`"
              @click="openDetail(chunk)"
            >
              <p class="mb-1 flex flex-wrap items-center gap-x-2 text-12 text-fg-secondary">
                <span class="font-medium text-fg">
                  {{ t('knowledge.chunks.chunkMeta', { index: chunk.chunkIndex + 1 }) }}
                </span>
                <span v-if="chunk.page">{{ t('knowledge.chunks.page', { page: chunk.page }) }}</span>
                <span v-if="chunk.section">{{ chunk.section }}</span>
                <span>{{ t('knowledge.chunks.tokens', { count: chunk.tokenCount }) }}</span>
              </p>
              <p class="line-clamp-3 whitespace-pre-wrap font-mono text-12 leading-5 text-fg-secondary">
                {{ chunk.content }}
              </p>
            </button>
          </li>
        </ul>

        <div
          v-if="totalPages > 1"
          class="flex items-center justify-between text-13 text-fg-secondary"
        >
          <span>{{ t('knowledge.chunks.total', { count: total }) }}</span>
          <div class="flex items-center gap-2">
            <Button
              variant="secondary"
              :disabled="page <= 1"
              data-testid="kb-chunks-prev"
              @click="goPage(page - 1)"
            >
              {{ t('knowledge.chunks.prevPage') }}
            </Button>
            <span>{{ page }} / {{ totalPages }}</span>
            <Button
              variant="secondary"
              :disabled="page >= totalPages"
              data-testid="kb-chunks-next"
              @click="goPage(page + 1)"
            >
              {{ t('knowledge.chunks.nextPage') }}
            </Button>
          </div>
        </div>
      </template>
      <Alert v-if="detailError" variant="danger" :title="detailError" />
      <p v-if="detailLoading" class="text-13 text-fg-secondary">{{ t('common.loading') }}</p>
    </div>
  </Dialog>
</template>
