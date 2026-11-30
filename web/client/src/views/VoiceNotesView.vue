<script setup lang="ts">
/**
 * 口述速记（V1–V3）：路由 /voice-notes 列表 + 录制；/voice-notes/:noteId 详情。
 * 详情与列表共用本组件：详情是独立路由（可直接从命令面板/分享链接进入、
 * 刷新不丢位置），组件内部按路由参数切换两种模式。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Select, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiCreateVoiceNoteFromText,
  apiListVoiceNotes,
  type VoiceNoteItem,
  type VoiceNoteSource,
  type VoiceNoteStatus,
} from '@/api/voiceNotes'
import type { AudioDevice } from '@/lib/audio'
import VoiceRecorderPanel from '@/components/voicenote/VoiceRecorderPanel.vue'
import VoiceNoteDetail from '@/components/voicenote/VoiceNoteDetail.vue'
import TextNoteDialog from '@/components/voicenote/TextNoteDialog.vue'
import { formatDateTime } from '@/lib/datetime'
import { formatDurationMs } from '@/components/voicenote/format'

const PAGE_SIZE = 20

/** 设备工厂透传给录音面板（测试注入假设备；真实环境走缺省麦克风） */
const props = defineProps<{
  deviceFactory?: () => AudioDevice
}>()

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

/** 详情模式：路由里有 noteId 时展示单篇 */
const noteId = computed(() => (typeof route.params.noteId === 'string' ? route.params.noteId : ''))

// ---- 列表状态 ----
const items = ref<VoiceNoteItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)

const searchInput = ref('')
const search = ref('')
const statusFilter = ref<VoiceNoteStatus | 'all'>('all')
/** 来源筛选：契约没有服务端参数，对当前页结果做本地过滤 */
const sourceFilter = ref<VoiceNoteSource | 'all'>('all')
let searchTimer: ReturnType<typeof setTimeout> | null = null

const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))

const statusOptions = computed(() => [
  { value: 'all', label: t('voiceNote.status.all') },
  { value: 'pending', label: t('voiceNote.status.pending') },
  { value: 'transcribing', label: t('voiceNote.status.transcribing') },
  { value: 'ready', label: t('voiceNote.status.ready') },
  { value: 'failed', label: t('voiceNote.status.failed') },
])

const sourceOptions = computed(() => [
  { value: 'all', label: t('voiceNote.source.all') },
  { value: 'audio', label: t('voiceNote.source.audio') },
  { value: 'text', label: t('voiceNote.source.text') },
])

/** 来源筛选后的当前页条目；全部时原样返回（引用不变，避免多余重渲染） */
const visibleItems = computed(() => {
  if (sourceFilter.value === 'all') return items.value
  return items.value.filter((item) => item.source === sourceFilter.value)
})

function statusBadgeVariant(status: VoiceNoteStatus): 'primary' | 'warning' | 'danger' {
  if (status === 'ready') return 'primary'
  if (status === 'failed') return 'danger'
  return 'warning'
}

function errorMessage(e: unknown): string {
  return e instanceof ApiError ? e.message : t('common.error')
}

