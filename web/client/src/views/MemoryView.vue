<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import {
  Alert,
  Badge,
  Button,
  Card,
  Dialog,
  Input,
  Select,
  Skeleton,
  Switch,
  Textarea,
} from '@/components/ui'
import { Icon, type IconName } from '@/components/icons/Icon'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'
import { ApiError } from '@/api/client'
import {
  apiClearMemories,
  apiCreateMemory,
  apiDeleteMemory,
  apiGetMemoryProfile,
  apiGetMemorySettings,
  apiGetMemorySource,
  apiListMemories,
  apiRegenerateMemoryProfile,
  apiUpdateMemory,
  apiUpdateMemoryProfile,
  apiUpdateMemorySettings,
  exportMemories,
  type MemoryItem,
  type MemoryListQuery,
  type MemoryStatus,
  type MemoryType,
  type UserProfile,
} from '@/api/memory'
import { apiListAgents, type Agent } from '@/api/agents'

/**
 * 长期记忆管理（E 节）：总开关、四类数量、列表（筛选/搜索/分页）、
 * 单条操作（置顶/编辑/禁用/删除）与全部清空、导出。
 */
const { t } = useI18n()

const PAGE_SIZE = 20
/** 后端 page_size 上限（分页参数校验拒绝更大的值） */
const MAX_PAGE_SIZE = 100
/** 「全部状态」合并展示的三种状态（契约 status 参数不支持「全部」取值，缺省只回生效中） */
const MERGED_STATUSES: MemoryStatus[] = ['active', 'disabled', 'archived']

const TYPES: MemoryType[] = ['profile', 'preference', 'ongoing', 'event']
const TYPE_ICON: Record<MemoryType, IconName> = {
  profile: 'user',
  preference: 'palette',
  ongoing: 'zap',
  event: 'bookmark',
}

// ---- 总开关与数量 ----
const settings = ref<{ enabled: boolean; counts: Record<string, number> } | null>(null)
const settingsBusy = ref(false)

// ---- 列表状态 ----
const items = ref<MemoryItem[]>([])
/** 「全部状态」合并视图的数据源（生效中 + 已禁用 + 已归档），客户端分页 */
const mergedItems = ref<MemoryItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)

/** 当前页展示的条目：合并视图客户端切片，其余直接用接口分页结果 */
const visibleItems = computed(() =>
  statusFilter.value === 'all'
    ? mergedItems.value.slice((page.value - 1) * PAGE_SIZE, page.value * PAGE_SIZE)
    : items.value,
)

const typeFilter = ref<MemoryType | 'all'>('all')
const statusFilter = ref<MemoryStatus | 'all'>('all')
const searchInput = ref('')
const search = ref('')
let searchTimer: ReturnType<typeof setTimeout> | null = null

const typeOptions = computed(() => [
  { value: 'all', label: t('memory.type.all') },
  ...TYPES.map((tp) => ({ value: tp, label: t(`memory.type.${tp}`) })),
])
const statusOptions = computed(() => [
  { value: 'all', label: t('memory.status.all') },
  { value: 'active', label: t('memory.status.active') },
  { value: 'disabled', label: t('memory.status.disabled') },
  { value: 'archived', label: t('memory.status.archived') },
])

const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))

const itemCountFor = (tp: MemoryType) => settings.value?.counts[tp] ?? 0

// ---- 新增 ----
/** 常驻新增表单的内容输入框；顶部「+ 新增记忆」点击后聚焦到这里 */
const createContentRef = ref<{ $el: HTMLInputElement } | null>(null)
const createForm = reactive({ type: 'preference' as MemoryType, content: '' })
const createError = ref<string | null>(null)
const creating = ref(false)

// ---- 编辑 ----
const editTarget = ref<MemoryItem | null>(null)
const editForm = reactive({ type: 'preference' as MemoryType, content: '' })
const editError = ref<string | null>(null)
const editing = ref(false)

