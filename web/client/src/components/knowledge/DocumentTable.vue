<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Badge, Button } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import type { KnowledgeDocument, KnowledgeDocumentStatus } from '@/api/knowledge'

/**
 * 知识库文档表：标题、类型、状态（含阶段与进度条）、页数/分块数、OCR、
 * 更新时间与行操作。失败的行在标题下方展示 error_message。
 * 查看分块是只读操作，非所有者（共享库）同样可用；写操作仅所有者可见。
 * 文档行数据由父组件负责拉取与原地更新（同步事件 + 轮询兜底）。
 */
defineProps<{
  docs: KnowledgeDocument[]
  isOwner: boolean
}>()

const emit = defineEmits<{
  viewChunks: [KnowledgeDocument]
  rename: [KnowledgeDocument]
  reindex: [KnowledgeDocument]
  replace: [KnowledgeDocument]
  retry: [KnowledgeDocument]
  remove: [KnowledgeDocument]
}>()

const { t } = useI18n()

function statusVariant(status: KnowledgeDocumentStatus) {
  switch (status) {
    case 'ready':
      return 'success'
    case 'failed':
      return 'danger'
    case 'processing':
      return 'primary'
    default:
      return 'warning'
  }
}

function formatTime(value: string) {
  return new Date(value).toLocaleString()
}

function formatSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}
</script>

<template>
  <div class="overflow-x-auto" data-testid="kb-doc-table">
    <table class="w-full min-w-[720px] border-collapse text-13">
      <thead>
        <tr class="border-b border-line text-left text-12 text-fg-secondary">
          <th class="px-2 py-2 font-medium">{{ t('knowledge.doc.fieldTitle') }}</th>
          <th class="px-2 py-2 font-medium">{{ t('knowledge.doc.fieldKind') }}</th>
          <th class="px-2 py-2 font-medium">{{ t('knowledge.doc.fieldStatus') }}</th>
          <th class="px-2 py-2 font-medium">{{ t('knowledge.doc.fieldCounts') }}</th>
          <th class="px-2 py-2 font-medium">{{ t('knowledge.doc.fieldOcr') }}</th>
          <th class="px-2 py-2 font-medium">{{ t('knowledge.doc.fieldUpdatedAt') }}</th>
          <th class="px-2 py-2 font-medium">{{ t('knowledge.doc.fieldActions') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="doc in docs"
          :key="doc.id"
          class="border-b border-line/60 align-top"
          :data-testid="`kb-doc-row-${doc.id}`"
        >
          <td class="max-w-56 px-2 py-3">
            <p class="truncate font-medium text-fg" :title="doc.title">{{ doc.title }}</p>
            <p class="mt-0.5 truncate text-12 text-fg-placeholder" :title="doc.filename">
              {{ doc.filename }} · {{ formatSize(doc.sizeBytes) }}
            </p>
            <p
              v-if="doc.status === 'failed' && doc.errorMessage"
              class="mt-1 text-12 text-danger"
              :title="doc.errorMessage"
              data-testid="kb-doc-error"
            >
              {{ doc.errorMessage }}
            </p>
          </td>
          <td class="px-2 py-3">
            <Badge variant="neutral">{{ t(`knowledge.doc.kind.${doc.kind}`) }}</Badge>
          </td>
          <td class="min-w-36 px-2 py-3" :data-testid="`kb-doc-status-${doc.id}`">
            <Badge :variant="statusVariant(doc.status)">
              {{ t(`knowledge.doc.status.${doc.status}`) }}
            </Badge>
            <div
              v-if="doc.status === 'processing' || doc.status === 'pending'"
              class="mt-1.5"
              :data-testid="`kb-doc-progress-${doc.id}`"
            >
              <p v-if="doc.stage" class="text-12 text-fg-secondary">
                {{ t(`knowledge.doc.stage.${doc.stage}`) }}
              </p>
              <div
                class="h-1.5 w-24 overflow-hidden rounded-full bg-panel-secondary"
                role="progressbar"
                :aria-label="t('knowledge.doc.progressAria', { title: doc.title })"
                :aria-valuenow="doc.progress"
                :aria-valuemin="0"
                :aria-valuemax="100"
              >
                <div
                  class="h-full bg-primary transition-[width] duration-300"
                  :style="{ width: `${Math.min(100, Math.max(0, doc.progress))}%` }"
                />
              </div>
            </div>
          </td>
          <td class="whitespace-nowrap px-2 py-3 text-fg-secondary" :data-testid="`kb-doc-counts-${doc.id}`">
            {{ t('knowledge.doc.counts', { pages: doc.pageCount, chunks: doc.chunkCount }) }}
          </td>
          <td class="px-2 py-3">
            <Badge v-if="doc.ocrApplied" variant="primary">{{ t('knowledge.doc.ocrBadge') }}</Badge>
            <span v-else class="text-fg-placeholder">—</span>
          </td>
          <td class="whitespace-nowrap px-2 py-3 text-fg-secondary">
            {{ formatTime(doc.updatedAt) }}
          </td>
          <td class="px-2 py-3">
            <div class="flex items-center gap-0.5">
              <Button
                variant="ghost"
                size="sm"
                class="!size-10"
                :aria-label="t('knowledge.doc.viewChunks')"
                :title="t('knowledge.doc.viewChunks')"
                :data-testid="`kb-doc-chunks-${doc.id}`"
                @click="emit('viewChunks', doc)"
              >
                <Icon name="list" :size="15" />
              </Button>
              <!-- 写操作仍仅所有者可见；共享库的非所有者只有只读的查看分块 -->
              <template v-if="isOwner">
                <Button
                  variant="ghost"
                  size="sm"
                  class="!size-10"
                  :aria-label="t('knowledge.doc.rename')"
                  :title="t('knowledge.doc.rename')"
                  :data-testid="`kb-doc-rename-${doc.id}`"
                  @click="emit('rename', doc)"
                >
                  <Icon name="pencil" :size="15" />
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  class="!size-10"
                  :aria-label="t('knowledge.doc.reindex')"
                  :title="t('knowledge.doc.reindex')"
                  :data-testid="`kb-doc-reindex-${doc.id}`"
                  @click="emit('reindex', doc)"
                >
                  <Icon name="refresh" :size="15" />
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  class="!size-10"
                  :aria-label="t('knowledge.doc.replace')"
                  :title="t('knowledge.doc.replace')"
                  :data-testid="`kb-doc-replace-${doc.id}`"
                  @click="emit('replace', doc)"
                >
                  <Icon name="copy" :size="15" />
                </Button>
                <Button
                  v-if="doc.status === 'failed'"
                  variant="ghost"
                  size="sm"
                  class="!size-10"
                  :aria-label="t('knowledge.doc.retry')"
                  :title="t('knowledge.doc.retry')"
                  :data-testid="`kb-doc-retry-${doc.id}`"
                  @click="emit('retry', doc)"
                >
                  <Icon name="alertTriangle" :size="15" />
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  class="!size-10"
                  :aria-label="t('common.delete')"
                  :title="t('common.delete')"
                  :data-testid="`kb-doc-delete-${doc.id}`"
                  @click="emit('remove', doc)"
                >
                  <Icon name="trash" :size="15" />
                </Button>
              </template>
            </div>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
</template>
