<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Select, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiListKnowledgeBases,
  apiReindexKnowledgeBase,
  type KnowledgeBase,
  type StatusCounts,
} from '@/api/knowledge'
import KnowledgeFormDialog from '@/components/knowledge/KnowledgeFormDialog.vue'
import KnowledgeDeleteDialog from '@/components/knowledge/KnowledgeDeleteDialog.vue'
import { useEmbeddingOptions } from '@/components/knowledge/use-embedding-options'

/**
 * 知识库列表（M2A）：范围筛选（全部/我的/共享）+ 名称搜索 + 卡片列表。
 * 所有者可打开、设置、重新索引全部、删除（409 时给级联删除）；
 * 新建对话框含向量渠道与分块配置。筛选与页码写进 URL 查询参数。
 */
const { t } = useI18n()
const route = useRoute()
const router = useRouter()

const PAGE_SIZE = 20

// ---- URL 查询参数（scope / q / page，刷新后保持） ----
const scope = computed(() => {
  const value = route.query.scope
  return value === 'mine' || value === 'shared' ? value : 'all'
})
const q = computed(() => (typeof route.query.q === 'string' ? route.query.q : ''))
const page = computed(() => {
  const parsed = Number(route.query.page)
  return Number.isInteger(parsed) && parsed > 0 ? parsed : 1
})

const searchInput = ref(q.value)
let searchTimer: ReturnType<typeof setTimeout> | null = null

function updateQuery(part: Record<string, string | undefined>) {
  const next: Record<string, string> = {}
  const merged = { scope: scope.value, q: q.value, page: String(page.value), ...part }
  if (merged.scope !== 'all') next.scope = merged.scope
  if (merged.q) next.q = merged.q
  if (merged.page !== '1') next.page = merged.page
  void router.replace({ query: next })
}

function onSearchInput(value: string) {
  searchInput.value = value
  if (searchTimer) clearTimeout(searchTimer)
  searchTimer = setTimeout(() => {
    updateQuery({ q: value.trim() || undefined, page: undefined })
  }, 300)
}

function setScope(value: unknown) {
  updateQuery({ scope: value === 'all' ? undefined : String(value), page: undefined })
}

/** 清除全部筛选条件，回到默认列表 */
function clearFilters() {
  updateQuery({ scope: undefined, q: undefined, page: undefined })
}

// ---- 列表 ----
const items = ref<KnowledgeBase[]>([])
const total = ref(0)
const loading = ref(true)
const listError = ref<string | null>(null)

const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))

/** 列表请求序号：快速连续切换筛选时，晚到的旧响应不得覆盖新结果 */
let listSeq = 0

async function load() {
  const seq = ++listSeq
  loading.value = true
  listError.value = null
  try {
    const result = await apiListKnowledgeBases({
      scope: scope.value,
      q: q.value || undefined,
      page: page.value,
      pageSize: PAGE_SIZE,
    })
    if (seq !== listSeq) return
    items.value = result.list
    total.value = result.total
    if (page.value > totalPages.value) updateQuery({ page: undefined })
  } catch (e) {
    if (seq !== listSeq) return
    listError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    if (seq === listSeq) loading.value = false
  }
}

watch(
  () => [scope.value, q.value, page.value],
  () => {
    searchInput.value = q.value
    void load()
  },
)

onMounted(() => {
  void load()
})

onUnmounted(() => {
  // 防抖定时器不清的话，输入后 300 毫秒内离开页面，定时器会触发
  // router.replace 把搜索词写到新页面的地址上
  if (searchTimer !== null) clearTimeout(searchTimer)
  searchTimer = null
})

// ---- 向量渠道选项（新建/设置对话框用） ----
const { embeddingProviders, providersError, reloadProviders } = useEmbeddingOptions()

// ---- 状态计数 ----
const STATUS_ORDER: Array<keyof StatusCounts> = ['pending', 'processing', 'ready', 'failed']

function countsOf(kb: KnowledgeBase): StatusCounts {
  return kb.documentStatusCounts
}

// ---- 新建 ----
const createOpen = ref(false)

// ---- 设置 ----
const settingsTarget = ref<KnowledgeBase | null>(null)

function onSaved() {
  void load()
}

// ---- 重新索引全部 ----
const reindexTarget = ref<KnowledgeBase | null>(null)
const reindexing = ref(false)

