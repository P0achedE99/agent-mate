<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Card, Input, Label, Skeleton, Switch } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import ChunkContextView from './ChunkContextView.vue'
import { ApiError } from '@/api/client'
import { apiGetKnowledgeChunk, apiSearchKnowledgeBase, type KnowledgeSearchHit } from '@/api/knowledge'

/**
 * 检索测试面板：问题 + top_k（1–50，默认 8）+ 是否重排 → 命中列表
 * （综合分 / 向量分 / 重排分 / 文档标题 / 页码与标题 / 内容摘要）。
 * 点击一条拉取分块详情展示三段上下文。
 */
const props = defineProps<{ kbId: string; defaultRerank: boolean }>()

const { t } = useI18n()

const form = reactive({ query: '', topK: 8, rerank: props.defaultRerank })
const error = ref<string | null>(null)
const searching = ref(false)
const searched = ref(false)
const hits = ref<KnowledgeSearchHit[]>([])

const detail = ref<KnowledgeSearchHit | null>(null)
const detailContext = ref<{ before: string | null; after: string | null } | null>(null)
const detailLoading = ref(false)

const queryError = ref<string | null>(null)

// 检索与命中详情的请求序号：连续操作时晚到的旧响应不得覆盖新结果
let searchSeq = 0
let hitSeq = 0

function validate(): boolean {
  const query = form.query.trim()
  if (!query) {
    queryError.value = t('knowledge.search.errorQueryRequired')
    return false
  }
  if (query.length > 2000) {
    queryError.value = t('knowledge.search.errorQueryTooLong')
    return false
  }
  queryError.value = null
  return true
}

async function search() {
  if (searching.value || !validate()) return
  const seq = ++searchSeq
  searching.value = true
  error.value = null
  try {
    const result = await apiSearchKnowledgeBase(props.kbId, {
      query: form.query.trim(),
      topK: form.topK,
      rerank: form.rerank,
    })
    if (seq !== searchSeq) return
    hits.value = result
    searched.value = true
    detail.value = null
    detailContext.value = null
  } catch (e) {
    if (seq !== searchSeq) return
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    if (seq === searchSeq) searching.value = false
  }
}

function toInt(value: string, fallback: number): number {
  const parsed = Number(value)
  return Number.isFinite(parsed) ? Math.trunc(parsed) : fallback
}

const topKInvalid = ref(false)

function onTopKInput(value: string) {
  form.topK = toInt(value, 0)
  topKInvalid.value = form.topK < 1 || form.topK > 50
}

function formatScore(value: number | null): string {
  return value === null ? '—' : value.toFixed(4)
}

async function openHit(hit: KnowledgeSearchHit) {
  const seq = ++hitSeq
  detail.value = hit
  detailContext.value = null
  detailLoading.value = true
  try {
    const chunk = await apiGetKnowledgeChunk(props.kbId, hit.chunkId)
    if (seq !== hitSeq) return
    detailContext.value = { before: chunk.contextBefore, after: chunk.contextAfter }
  } catch {
    // 上下文拉不到不阻塞：只展示命中正文
    if (seq === hitSeq) detailContext.value = { before: null, after: null }
  } finally {
    if (seq === hitSeq) detailLoading.value = false
  }
}
</script>