// ---- 请求竞态守卫：防抖搜索/快速翻页时只认最新一次的结果（照 StatsView 的 loadSeq 写法） ----
let loadSeq = 0

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  try {
    const result = await apiListVoiceNotes({
      q: search.value || undefined,
      status: statusFilter.value === 'all' ? undefined : statusFilter.value,
      page: page.value,
      pageSize: PAGE_SIZE,
    })
    // 已有更新的请求在路上：丢弃过期结果，避免先发后至覆盖新数据
    if (seq !== loadSeq) return
    items.value = result.list
    total.value = result.total
    page.value = result.page
  } catch (e) {
    if (seq !== loadSeq) return
    listError.value = errorMessage(e)
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

function searchDebounced(value: string): void {
  searchInput.value = value
  if (searchTimer) clearTimeout(searchTimer)
  searchTimer = setTimeout(() => {
    search.value = value.trim()
    page.value = 1
    void load()
  }, 300)
}

function setStatusFilter(value: unknown): void {
  statusFilter.value = value as VoiceNoteStatus | 'all'
  page.value = 1
  void load()
}

function setSourceFilter(value: unknown): void {
  sourceFilter.value = value as VoiceNoteSource | 'all'
}

function goPage(next: number): void {
  if (next < 1 || next > totalPages.value || next === page.value) return
  page.value = next
  void load()
}

function openDetail(item: VoiceNoteItem): void {
  void router.push(`/voice-notes/${item.id}`)
}

function backToList(): void {
  void router.replace('/voice-notes')
}

function onCreated(note: VoiceNoteItem): void {
  toast.success(t('voiceNote.createdToast'))
  openDetail(note)
}

// ---- 写文字速记：弹层 → POST /voice-notes/from-text（创建即就绪） ----
const textNoteOpen = ref(false)
const textNoteBusy = ref(false)

async function submitTextNote(input: { title: string; text: string; tags: string[] }): Promise<void> {
  if (textNoteBusy.value) return
  textNoteBusy.value = true
  try {
    const note = await apiCreateVoiceNoteFromText({
      ...(input.title ? { title: input.title } : {}),
      text: input.text,
      ...(input.tags.length > 0 ? { tags: input.tags } : {}),
    })
    textNoteOpen.value = false
    toast.success(t('voiceNote.text.createdToast'))
    openDetail(note)
  } catch (e) {
    // 弹层保持打开：后端中文说明（正文为空 13307、标签不合法 13301 等）就地可读
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    textNoteBusy.value = false
  }
}

// 路由按 path 作 key（AppLayout 的 viewKey），列表/详情互切都是整组件重挂载，
// 模式切换不会发生在同一实例内：每次进列表模式从 onMounted 拉一次即可，
// 不需要监听路由变化（那些 watcher 在生产中不会执行）
onMounted(() => {
  if (!noteId.value) void load()
})

// 卸载时清掉搜索防抖定时器：防止重挂载后的旧实例在 300ms 后再发一次过期请求
onBeforeUnmount(() => {
  if (searchTimer) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
})
</script>

<template>
  <!-- 详情模式 -->
  <VoiceNoteDetail
    v-if="noteId"
    :key="noteId"
    :note-id="noteId"
    @back="backToList"
    @deleted="backToList"
  />

  <!-- 列表模式 -->
  <div v-else class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="voice-notes-view">
    <div class="flex items-start justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('voiceNote.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('voiceNote.subtitle') }}</p>
      </div>
      <!-- 写文字速记：不打录音也能记一条 -->
      <Button variant="secondary" data-testid="text-note-open" @click="textNoteOpen = true">
        <Icon name="pencil" :size="16" />
        {{ t('voiceNote.text.open') }}
      </Button>
    </div>

    <!-- 录制（V1/V2）：成功创建后进入详情页看转写进度 -->
    <VoiceRecorderPanel :device-factory="props.deviceFactory" @created="onCreated" />

    <!-- 筛选：搜索 + 状态 -->
    <Card class="flex flex-wrap items-center gap-3 p-4">
      <div class="relative min-w-40 flex-1">
        <Icon
          name="search"
          :size="14"
          class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-placeholder"
        />
        <input
          v-model="searchInput"
          type="search"
          class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-3 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
          :placeholder="t('voiceNote.searchPlaceholder')"
          :aria-label="t('voiceNote.searchLabel')"
          data-testid="voice-notes-search"
          maxlength="100"
          @input="searchDebounced(($event.target as HTMLInputElement).value)"
        />
      </div>
      <div class="w-44">
        <Select
          :model-value="statusFilter"
          :items="statusOptions"
          :aria-label="t('voiceNote.filterStatus')"
          data-testid="voice-notes-filter-status"
          @update:model-value="setStatusFilter"
        />
      </div>
      <div class="w-36">
        <Select
          :model-value="sourceFilter"
          :items="sourceOptions"
          :aria-label="t('voiceNote.filterSource')"
          data-testid="voice-notes-filter-source"
          @update:model-value="setSourceFilter"
        />
      </div>
    </Card>

    <!-- 三态：加载 / 失败重试 / 空态 -->
    <div v-if="loading" class="space-y-2" data-testid="voice-notes-loading">
      <Skeleton v-for="i in 4" :key="i" class="h-16 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="voice-notes-error">
      <Button variant="secondary" size="sm" data-testid="voice-notes-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <template v-else-if="visibleItems.length > 0">
      <ul class="space-y-2" data-testid="voice-notes-list">
        <li
          v-for="item in visibleItems"
          :key="item.id"
          class="cursor-pointer transition-colors duration-150 [&>div]:hover:bg-panel-secondary"
          :data-testid="`voice-note-item-${item.id}`"
          @click="openDetail(item)"
        >
          <Card class="p-4">
            <div class="flex items-start gap-3">
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <p class="min-w-0 truncate text-14 font-medium text-fg">
                    {{ item.title || item.text.split('\n')[0] || t('voiceNote.fallbackTitle') }}
                  </p>
                  <!-- 文字速记：来源徽标（录音速记不标，避免噪音） -->
                  <Badge
                    v-if="item.source === 'text'"
                    variant="neutral"
                    :data-testid="`voice-note-source-${item.id}`"
                  >
                    {{ t('voiceNote.sourceBadge') }}
                  </Badge>
                  <Badge :variant="statusBadgeVariant(item.status)">
                    {{ t(`voiceNote.status.${item.status}`) }}
                  </Badge>
                  <Badge v-if="item.hasMinutes" variant="neutral" :data-testid="`voice-note-minutes-${item.id}`">
                    {{ t('voiceNote.hasMinutesBadge') }}
                  </Badge>
                </div>
                <p
                  v-if="item.status === 'failed'"
                  class="mt-1 truncate text-12 text-danger"
                >
                  {{ item.errorMessage || t('common.error') }}
                </p>
                <div class="mt-1.5 flex flex-wrap gap-1.5">
                  <Badge v-for="tag in item.tags" :key="tag" variant="neutral">#{{ tag }}</Badge>
                </div>
              </div>
              <div class="shrink-0 text-right text-12 text-fg-placeholder">
                <p v-if="item.source === 'audio'" class="text-13 text-fg-secondary">
                  {{ formatDurationMs(item.durationMs) }}
                </p>
                <p class="mt-1">{{ formatDateTime(item.createdAt) }}</p>
              </div>
              <Icon name="chevronRight" :size="16" class="mt-1 shrink-0 text-fg-placeholder" />
            </div>
          </Card>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('voiceNote.total', { count: total }) }}</span>
        <div class="flex items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            :disabled="page <= 1"
            data-testid="voice-notes-prev"
            @click="goPage(page - 1)"
          >
            {{ t('voiceNote.prevPage') }}
          </Button>
          <span>{{ page }} / {{ totalPages }}</span>
          <Button
            variant="secondary"
            size="sm"
            :disabled="page >= totalPages"
            data-testid="voice-notes-next"
            @click="goPage(page + 1)"
          >
            {{ t('voiceNote.nextPage') }}
          </Button>
        </div>
      </div>
    </template>

    <Card v-else-if="items.length === 0" class="space-y-3 p-6 text-center" data-testid="voice-notes-empty">
      <Icon name="mic" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('voiceNote.emptyTitle') }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">{{ t('voiceNote.emptyBody') }}</p>
    </Card>

    <!-- 本页有数据但来源筛选后为空（筛选是对当前页的本地过滤） -->
    <p
      v-else
      class="py-6 text-center text-13 text-fg-secondary"
      data-testid="voice-notes-source-empty"
    >
      {{ t('voiceNote.sourceEmpty') }}
    </p>

    <!-- 写文字速记：标题 / 正文 / 标签 → POST /voice-notes/from-text -->
    <TextNoteDialog
      :open="textNoteOpen"
      :busy="textNoteBusy"
      @update:open="textNoteOpen = $event"
      @submit="submitTextNote"
    />
  </div>
</template>