async function submitReindex() {
  const target = reindexTarget.value
  if (!target || reindexing.value) return
  reindexing.value = true
  try {
    const queued = await apiReindexKnowledgeBase(target.id)
    reindexTarget.value = null
    toast.success(t('knowledge.reindexQueuedToast', { count: queued }))
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    reindexing.value = false
  }
}

// ---- 删除 ----
const deleteTarget = ref<KnowledgeBase | null>(null)

function onDeleted() {
  void load()
}

function openKnowledgeBase(kb: KnowledgeBase) {
  void router.push({ name: 'knowledge-detail', params: { kbId: kb.id } })
}
</script>

<template>
  <div class="mx-auto w-full max-w-5xl space-y-5 px-4 py-6 md:px-6">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg" data-testid="kb-title">
          {{ t('knowledge.title') }}
        </h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('knowledge.subtitle') }}</p>
      </div>
      <Button data-testid="kb-create" @click="createOpen = true">
        <Icon name="plus" :size="16" />
        {{ t('knowledge.create') }}
      </Button>
    </div>

    <!-- 筛选 -->
    <Card class="flex flex-wrap items-center gap-3 p-4">
      <div class="w-40">
        <Select
          :model-value="scope"
          :items="['all', 'mine', 'shared'].map((s) => ({ value: s, label: t(`knowledge.scope.${s}`) }))"
          :aria-label="t('knowledge.filterScope')"
          data-testid="kb-scope"
          @update:model-value="setScope"
        />
      </div>
      <div class="relative min-w-40 flex-1">
        <Icon
          name="search"
          :size="14"
          class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-placeholder"
        />
        <input
          v-model="searchInput"
          type="search"
          maxlength="100"
          class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-3 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
          :placeholder="t('knowledge.searchPlaceholder')"
          :aria-label="t('knowledge.searchLabel')"
          data-testid="kb-search"
          @input="onSearchInput(($event.target as HTMLInputElement).value)"
        />
      </div>
    </Card>

    <!-- 列表 -->
    <div v-if="loading" class="space-y-2" data-testid="kb-loading">
      <Skeleton v-for="i in 3" :key="i" class="h-28 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="kb-error">
      <Button variant="secondary" @click="load">{{ t('common.retry') }}</Button>
    </Alert>

    <template v-else-if="items.length > 0">
      <ul class="grid gap-3 md:grid-cols-2" data-testid="kb-list">
        <li v-for="kb in items" :key="kb.id" :data-testid="`kb-card-${kb.id}`">
          <Card class="flex h-full flex-col gap-2 p-4">
            <div class="flex items-start gap-2">
              <Icon name="library" :size="18" class="mt-0.5 shrink-0 text-primary" />
              <div class="min-w-0 flex-1">
                <button
                  type="button"
                  class="block w-full truncate text-left text-15 font-semibold text-fg outline-none hover:text-primary focus-visible:ring-2 focus-visible:ring-primary/40"
                  :data-testid="`kb-open-${kb.id}`"
                  @click="openKnowledgeBase(kb)"
                >
                  {{ kb.name }}
                </button>
                <p class="mt-0.5 line-clamp-2 text-13 leading-5 text-fg-secondary">
                  {{ kb.description || t('knowledge.noDescription') }}
                </p>
              </div>
              <div class="flex shrink-0 flex-col items-end gap-1">
                <Badge :variant="kb.visibility === 'shared' ? 'primary' : 'neutral'">
                  {{ t(`knowledge.visibility.${kb.visibility}`) }}
                </Badge>
                <Badge v-if="kb.isOwner" variant="neutral">{{ t('knowledge.ownerBadge') }}</Badge>
              </div>
            </div>

            <!-- 文档状态计数：失败数大于 0 时高亮 -->
            <div class="flex flex-wrap gap-x-3 gap-y-1 text-12" data-testid="kb-status-counts">
              <span
                v-for="key in STATUS_ORDER"
                :key="key"
                class="inline-flex items-center gap-1"
                :class="key === 'failed' && countsOf(kb).failed > 0 ? 'font-semibold text-danger' : 'text-fg-secondary'"
                :data-testid="`kb-count-${key}`"
              >
                {{ t(`knowledge.statusCount.${key}`, { count: countsOf(kb)[key] }) }}
              </span>
            </div>

            <div class="flex flex-wrap gap-x-3 gap-y-1 text-12 text-fg-placeholder">
              <span>{{ t('knowledge.chunkCount', { count: kb.chunkCount }) }}</span>
              <span>
                {{ t('knowledge.embedding.shortLabel') }}
                {{ kb.embedding.model }}
              </span>
            </div>

            <div v-if="kb.isOwner" class="mt-auto flex items-center gap-1.5 pt-1">
              <Button
                variant="secondary"
                :data-testid="`kb-detail-${kb.id}`"
                @click="openKnowledgeBase(kb)"
              >
                {{ t('knowledge.open') }}
              </Button>
              <Button
                variant="ghost"
                :data-testid="`kb-settings-${kb.id}`"
                @click="settingsTarget = kb"
              >
                {{ t('knowledge.settings') }}
              </Button>
              <Button
                variant="ghost"
                :data-testid="`kb-reindex-${kb.id}`"
                @click="reindexTarget = kb"
              >
                {{ t('knowledge.reindexAll') }}
              </Button>
              <Button
                variant="ghost"
                :data-testid="`kb-delete-${kb.id}`"
                @click="deleteTarget = kb"
              >
                {{ t('common.delete') }}
              </Button>
            </div>
            <div v-else class="mt-auto pt-1">
              <Button
                variant="secondary"
                :data-testid="`kb-detail-${kb.id}`"
                @click="openKnowledgeBase(kb)"
              >
                {{ t('knowledge.open') }}
              </Button>
            </div>
          </Card>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('knowledge.total', { count: total }) }}</span>
        <div class="flex items-center gap-2">
          <Button
            variant="secondary"
            :disabled="page <= 1"
            data-testid="kb-prev"
            @click="updateQuery({ page: String(page - 1) })"
          >
            {{ t('knowledge.prevPage') }}
          </Button>
          <span>{{ page }} / {{ totalPages }}</span>
          <Button
            variant="secondary"
            :disabled="page >= totalPages"
            data-testid="kb-next"
            @click="updateQuery({ page: String(page + 1) })"
          >
            {{ t('knowledge.nextPage') }}
          </Button>
        </div>
      </div>
    </template>

    <!-- 空态区分「还没有知识库」与「筛选无结果」，后者提供一键清除 -->
    <Card v-else class="space-y-3 p-8 text-center" data-testid="kb-empty">
      <Icon name="library" :size="28" class="mx-auto text-fg-placeholder" />
      <template v-if="scope !== 'all' || q">
        <p class="text-14 font-medium text-fg" data-testid="kb-empty-filtered">
          {{ t('knowledge.emptyFilteredTitle') }}
        </p>
        <p class="mx-auto max-w-md text-13 leading-6 text-fg-secondary">
          {{ t('knowledge.emptyFilteredBody') }}
        </p>
        <Button variant="secondary" data-testid="kb-empty-clear" @click="clearFilters">
          {{ t('knowledge.clearFilters') }}
        </Button>
      </template>
      <template v-else>
        <p class="text-14 font-medium text-fg">{{ t('knowledge.emptyTitle') }}</p>
        <p class="mx-auto max-w-md text-13 leading-6 text-fg-secondary">{{ t('knowledge.emptyBody') }}</p>
        <Button data-testid="kb-empty-create" @click="createOpen = true">
          <Icon name="plus" :size="16" />
          {{ t('knowledge.create') }}
        </Button>
      </template>
    </Card>

    <!-- 新建 / 设置对话框 -->
    <KnowledgeFormDialog
      :open="createOpen || settingsTarget !== null"
      :kb="settingsTarget"
      :providers="embeddingProviders"
      :providers-error="providersError"
      @update:open="
        (v) => {
          if (!v) {
            createOpen = false
            settingsTarget = null
          }
        }
      "
      @saved="onSaved"
      @retry-providers="reloadProviders"
    />

    <!-- 重新索引全部确认 -->
    <Dialog
      :open="reindexTarget !== null"
      :title="t('knowledge.reindexConfirmTitle')"
      :description="t('knowledge.reindexConfirmBody', { name: reindexTarget?.name ?? '' })"
      @update:open="(v) => (v ? null : (reindexTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="reindexing" @click="reindexTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button :loading="reindexing" data-testid="kb-reindex-confirm" @click="submitReindex">
          {{ t('knowledge.reindexAll') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除（含 409 级联） -->
    <KnowledgeDeleteDialog
      :open="deleteTarget !== null"
      :kb-id="deleteTarget?.id ?? ''"
      :name="deleteTarget?.name ?? ''"
      @update:open="(v) => (v ? null : (deleteTarget = null))"
      @deleted="onDeleted"
    />
  </div>
</template>