<template>
  <div class="space-y-4" data-testid="kb-search-panel">
    <Card class="space-y-3 p-4">
      <div class="space-y-1.5">
        <Label for="kb-search-query">{{ t('knowledge.search.queryLabel') }}</Label>
        <Input
          id="kb-search-query"
          v-model="form.query"
          :placeholder="t('knowledge.search.queryPlaceholder')"
          :invalid="Boolean(queryError)"
          data-testid="kb-search-query"
          @keydown.enter="search"
        />
        <p v-if="queryError" class="text-12 text-danger" data-testid="kb-search-query-error">
          {{ queryError }}
        </p>
      </div>
      <div class="flex flex-wrap items-end gap-4">
        <div class="w-32 space-y-1.5">
          <Label for="kb-search-topk">{{ t('knowledge.search.topK') }}</Label>
          <Input
            id="kb-search-topk"
            :model-value="String(form.topK)"
            type="number"
            :min="1"
            :max="50"
            :invalid="topKInvalid"
            data-testid="kb-search-topk"
            @update:model-value="onTopKInput"
          />
        </div>
        <div class="flex items-center gap-2 pb-2">
          <Switch
            :model-value="form.rerank"
            :aria-label="t('knowledge.search.rerank')"
            data-testid="kb-search-rerank"
            @update:checked="(on: boolean) => (form.rerank = on)"
          />
          <span class="text-13 text-fg-secondary">{{ t('knowledge.search.rerank') }}</span>
        </div>
        <Button
          class="ml-auto"
          :loading="searching"
          :disabled="topKInvalid"
          data-testid="kb-search-submit"
          @click="search"
        >
          <Icon name="search" :size="16" />
          {{ t('knowledge.search.submit') }}
        </Button>
      </div>
    </Card>

    <Alert v-if="error" variant="danger" :title="error" />

    <template v-if="searching">
      <Skeleton v-for="i in 3" :key="i" class="h-20 w-full" />
    </template>

    <template v-else-if="searched">
      <!-- 分块上下文 -->
      <Card v-if="detail" class="space-y-3 p-4" data-testid="kb-search-detail">
        <div class="flex items-center justify-between gap-2">
          <p class="text-13 font-medium text-fg">
            {{ t('knowledge.search.hitFrom', { title: detail.documentTitle }) }}
            <template v-if="detail.page"> · {{ t('knowledge.chunks.page', { page: detail.page }) }}</template>
          </p>
          <Button variant="ghost" data-testid="kb-search-detail-close" @click="detail = null">
            {{ t('knowledge.search.backToHits') }}
          </Button>
        </div>
        <p v-if="detailLoading" class="text-13 text-fg-secondary">{{ t('common.loading') }}</p>
        <ChunkContextView
          v-else
          :context-before="detailContext?.before ?? null"
          :content="detail.content"
          :context-after="detailContext?.after ?? null"
        />
      </Card>

      <div v-else-if="hits.length === 0" class="py-8 text-center text-13 text-fg-secondary" data-testid="kb-search-empty">
        {{ t('knowledge.search.empty') }}
      </div>

      <ul v-else class="space-y-2" data-testid="kb-search-hits">
        <li v-for="hit in hits" :key="hit.chunkId">
          <button
            type="button"
            class="w-full rounded-card border border-line bg-panel p-3 text-left outline-none transition-colors duration-150 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
            :data-testid="`kb-search-hit-${hit.chunkId}`"
            @click="openHit(hit)"
          >
            <p class="flex flex-wrap items-center gap-x-3 gap-y-1 text-12">
              <span class="rounded-full bg-primary-soft px-2 py-0.5 font-semibold text-primary" data-testid="kb-search-score">
                {{ t('knowledge.search.score') }} {{ formatScore(hit.score) }}
              </span>
              <span class="text-fg-secondary">{{ t('knowledge.search.vectorScore') }} {{ formatScore(hit.vectorScore) }}</span>
              <span class="text-fg-secondary">{{ t('knowledge.search.rerankScore') }} {{ formatScore(hit.rerankScore) }}</span>
              <span class="text-fg-secondary">{{ hit.documentTitle }}</span>
              <span v-if="hit.page" class="text-fg-placeholder">{{ t('knowledge.chunks.page', { page: hit.page }) }}</span>
              <span v-if="hit.section" class="text-fg-placeholder">{{ hit.section }}</span>
            </p>
            <p class="mt-1.5 line-clamp-3 whitespace-pre-wrap text-13 leading-5 text-fg">
              {{ hit.content }}
            </p>
          </button>
        </li>
      </ul>
    </template>
  </div>
</template>