// ---- 清空 ----
const clearOpen = ref(false)
const clearing = ref(false)

function errorMessage(e: unknown): string {
  return e instanceof ApiError ? e.message : t('common.error')
}

// ---- 记忆池（memory_scope）：全局池 + 本人的自建 isolated 智能体各一项 ----

const agents = ref<Agent[]>([])
/** null = 全局池；否则为 isolated 智能体 ID */
const activePool = ref<string | null>(null)

const pools = computed(() => [
  { id: null as string | null, label: t('memory.pool.global') },
  ...agents.value
    .filter((agent) => !agent.isBuiltin && agent.memoryScope === 'isolated')
    .map((agent) => ({ id: agent.id as string | null, label: agent.name })),
])

async function loadPools() {
  try {
    const page = await apiListAgents({ page: 1, pageSize: 100 })
    agents.value = page.list
  } catch {
    // 拉不到智能体清单就只留全局池，不影响记忆管理本身
    agents.value = []
  }
}

function switchPool(id: string | null) {
  if (activePool.value === id) return
  activePool.value = id
  page.value = 1
  void load()
}

/** 当前池的记忆查询参数：全局池不带 agent_id */
function poolQuery(): MemoryListQuery {
  return { agentId: activePool.value ?? undefined }
}

function searchDebounced(value: string) {
  searchInput.value = value
  if (searchTimer) clearTimeout(searchTimer)
  searchTimer = setTimeout(() => {
    search.value = value.trim()
    page.value = 1
    void load()
  }, 300)
}

