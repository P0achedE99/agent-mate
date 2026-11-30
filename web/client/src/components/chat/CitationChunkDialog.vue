<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { Button } from '@/components/ui'
import { apiGetKnowledgeChunk, type KnowledgeChunkDetail } from '@/api/knowledge'
import type { Citation } from '@/api/conversations'

/**
 * 知识库引用的原文弹层：默认只展示引用自带的完整片段（不再发请求）；
 * 「查看上下文」按需调分块详情接口，带出相邻分块的上下文原文。
 * 403/404 或请求失败统一按「无权限或内容已不存在」显示中文说明。
 *
 * Esc 由外层 CitationList 的 document 监听统一消费（与图片预览同款），
 * 这里只保证弹层带 role="dialog"，让全局快捷键知道「有弹层打开」。
 */
const props = withDefaults(defineProps<{ citation: Citation | null; allowContext?: boolean }>(), {
  allowContext: true,
})

const emit = defineEmits<{ close: [] }>()

const { t } = useI18n()

const contextLoading = ref(false)
const contextDetail = ref<KnowledgeChunkDetail | null>(null)
const contextError = ref(false)

// 换引用或关闭时清掉上一次的上下文状态，避免旧内容串场
watch(
  () => props.citation,
  () => {
    contextDetail.value = null
    contextError.value = false
    contextLoading.value = false
  },
)

const canLoadContext = computed(
  () =>
    props.allowContext &&
    props.citation !== null &&
    props.citation.knowledgeBaseId !== null &&
    props.citation.chunkId !== null,
)

async function loadContext() {
  const citation = props.citation
  if (!citation?.knowledgeBaseId || !citation.chunkId || contextLoading.value) return
  contextLoading.value = true
  contextError.value = false
  try {
    contextDetail.value = await apiGetKnowledgeChunk(citation.knowledgeBaseId, citation.chunkId)
  } catch {
    // 403（无权限）/404（已删除）或网络失败，界面表现一致
    contextDetail.value = null
    contextError.value = true
  } finally {
    contextLoading.value = false
  }
}

/** 来源标注：页码与章节（章节只在分块详情里有） */
const sourceLabel = computed(() => {
  const detail = contextDetail.value
  const parts: string[] = []
  const page = detail?.page ?? props.citation?.pageNumber ?? null
  if (page !== null) parts.push(t('chat.citationPage', { page }))
  const section = detail?.section ?? null
  if (section) parts.push(section)
  return parts.join(' · ')
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="citation"
      class="fixed inset-0 z-[70] flex items-center justify-center bg-black/70 p-4 md:p-8"
      role="dialog"
      aria-modal="true"
      :aria-label="t('chat.citationDetailTitle')"
      data-testid="citation-dialog"
      @click="emit('close')"
    >
      <div
        class="flex max-h-full w-full max-w-xl flex-col gap-3 overflow-y-auto rounded-card border border-line bg-panel p-4 text-left shadow-e3"
        @click.stop
      >
        <div class="flex items-start justify-between gap-2">
          <h3 class="min-w-0 flex-1 text-14 font-medium leading-5 text-fg">
            {{ citation.title }}
          </h3>
          <button
            type="button"
            class="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
            :aria-label="t('common.cancel')"
            data-testid="citation-dialog-close"
            @click="emit('close')"
          >
            <Icon name="x" :size="16" />
          </button>
        </div>

        <p v-if="sourceLabel" class="text-12 text-fg-placeholder" data-testid="citation-source">
          {{ sourceLabel }}
        </p>

        <!-- 引用自带的完整片段，不再发请求 -->
        <p class="whitespace-pre-wrap text-13 leading-5 text-fg" data-testid="citation-snippet">
          {{ citation.snippet ?? '' }}
        </p>

        <!-- 上下文：匿名访客（公开分享页）不提供入口 -->
        <template v-if="canLoadContext">
          <div v-if="contextDetail" class="flex flex-col gap-2" data-testid="citation-context">
            <div v-if="contextDetail.contextBefore">
              <p class="mb-1 text-12 font-medium text-fg-placeholder">
                {{ t('chat.contextBefore') }}
              </p>
              <p class="whitespace-pre-wrap text-12 leading-5 text-fg-secondary">
                {{ contextDetail.contextBefore }}
              </p>
            </div>
            <div v-if="contextDetail.contextAfter">
              <p class="mb-1 text-12 font-medium text-fg-placeholder">
                {{ t('chat.contextAfter') }}
              </p>
              <p class="whitespace-pre-wrap text-12 leading-5 text-fg-secondary">
                {{ contextDetail.contextAfter }}
              </p>
            </div>
          </div>
          <template v-else>
            <Button
              size="sm"
              variant="secondary"
              class="self-start"
              :loading="contextLoading"
              data-testid="citation-context-button"
              @click="loadContext"
            >
              {{ t('chat.viewContext') }}
            </Button>
            <p
              v-if="contextError"
              class="text-12 leading-4 text-danger"
              data-testid="citation-context-error"
            >
              {{ t('chat.contextFailed') }}
            </p>
          </template>
        </template>
      </div>
    </div>
  </Teleport>
</template>