async function load() {
  loading.value = true
  listError.value = null
  try {
    if (statusFilter.value === 'all') {
      // 契约的 status 参数没有「全部」取值（缺省只回生效中），这里分别拉取
      // 三种状态后合并：禁用一条后仍留在「全部状态」里，可原地重新启用。
      const parts = await Promise.all(
        MERGED_STATUSES.map((status) =>
          fetchAllPages({
            status,
            type: undefinedIfAll(typeFilter.value),
            q: search.value || undefined,
            ...poolQuery(),
          }),
        ),
      )
      mergedItems.value = sortMemories(parts.flat())
      total.value = mergedItems.value.length
      // 数据变少（如切换筛选）时把页码拉回有效范围
      if (page.value > totalPages.value) page.value = totalPages.value
    } else {
      const result = await apiListMemories({
        type: typeFilter.value === 'all' ? undefined : typeFilter.value,
        status: statusFilter.value,
        q: search.value || undefined,
        page: page.value,
        pageSize: PAGE_SIZE,
        ...poolQuery(),
      })
      items.value = sortMemories(result.list)
      total.value = result.total
      page.value = result.page
    }
  } catch (e) {
    listError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

/** 置顶在前，其余按更新时间倒序（接口顺序内客户端稳定排序） */
function sortMemories(list: MemoryItem[]): MemoryItem[] {
  return [...list].sort((a, b) => {
    if (a.pinned !== b.pinned) return a.pinned ? -1 : 1
    return a.updatedAt > b.updatedAt ? -1 : a.updatedAt < b.updatedAt ? 1 : 0
  })
}

function undefinedIfAll(value: MemoryType | 'all'): MemoryType | undefined {
  return value === 'all' ? undefined : value
}

/** 单一状态全量拉取（个人记忆量级小，通常一页；maxPages 只兜极端情况） */
async function fetchAllPages(query: MemoryListQuery, maxPages = 20): Promise<MemoryItem[]> {
  const out: MemoryItem[] = []
  for (let page = 1; ; page += 1) {
    const result = await apiListMemories({ ...query, page, pageSize: MAX_PAGE_SIZE })
    out.push(...result.list)
    if (out.length >= result.total || page >= maxPages) return out
  }
}

function setTypeFilter(value: unknown) {
  typeFilter.value = value as MemoryType | 'all'
  page.value = 1
  void load()
}

function setStatusFilter(value: unknown) {
  statusFilter.value = value as MemoryStatus | 'all'
  page.value = 1
  void load()
}

function goPage(next: number) {
  if (next < 1 || next > totalPages.value || next === page.value) return
  page.value = next
  void load()
}

// ---- 总开关 ----
onMounted(async () => {
  void loadPools()
  void loadProfile()
  try {
    settings.value = await apiGetMemorySettings()
  } catch {
    settings.value = {
      enabled: true,
      counts: { profile: 0, preference: 0, ongoing: 0, event: 0, total: 0 },
    }
  }
  await load()
})

async function toggleEnabled(on: boolean) {
  settingsBusy.value = true
  try {
    settings.value = await apiUpdateMemorySettings(on)
    toast.success(t(on ? 'memory.enabledToast' : 'memory.disabledToast'))
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    settingsBusy.value = false
  }
}

// ---- 新增 ----
/** 顶部「+ 新增记忆」与常驻表单功能重复：点击只聚焦到表单输入框，避免重复入口 */
function focusCreate() {
  createContentRef.value?.$el.focus()
}

async function submitCreate() {
  createError.value = null
  if (!createForm.content.trim()) {
    createError.value = t('memory.errorContentRequired')
    return
  }
  creating.value = true
  try {
    // 按当前池落位：全局池不带 agent_id；独立池带上（global 智能体带 ID 后端 422）
    await apiCreateMemory({
      type: createForm.type,
      content: createForm.content.trim(),
      agentId: activePool.value ?? undefined,
    })
    // 成功才清空输入：失败时保留原文，方便改完直接重试
    createForm.content = ''
    toast.success(t('memory.createdToast'))
    settings.value = await apiGetMemorySettings().catch(() => settings.value)
    page.value = 1
    await load()
  } catch (e) {
    // 422 硬拦截（密码/证件号/银行卡号等）：原样展示后端中文说明
    createError.value = errorMessage(e)
  } finally {
    creating.value = false
  }
}

// ---- 编辑 ----
function openEdit(item: MemoryItem) {
  editTarget.value = item
  editForm.type = item.type
  editForm.content = item.content
  editError.value = null
}

async function submitEdit() {
  const target = editTarget.value
  if (!target || editing.value) return
  editError.value = null
  if (!editForm.content.trim()) {
    editError.value = t('memory.errorContentRequired')
    return
  }
  editing.value = true
  try {
    await apiUpdateMemory(target.id, { content: editForm.content.trim(), type: editForm.type })
    editTarget.value = null
    toast.success(t('memory.updatedToast'))
    await load()
  } catch (e) {
    editError.value = errorMessage(e)
  } finally {
    editing.value = false
  }
}

// ---- 置顶 ----
async function togglePin(item: MemoryItem) {
  try {
    await apiUpdateMemory(item.id, { pinned: !item.pinned })
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

// ---- 禁用/启用 ----
async function toggleStatus(item: MemoryItem) {
  try {
    await apiUpdateMemory(item.id, {
      status: item.status === 'active' ? 'disabled' : 'active',
    })
    toast.success(t(item.status === 'active' ? 'memory.disabledToast' : 'memory.enabledToast'))
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

// ---- 删除 ----
const deleteTarget = ref<MemoryItem | null>(null)
const deleting = ref(false)

async function submitDelete() {
  const target = deleteTarget.value
  if (!target || deleting.value) return
  deleting.value = true
  try {
    await apiDeleteMemory(target.id)
    deleteTarget.value = null
    toast.success(t('memory.deletedToast'))
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    deleting.value = false
  }
}

// ---- 全部清空 ----
async function submitClear() {
  if (clearing.value) return
  clearing.value = true
  try {
    const deleted = await apiClearMemories()
    clearOpen.value = false
    toast.success(t('memory.clearedToast', { count: deleted }))
    settings.value = await apiGetMemorySettings().catch(() => settings.value)
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    clearing.value = false
  }
}

// ---- 导出 ----
const exporting = ref(false)
async function doExport() {
  exporting.value = true
  try {
    await exportMemories()
  } catch (e) {
    toast.error(e instanceof Error ? e.message : t('common.error'))
  } finally {
    exporting.value = false
  }
}

// ---- 用户画像：由记忆自动汇总的 Markdown，可手动修正、可重新生成 ----

const profile = ref<UserProfile | null>(null)
const profileLoading = ref(true)
/** 加载失败时整卡不渲染（与「还没有画像」的空态区分开） */
const profileLoaded = ref(false)
const profileEditOpen = ref(false)
const profileDraft = ref('')
const profileSaving = ref(false)
const profileError = ref<string | null>(null)
const profileRegenerating = ref(false)
/** 画像已被手动修改（409/11606）：确认强制覆盖后才重新生成 */
const profileForceOpen = ref(false)
const profileForcing = ref(false)

async function loadProfile() {
  profileLoading.value = true
  try {
    profile.value = await apiGetMemoryProfile()
    profileLoaded.value = true
  } catch {
    profile.value = null
    profileLoaded.value = false
  } finally {
    profileLoading.value = false
  }
}

const profileVisible = computed(() => profileLoading.value || profileLoaded.value)

function openProfileEdit() {
  profileDraft.value = profile.value?.content ?? ''
  profileError.value = null
  profileEditOpen.value = true
}

async function saveProfile() {
  if (profileSaving.value) return
  profileSaving.value = true
  profileError.value = null
  try {
    profile.value = await apiUpdateMemoryProfile(profileDraft.value)
    profileEditOpen.value = false
    toast.success(t('memory.profile.savedToast'))
  } catch (e) {
    // 422（超长/硬拦截）等后端中文说明就地展示
    profileError.value = errorMessage(e)
  } finally {
    profileSaving.value = false
  }
}

/** 重新生成：画像已被手动修改（409/11606）时先弹确认，带 force 才覆盖 */
async function regenerateProfile(force = false) {
  if (profileRegenerating.value || profileForcing.value) return
  profileRegenerating.value = true
  try {
    profile.value = await apiRegenerateMemoryProfile(force)
    toast.success(t('memory.profile.regeneratedToast'))
  } catch (e) {
    if (e instanceof ApiError && e.status === 409 && e.code === '11606') {
      profileForceOpen.value = true
    } else {
      toast.error(errorMessage(e))
    }
  } finally {
    profileRegenerating.value = false
  }
}

async function forceRegenerate() {
  if (profileForcing.value) return
  profileForcing.value = true
  try {
    profile.value = await apiRegenerateMemoryProfile(true)
    profileForceOpen.value = false
    toast.success(t('memory.profile.regeneratedToast'))
  } catch (e) {
    profileForceOpen.value = false
    toast.error(errorMessage(e))
  } finally {
    profileForcing.value = false
  }
}
// ---- 来源（可点进来源会话；会话已删除显示占位） ----
const sourceViews = reactive<Record<string, string>>({})
const sourceLoading = ref<string | null>(null)

/** 点击「查看来源」：拉取来源信息；会话已删除时显示占位文案 */
async function showSource(item: MemoryItem) {
  if (sourceLoading.value) return
  if (!item.sourceConversationId) {
    sourceViews[item.id] = t('memory.sourceDeleted')
    return
  }
  sourceLoading.value = item.id
  try {
    const src = await apiGetMemorySource(item.id)
    sourceViews[item.id] = src.conversationDeleted
      ? t('memory.sourceDeleted')
      : `${t('memory.sourceFrom', { title: src.conversationTitle || t('memory.sourceDeleted') })}：${src.snippet || t('memory.sourceNoSnippet')}`
  } catch (e) {
    sourceViews[item.id] = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    sourceLoading.value = null
  }
}
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('memory.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('memory.subtitle') }}</p>
      </div>
      <div class="flex shrink-0 gap-2">
        <Button
          variant="secondary"
          size="sm"
          :loading="exporting"
          data-testid="memory-export"
          @click="doExport"
        >
          {{ t('memory.export') }}
        </Button>
        <Button data-testid="memory-create" @click="focusCreate">
          <Icon name="plus" :size="16" />
          {{ t('memory.add') }}
        </Button>
      </div>
    </div>

    <!-- 用户画像：由记忆自动汇总，可手动修正；加载失败整卡不渲染 -->
    <Card v-if="profileVisible" class="p-4" data-testid="memory-profile">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="min-w-0">
          <p class="text-14 font-medium text-fg">{{ t('memory.profile.title') }}</p>
          <p class="mt-0.5 text-12 text-fg-secondary">{{ t('memory.profile.subtitle') }}</p>
        </div>
        <div class="flex shrink-0 gap-2">
          <Button
            variant="secondary"
            size="sm"
            data-testid="memory-profile-edit"
            @click="openProfileEdit"
          >
            {{ t('common.edit') }}
          </Button>
          <Button
            variant="secondary"
            size="sm"
            :loading="profileRegenerating"
            data-testid="memory-profile-regenerate"
            @click="regenerateProfile(false)"
          >
            {{ t('memory.profile.regenerate') }}
          </Button>
        </div>
      </div>

      <!-- 就地编辑 -->
      <div v-if="profileEditOpen" class="mt-3 space-y-2">
        <Alert
          v-if="profileError"
          variant="danger"
          :title="profileError"
          data-testid="memory-profile-error"
        />
        <Textarea
          v-model="profileDraft"
          :rows="6"
          :maxlength="4000"
          :aria-label="t('memory.profile.title')"
          data-testid="memory-profile-input"
        />
        <div class="flex justify-end gap-2">
          <Button
            variant="ghost"
            size="sm"
            :disabled="profileSaving"
            data-testid="memory-profile-cancel"
            @click="profileEditOpen = false"
          >
            {{ t('common.cancel') }}
          </Button>
          <Button
            size="sm"
            :loading="profileSaving"
            data-testid="memory-profile-save"
            @click="saveProfile"
          >
            {{ t('common.save') }}
          </Button>
        </div>
      </div>

      <template v-else>
        <Skeleton v-if="profileLoading" class="mt-3 h-20 w-full" />
        <div
          v-else-if="profile && profile.content"
          class="mt-3"
          data-testid="memory-profile-content"
        >
          <MarkdownContent :text="profile.content" />
        </div>
        <p
          v-else
          class="mt-3 text-13 text-fg-secondary"
          data-testid="memory-profile-empty"
        >
          {{ t('memory.profile.empty') }}
        </p>
      </template>
    </Card>

    <!-- 总开关 + 数量 -->
    <Card class="p-4" data-testid="memory-settings">
      <div class="flex items-center justify-between gap-4">
        <div class="min-w-0">
          <p class="text-14 font-medium text-fg" data-testid="memory-enabled-label">
            {{ t('memory.enabledLabel') }}
          </p>
          <p class="mt-1 text-13 text-fg-secondary">{{ t('memory.enabledHint') }}</p>
        </div>
        <Switch
          :model-value="settings?.enabled ?? true"
          :aria-label="t('memory.enabledLabel')"
          data-testid="memory-enabled-switch"
          @update:checked="(on: boolean) => toggleEnabled(on)"
        />
      </div>
      <div class="mt-4 grid grid-cols-2 gap-2 sm:grid-cols-4">
        <div
          v-for="tp in TYPES"
          :key="tp"
          class="flex items-center gap-2 rounded-card border border-line bg-panel px-3 py-2"
          :data-testid="`memory-count-${tp}`"
        >
          <Icon :name="TYPE_ICON[tp]" :size="15" class="text-fg-secondary" />
          <span class="text-13 text-fg-secondary">{{ t(`memory.type.${tp}`) }}</span>
          <span class="ml-auto text-15 font-semibold text-fg">{{ itemCountFor(tp) }}</span>
        </div>
      </div>
    </Card>

    <!-- 新增记忆 -->
    <Card class="p-4">
      <fieldset class="space-y-3" :aria-label="t('memory.add')">
        <legend class="text-13 font-medium text-fg-secondary">{{ t('memory.add') }}</legend>
        <div class="grid gap-3 sm:grid-cols-[160px_1fr]">
          <Select
            :model-value="createForm.type"
            :items="TYPES.map((tp) => ({ value: tp, label: t(`memory.type.${tp}`) }))"
            :aria-label="t('memory.fieldType')"
            data-testid="memory-create-type"
            @update:model-value="(v) => (createForm.type = v as MemoryType)"
          />
          <Input
            ref="createContentRef"
            v-model="createForm.content"
            :maxlength="500"
            :placeholder="t('memory.contentPlaceholder')"
            :aria-label="t('memory.fieldContent')"
            data-testid="memory-create-content"
            @keydown.enter.prevent="submitCreate"
          />
        </div>
        <Alert
          v-if="createError"
          variant="danger"
          :title="createError"
          data-testid="memory-create-error"
        />
        <Button
          variant="secondary"
          size="sm"
          :loading="creating"
          data-testid="memory-create-submit"
          @click="submitCreate"
        >
          {{ t('memory.addSubmit') }}
        </Button>
      </fieldset>
    </Card>

    <!-- 筛选 -->
    <Card class="flex flex-wrap items-center gap-3 p-4">
      <!-- 记忆池：全局 + 本人的自建 isolated 智能体 -->
      <div class="flex w-full flex-wrap items-center gap-2" data-testid="memory-pool">
        <span class="text-13 font-medium text-fg-secondary">{{ t('memory.pool.label') }}</span>
        <div class="flex flex-wrap gap-1">
          <Button
            v-for="pool in pools"
            :key="pool.id ?? 'global'"
            size="sm"
            variant="secondary"
            :class="activePool === pool.id ? 'border-primary text-primary' : ''"
            :aria-pressed="activePool === pool.id"
            :data-testid="`memory-pool-${pool.id ?? 'global'}`"
            @click="switchPool(pool.id)"
          >
            {{ pool.label }}
          </Button>
        </div>
      </div>
      <div class="w-44">
        <Select
          :model-value="typeFilter"
          :items="typeOptions"
          :aria-label="t('memory.filterType')"
          data-testid="memory-filter-type"
          @update:model-value="setTypeFilter"
        />
      </div>
      <div class="w-44">
        <Select
          :model-value="statusFilter"
          :items="statusOptions"
          :aria-label="t('memory.filterStatus')"
          data-testid="memory-filter-status"
          @update:model-value="setStatusFilter"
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
          class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-3 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
          :placeholder="t('memory.searchPlaceholder')"
          :aria-label="t('memory.searchLabel')"
          data-testid="memory-search"
          @input="searchDebounced(($event.target as HTMLInputElement).value)"
        />
      </div>
      <Button variant="ghost" size="sm" data-testid="memory-clear" @click="clearOpen = true">
        {{ t('memory.clearAll') }}
      </Button>
    </Card>

    <!-- 列表 -->
    <div v-if="loading" class="space-y-2">
      <Skeleton v-for="i in 4" :key="i" class="h-16 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError">
      <Button variant="secondary" size="sm" @click="load">{{ t('common.retry') }}</Button>
    </Alert>

    <template v-else-if="visibleItems.length > 0">
      <ul class="space-y-2" data-testid="memory-list">
        <li v-for="item in visibleItems" :key="item.id" :data-testid="`memory-item-${item.id}`">
          <Card class="flex items-start gap-3 p-4">
            <Icon
              v-if="item.pinned"
              name="pin"
              :size="16"
              class="mt-0.5 shrink-0 text-primary"
              :aria-label="t('memory.pinnedBadge')"
            />
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-1.5">
                <Badge variant="primary">{{ t(`memory.type.${item.type}`) }}</Badge>
                <Badge v-if="item.sensitive" variant="warning">{{
                  t('memory.sensitiveBadge')
                }}</Badge>
                <Badge v-if="item.explicit" variant="neutral">{{
                  t('memory.explicitBadge')
                }}</Badge>
                <Badge v-if="item.status === 'disabled'" variant="danger">{{
                  t('memory.status.disabled')
                }}</Badge>
                <Badge v-else-if="item.status === 'archived'" variant="neutral">{{
                  t('memory.status.archived')
                }}</Badge>
              </div>
              <p class="mt-1.5 text-14 leading-5 text-fg">{{ item.content }}</p>
              <p class="mt-1 text-12 text-fg-placeholder">
                {{ t('memory.updatedAt') }} {{ new Date(item.updatedAt).toLocaleString() }}
              </p>
              <!-- 来源：可点进来源会话；会话已删除显示占位 -->
              <button
                v-if="item.sourceConversationId"
                type="button"
                class="mt-1 inline-flex items-center gap-1 text-12 text-link outline-none hover:underline focus-visible:ring-2 focus-visible:ring-primary/40"
                :data-testid="`memory-source-${item.id}`"
                @click="showSource(item)"
              >
                <Icon name="message" :size="12" />
                {{ t('memory.source') }}
              </button>
              <p v-if="sourceLoading === item.id" class="mt-1 text-12 text-fg-placeholder">
                {{ t('common.loading') }}
              </p>
              <p
                v-if="sourceViews[item.id]"
                class="mt-1 rounded-control bg-panel-secondary px-2 py-1 text-12 leading-4 text-fg-secondary"
                :data-testid="`memory-source-text-${item.id}`"
              >
                {{ sourceViews[item.id] }}
              </p>
              <p
                v-else-if="!item.sourceConversationId && item.explicit"
                class="mt-1 text-12 text-fg-placeholder"
              >
                {{ t('memory.manualEntry') }}
              </p>
            </div>
            <div class="flex shrink-0 items-center gap-1">
              <Button
                variant="ghost"
                size="sm"
                :aria-label="item.pinned ? t('memory.unpin') : t('memory.pin')"
                :title="item.pinned ? t('memory.unpin') : t('memory.pin')"
                :data-testid="`memory-pin-${item.id}`"
                @click="togglePin(item)"
              >
                <Icon name="pin" :size="14" />
              </Button>
              <Button
                variant="ghost"
                size="sm"
                :aria-label="t('common.edit')"
                :data-testid="`memory-edit-${item.id}`"
                @click="openEdit(item)"
              >
                <Icon name="pencil" :size="14" />
              </Button>
              <Button
                v-if="item.status !== 'archived'"
                variant="ghost"
                size="sm"
                :aria-label="item.status === 'active' ? t('memory.disable') : t('memory.enable')"
                :title="item.status === 'active' ? t('memory.disable') : t('memory.enable')"
                :data-testid="`memory-status-${item.id}`"
                @click="toggleStatus(item)"
              >
                <Icon :name="item.status === 'active' ? 'eyeOff' : 'eye'" :size="14" />
              </Button>
              <Button
                variant="ghost"
                size="sm"
                :aria-label="t('common.delete')"
                :data-testid="`memory-delete-${item.id}`"
                @click="deleteTarget = item"
              >
                <Icon name="trash" :size="14" />
              </Button>
            </div>
          </Card>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('memory.total', { count: total }) }}</span>
        <div class="flex items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            :disabled="page <= 1"
            data-testid="memory-prev"
            @click="goPage(page - 1)"
          >
            {{ t('memory.prevPage') }}
          </Button>
          <span>{{ page }} / {{ totalPages }}</span>
          <Button
            variant="secondary"
            size="sm"
            :disabled="page >= totalPages"
            data-testid="memory-next"
            @click="goPage(page + 1)"
          >
            {{ t('memory.nextPage') }}
          </Button>
        </div>
      </div>
    </template>

    <!-- 空状态：讲清楚记什么、不记什么、怎么淡忘 -->
    <Card v-else class="space-y-3 p-6 text-center" data-testid="memory-empty">
      <Icon name="sparkles" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('memory.emptyTitle') }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">
        {{ t('memory.emptyWhat') }}
      </p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">{{ t('memory.emptyNot') }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">
        {{ t('memory.emptyFade') }}
      </p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-placeholder">
        {{ t('memory.emptyCommands') }}
      </p>
    </Card>

    <!-- 编辑记忆 -->
    <Dialog
      :open="editTarget !== null"
      :title="t('memory.editTitle')"
      @update:open="(v) => (v ? null : (editTarget = null))"
    >
      <div class="space-y-4">
        <Alert v-if="editError" variant="danger" :title="editError" />
        <div class="space-y-1.5">
          <Label for="memory-edit-type">{{ t('memory.fieldType') }}</Label>
          <Select
            id="memory-edit-type"
            :model-value="editForm.type"
            :items="TYPES.map((tp) => ({ value: tp, label: t(`memory.type.${tp}`) }))"
            :aria-label="t('memory.fieldType')"
            data-testid="memory-edit-type"
            @update:model-value="(v) => (editForm.type = v as MemoryType)"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="memory-edit-content">{{ t('memory.fieldContent') }}</Label>
          <Input
            id="memory-edit-content"
            v-model="editForm.content"
            :maxlength="500"
            :data-testid="'memory-edit-content'"
          />
        </div>
      </div>
      <template #footer>
        <Button variant="ghost" :disabled="editing" @click="editTarget = null">{{
          t('common.cancel')
        }}</Button>
        <Button :loading="editing" data-testid="memory-edit-submit" @click="submitEdit">{{
          t('common.save')
        }}</Button>
      </template>
    </Dialog>

    <!-- 删除确认 -->
    <Dialog
      :open="deleteTarget !== null"
      :title="t('memory.deleteConfirmTitle')"
      :description="t('memory.deleteConfirmBody', { content: deleteTarget?.content ?? '' })"
      @update:open="(v) => (v ? null : (deleteTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deleting" @click="deleteTarget = null">{{
          t('common.cancel')
        }}</Button>
        <Button
          variant="danger"
          :loading="deleting"
          data-testid="memory-delete-confirm"
          @click="submitDelete"
        >
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 全部清空确认 -->
    <Dialog
      :open="clearOpen"
      :title="t('memory.clearConfirmTitle')"
      :description="t('memory.clearConfirmBody')"
      @update:open="clearOpen = $event"
    >
      <template #footer>
        <Button variant="ghost" :disabled="clearing" @click="clearOpen = false">{{
          t('common.cancel')
        }}</Button>
        <Button
          variant="danger"
          :loading="clearing"
          data-testid="memory-clear-confirm"
          @click="submitClear"
        >
          {{ t('memory.clearAll') }}
        </Button>
      </template>
    </Dialog>

    <!-- 画像已被手动修改（409/11606）：确认后才用重新生成覆盖手动修正 -->
    <Dialog
      :open="profileForceOpen"
      :title="t('memory.profile.forceTitle')"
      :description="t('memory.profile.forceBody')"
      @update:open="(v) => (v ? null : (profileForceOpen = false))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="profileForcing" @click="profileForceOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="profileForcing"
          data-testid="memory-profile-force-confirm"
          @click="forceRegenerate"
        >
          {{ t('memory.profile.forceConfirm') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
