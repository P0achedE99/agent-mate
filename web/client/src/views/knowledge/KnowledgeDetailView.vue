<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Button, Card, Dialog, Input, Label, Select, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import { onSyncKnowledgeDocumentUpdated } from '@/stores/sync'
import {
  apiCreateKnowledgeDocument,
  apiCreateKnowledgeDocumentFromUrl,
  apiDeleteKnowledgeDocument,
  apiGetKnowledgeBase,
  apiListKnowledgeDocuments,
  apiReplaceKnowledgeDocument,
  apiRetryKnowledgeDocument,
  apiReindexKnowledgeDocument,
  apiReindexKnowledgeBase,
  apiUpdateKnowledgeDocument,
  type KnowledgeBase,
  type KnowledgeDocument,
  type KnowledgeDocumentStatus,
} from '@/api/knowledge'
import { apiUploadFile } from '@/api/files'
import KnowledgeFormDialog from '@/components/knowledge/KnowledgeFormDialog.vue'
import KnowledgeDeleteDialog from '@/components/knowledge/KnowledgeDeleteDialog.vue'
import DocumentTable from '@/components/knowledge/DocumentTable.vue'
import ChunkViewerDialog from '@/components/knowledge/ChunkViewerDialog.vue'
import SearchPanel from '@/components/knowledge/SearchPanel.vue'
import PreviewPanel from '@/components/knowledge/PreviewPanel.vue'
import { useEmbeddingOptions } from '@/components/knowledge/use-embedding-options'

/**
 * 知识库详情（M2A）：页头（配置摘要 + 所有者入口）与四个区块——文档、
 * 检索测试、分块预览、设置。文档处理进度实时更新：同步事件
 * knowledge_document.updated 原地更新行，存在处理中的文档时每 5 秒
 * 轮询一次列表兜底，离开页面停止。非所有者（共享库）只读。
 * 区块、文档筛选与页码写进 URL 查询参数。
 */
const route = useRoute()
const router = useRouter()
const { t } = useI18n()

const kbId = computed(() => String(route.params.kbId ?? ''))

const DOC_PAGE_SIZE = 20

const STATUSES: KnowledgeDocumentStatus[] = ['pending', 'processing', 'ready', 'failed']

// ---- 知识库 ----
const kb = ref<KnowledgeBase | null>(null)
const kbLoading = ref(true)
const kbError = ref<string | null>(null)
/** 404：不存在或（私有库）无权访问，统一口径 */
const notFound = ref(false)

const isOwner = computed(() => kb.value?.isOwner ?? false)

// ---- URL 查询参数（tab / status / q / page） ----
type DetailTab = 'documents' | 'search' | 'preview' | 'settings'

const TABS: DetailTab[] = ['documents', 'search', 'preview', 'settings']

const tab = computed<DetailTab>(() => {
  const value = route.query.tab
  const requested = TABS.includes(value as DetailTab) ? (value as DetailTab) : 'documents'
  // 非所有者请求设置页签时回落到文档页签：设置面板只对所有者开放，
  // 不能只靠隐藏页签入口，地址栏直接带 ?tab=settings 也进不去
  if (requested === 'settings' && !isOwner.value) return 'documents'
  return requested
})

const docStatus = computed(() => {
  const value = route.query.status
  return STATUSES.includes(value as KnowledgeDocumentStatus) ? (value as KnowledgeDocumentStatus) : ''
})

const docQ = computed(() => (typeof route.query.q === 'string' ? route.query.q : ''))

const docPage = computed(() => {
  const parsed = Number(route.query.page)
  return Number.isInteger(parsed) && parsed > 0 ? parsed : 1
})

function updateDocQuery(part: Record<string, string | undefined>) {
  const merged = {
    tab: tab.value,
    status: docStatus.value,
    q: docQ.value,
    page: String(docPage.value),
    ...part,
  }
  const next: Record<string, string> = { tab: merged.tab }
  if (merged.status) next.status = merged.status
  if (merged.q) next.q = merged.q
  if (merged.page !== '1') next.page = merged.page
  void router.replace({ query: next })
}

function setTab(value: unknown) {
  updateDocQuery({ tab: String(value), status: undefined, q: undefined, page: undefined })
}

/** 页签的方向键切换（ARIA tabs 约定）：左右移动、Home/End 跳两端，焦点跟随 */
function onTabKeydown(event: KeyboardEvent) {
  const visible = TABS.filter((item) => item !== 'settings' || isOwner.value)
  const current = visible.indexOf(tab.value)
  let next: number | null = null
  if (event.key === 'ArrowRight') next = (current + 1) % visible.length
  else if (event.key === 'ArrowLeft') next = (current - 1 + visible.length) % visible.length
  else if (event.key === 'Home') next = 0
  else if (event.key === 'End') next = visible.length - 1
  if (next === null) return
  event.preventDefault()
  const target = visible[next]
  if (!target || target === tab.value) return
  setTab(target)
  void nextTick(() => {
    document.getElementById(`kb-tab-${target}`)?.focus()
  })
}

// ---- 向量渠道选项（设置对话框用） ----
const { embeddingProviders, providersError, reloadProviders } = useEmbeddingOptions()

async function loadKb() {
  kbLoading.value = true
  kbError.value = null
  notFound.value = false
  try {
    kb.value = await apiGetKnowledgeBase(kbId.value)
    // 非所有者带着 ?tab=settings 进来时把地址也修回文档页签，避免刷新后又闪一次
    if (!kb.value.isOwner && route.query.tab === 'settings') {
      void router.replace({ query: { ...route.query, tab: undefined } })
    }
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) notFound.value = true
    else kbError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    kbLoading.value = false
  }
}

// ---- 文档列表 ----
const docs = ref<KnowledgeDocument[]>([])
const docTotal = ref(0)
const docsLoading = ref(true)
const docsError = ref<string | null>(null)

const docSearchInput = ref(docQ.value)
let docSearchTimer: ReturnType<typeof setTimeout> | null = null

const docTotalPages = computed(() => Math.max(1, Math.ceil(docTotal.value / DOC_PAGE_SIZE)))

const statusOptions = computed(() => [
  // reka-ui 的 SelectItem 不允许空字符串 value：「全部状态」用哨兵值表示
  { value: 'all', label: t('knowledge.doc.status.all') },
  ...STATUSES.map((s) => ({ value: s, label: t(`knowledge.doc.status.${s}`) })),
])

// 文档列表请求序号：筛选/翻页/轮询快照并发时，晚到的旧响应不得覆盖新结果
let docsSeq = 0

async function loadDocs() {
  const seq = ++docsSeq
  docsLoading.value = true
  docsError.value = null
  try {
    const result = await apiListKnowledgeDocuments(kbId.value, {
      status: docStatus.value || undefined,
      q: docQ.value || undefined,
      page: docPage.value,
      pageSize: DOC_PAGE_SIZE,
    })
    if (seq !== docsSeq) return
    docs.value = result.list
    docTotal.value = result.total
    // 当前页超出总页数（如最后一页唯一一条被删除）时回退到第 1 页，
    // 不然空列表连翻页控件都不渲染，用户会被困在不存在的页码上
    if (docPage.value > docTotalPages.value && docPage.value > 1) {
      updateDocQuery({ page: undefined })
      return
    }
  } catch (e) {
    if (seq !== docsSeq) return
    docsError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    if (seq === docsSeq) docsLoading.value = false
  }
}

function onDocSearchInput(value: string) {
  docSearchInput.value = value
  if (docSearchTimer) clearTimeout(docSearchTimer)
  docSearchTimer = setTimeout(() => {
    updateDocQuery({ q: value.trim() || undefined, page: undefined })
  }, 300)
}

function onDocStatusChange(value: unknown) {
  const status = String(value)
  updateDocQuery({ status: status === 'all' ? undefined : status, page: undefined })
}

watch(
  () => [docStatus.value, docQ.value, docPage.value],
  () => {
    docSearchInput.value = docQ.value
    void loadDocs()
  },
)

// ---- 实时进度：同步事件 + 5 秒轮询兜底 ----
let pollTimer: ReturnType<typeof setInterval> | null = null
let unsubscribeSync: (() => void) | null = null
/** 计数刷新防抖：批量重建会连发多个同步事件，不要每个事件都打一次概要接口 */
let countRefreshTimer: ReturnType<typeof setTimeout> | null = null

/** 知识库在另一端被删除（轮询遇 404）：进入不存在状态并停表，不再空转打 404 */
function markKbMissing() {
  notFound.value = true
  if (pollTimer !== null) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

/** 行是否仍符合当前文档筛选（与服务端列表过滤同口径：状态 + 标题包含搜索词） */
function matchesDocFilter(doc: KnowledgeDocument): boolean {
  if (docStatus.value && doc.status !== docStatus.value) return false
  if (docQ.value && !doc.title.includes(docQ.value)) return false
  return true
}

/** 同步事件按文档 ID 原地更新那一行；计数刷新合并防抖后再同步轮询状态 */
function applyDocumentUpdate(doc: KnowledgeDocument) {
  // 事件不属于当前库时直接忽略：批量重建会同时推送多个库的文档进度
  if (doc.knowledgeBaseId !== kbId.value) return
  const index = docs.value.findIndex((d) => d.id === doc.id)
  // 不在当前列表：可能在其他页或其他筛选下，列表不动，交给计数刷新与轮询
  if (index < 0) return
  // 事件可能乱序或重放：只接受比当前行更新的快照，迟到的旧事件不得把进度回退
  if (doc.updatedAt <= docs.value[index]!.updatedAt) return
  // 行不再符合当前筛选（如「处理中」筛选下文档已就绪）时移出列表，
  // 不然会一直挂着一条已不属于当前筛选的行
  if (matchesDocFilter(doc)) docs.value[index] = doc
  else docs.value = docs.value.filter((d) => d.id !== doc.id)
  if (countRefreshTimer) clearTimeout(countRefreshTimer)
  countRefreshTimer = setTimeout(() => {
    countRefreshTimer = null
    void refreshKbCounts().then(syncPolling)
  }, 500)
}

/** 拉一次知识库概要刷新状态计数（不打断页面） */
async function refreshKbCounts() {
  try {
    kb.value = await apiGetKnowledgeBase(kbId.value)
  } catch (e) {
    // 概要接口 404 说明库已被删除，与文档列表 404 同口径处理
    if (e instanceof ApiError && e.status === 404) markKbMissing()
    /* 其余计数刷新失败不打扰用户，下一轮轮询会再试 */
  }
}

function hasActiveDocs(): boolean {
  if (!kb.value) return false
  const counts = kb.value.documentStatusCounts
  const inPage = docs.value.some((d) => d.status === 'pending' || d.status === 'processing')
  return inPage || counts.pending + counts.processing > 0
}

function syncPolling() {
  // 已卸载：晚到的调用直接忽略，不再重启定时器（onUnmounted 已清过表）
  if (disposed) return
  // 库已确认不存在：不再拉起轮询（否则计数里的活跃数会立刻把表重启）
  if (notFound.value) {
    if (pollTimer !== null) {
      clearInterval(pollTimer)
      pollTimer = null
    }
    return
  }
  const need = hasActiveDocs()
  if (need && pollTimer === null) {
    pollTimer = setInterval(() => void pollTick(), 5000)
  } else if (!need && pollTimer !== null) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

async function pollTick() {
  await Promise.all([loadDocsSilent(), refreshKbCounts()])
  syncPolling()
}

/** 轮询静默刷新：不闪加载态 */
async function loadDocsSilent() {
  const seq = ++docsSeq
  try {
    const result = await apiListKnowledgeDocuments(kbId.value, {
      status: docStatus.value || undefined,
      q: docQ.value || undefined,
      page: docPage.value,
      pageSize: DOC_PAGE_SIZE,
    })
    if (seq !== docsSeq) return
    docs.value = result.list
    docTotal.value = result.total
    docsError.value = null
    // 轮询快照同样做页码越界回退：停在只有一条的末页时文档在别处被删，
    // 不回退会出现「还没有文档」且没有翻页控件可点的死局
    if (docPage.value > docTotalPages.value && docPage.value > 1) {
      updateDocQuery({ page: undefined })
      return
    }
  } catch (e) {
    // 库已被删除：进入不存在状态并停止轮询，而不是每 5 秒空转 404
    if (e instanceof ApiError && e.status === 404) markKbMissing()
    /* 其余轮询失败保持现状，下一轮再试 */
  } finally {
    // 静默轮询与用户请求共用一个序号：序号仍最新说明这是最后一次列表快照，
    // 无论成败都要解除加载态——不然用户请求在途时撞上轮询点，骨架屏会一直停着
    if (seq === docsSeq) docsLoading.value = false
  }
}

// ---- 上传文档：每个文件先 POST /files（purpose=document）再创建文档，逐个处理 ----
const fileInput = ref<HTMLInputElement | null>(null)
const uploading = ref(false)
const uploadResults = ref<{ name: string; status: 'uploading' | 'ok' | 'error'; error?: string }[]>([])

const FILE_ACCEPT = '.pdf,.docx,.xlsx,.pptx,.txt,.md,.markdown,.html,.htm,.csv'

function pickFiles() {
  fileInput.value?.click()
}

function errorMessage(e: unknown): string {
  return e instanceof ApiError ? e.message : t('common.error')
}

// 页面卸载标记：多文件上传是跨 await 的长循环，卸载后组件已不在页面上，
// kbId 又是从全局路由取的——继续跑会把后面的文件建到另一个库，必须中止
let disposed = false

async function onFilesChosen(event: Event) {
  const input = event.target as HTMLInputElement
  const files = Array.from(input.files ?? [])
  input.value = ''
  if (!files.length || !isOwner.value) return
  // 开始时捕获目标库：中途路由变走也不能把文件建到别的库
  const targetKbId = kbId.value
  uploading.value = true
  uploadResults.value = files.map((f) => ({ name: f.name, status: 'uploading' }))
  for (let i = 0; i < files.length; i += 1) {
    if (disposed) break
    try {
      const meta = await apiUploadFile(files[i], 'document')
      if (disposed) break
      const doc = await apiCreateKnowledgeDocument(targetKbId, { fileId: meta.id })
      uploadResults.value[i] = { name: files[i].name, status: 'ok' }
      // 列表按创建时间倒序：新文档回第一页就能看到
      docs.value = [doc, ...docs.value.filter((d) => d.id !== doc.id)]
    } catch (e) {
      uploadResults.value[i] = { name: files[i].name, status: 'error', error: errorMessage(e) }
    }
  }
  if (disposed) return
  uploading.value = false
  await refreshKbCounts()
  syncPolling()
}

// ---- 从链接导入 ----
const urlOpen = ref(false)
const urlForm = ref({ url: '', title: '' })
const urlError = ref<string | null>(null)
const importingUrl = ref(false)

function openUrlDialog() {
  urlForm.value = { url: '', title: '' }
  urlError.value = null
  urlOpen.value = true
}

async function submitUrl() {
  if (importingUrl.value) return
  const url = urlForm.value.url.trim()
  if (!/^https?:\/\/\S+$/.test(url)) {
    urlError.value = t('knowledge.doc.errorUrlInvalid')
    return
  }
  importingUrl.value = true
  urlError.value = null
  try {
    const doc = await apiCreateKnowledgeDocumentFromUrl(kbId.value, {
      url,
      title: urlForm.value.title.trim() || undefined,
    })
    urlOpen.value = false
    toast.success(t('knowledge.doc.importedToast'))
    docs.value = [doc, ...docs.value]
    await refreshKbCounts()
    syncPolling()
  } catch (e) {
    urlError.value = errorMessage(e)
  } finally {
    importingUrl.value = false
  }
}

// ---- 行操作 ----
const chunksTarget = ref<KnowledgeDocument | null>(null)
const chunksOpen = ref(false)

function openChunks(doc: KnowledgeDocument) {
  chunksTarget.value = doc
  chunksOpen.value = true
}

const renameTarget = ref<KnowledgeDocument | null>(null)
const renameTitle = ref('')
const renameError = ref<string | null>(null)
const renaming = ref(false)

function openRename(doc: KnowledgeDocument) {
  renameTarget.value = doc
  renameTitle.value = doc.title
  renameError.value = null
}

async function submitRename() {
  const target = renameTarget.value
  if (!target || renaming.value) return
  const title = renameTitle.value.trim()
  if (!title) {
    renameError.value = t('knowledge.doc.errorTitleRequired')
    return
  }
  renaming.value = true
  renameError.value = null
  try {
    const updated = await apiUpdateKnowledgeDocument(kbId.value, target.id, title)
    replaceDoc(updated)
    renameTarget.value = null
    toast.success(t('knowledge.doc.renamedToast'))
  } catch (e) {
    renameError.value = errorMessage(e)
  } finally {
    renaming.value = false
  }
}

const replaceTarget = ref<KnowledgeDocument | null>(null)
const replaceInput = ref<HTMLInputElement | null>(null)
const replacing = ref(false)

function openReplace(doc: KnowledgeDocument) {
  replaceTarget.value = doc
}

function pickReplaceFile() {
  replaceInput.value?.click()
}

async function onReplaceFileChosen(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0] ?? null
  input.value = ''
  const target = replaceTarget.value
  if (!file || !target || replacing.value) return
  // 与上传循环同理：开始时捕获目标库，卸载后不再执行第二步创建
  const targetKbId = kbId.value
  replacing.value = true
  try {
    const meta = await apiUploadFile(file, 'document')
    if (disposed) return
    const updated = await apiReplaceKnowledgeDocument(targetKbId, target.id, meta.id)
    replaceDoc(updated)
    replaceTarget.value = null
    toast.success(t('knowledge.doc.replacedToast'))
    syncPolling()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    if (!disposed) replacing.value = false
  }
}

const deleteDocTarget = ref<KnowledgeDocument | null>(null)
const deletingDoc = ref(false)

async function submitDeleteDoc() {
  const target = deleteDocTarget.value
  if (!target || deletingDoc.value) return
  deletingDoc.value = true
  try {
    await apiDeleteKnowledgeDocument(kbId.value, target.id)
    deleteDocTarget.value = null
    toast.success(t('knowledge.doc.deletedToast'))
    await Promise.all([loadDocs(), refreshKbCounts()])
    syncPolling()
  } catch (e) {
    // 处理中的文档不允许删除（409）：原样展示后端中文说明
    toast.error(errorMessage(e))
  } finally {
    deletingDoc.value = false
  }
}

/** 单文档操作（重索引/重试）返回最新文档对象：原地替换那一行 */
function replaceDoc(updated: KnowledgeDocument) {
  const index = docs.value.findIndex((d) => d.id === updated.id)
  if (index >= 0) docs.value[index] = updated
  else docs.value = [updated, ...docs.value]
  void refreshKbCounts().then(syncPolling)
}

async function reindexDoc(doc: KnowledgeDocument) {
  try {
    replaceDoc(await apiReindexKnowledgeDocument(kbId.value, doc.id))
    toast.success(t('knowledge.doc.reindexedToast'))
    syncPolling()
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

async function retryDoc(doc: KnowledgeDocument) {
  try {
    replaceDoc(await apiRetryKnowledgeDocument(kbId.value, doc.id))
    toast.success(t('knowledge.doc.retriedToast'))
    syncPolling()
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

// ---- 知识库级操作（设置 / 重建全部索引 / 删除） ----
const settingsOpen = ref(false)
const reindexOpen = ref(false)
const reindexing = ref(false)
const deleteOpen = ref(false)

async function submitReindexAll() {
  if (reindexing.value) return
  reindexing.value = true
  try {
    const queued = await apiReindexKnowledgeBase(kbId.value)
    reindexOpen.value = false
    toast.success(t('knowledge.reindexQueuedToast', { count: queued }))
    await Promise.all([loadDocs(), refreshKbCounts()])
    syncPolling()
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    reindexing.value = false
  }
}

function onKbUpdated(updated: KnowledgeBase) {
  kb.value = updated
  // 改向量模型或分块配置会触发全量重建：文档表不能继续显示旧的
  // 「已就绪」与旧分块数，保存成功后重新拉文档并恢复兜底轮询
  void loadDocs().then(syncPolling)
}

function backToList() {
  void router.push({ name: 'knowledge' })
}

// ---- 生命周期 ----
onMounted(async () => {
  await Promise.all([loadKb(), loadDocs()])
  // 首屏请求在途时用户可能已离开：卸载后不再订阅与轮询，
  // 否则该实例常驻订阅表，还会按旧路由的知识库 ID 每 5 秒空转请求
  if (disposed) return
  unsubscribeSync = onSyncKnowledgeDocumentUpdated(applyDocumentUpdate)
  syncPolling()
})

onUnmounted(() => {
  disposed = true
  if (pollTimer !== null) clearInterval(pollTimer)
  pollTimer = null
  // 防抖定时器不清的话，离开页面后仍会触发 router.replace，
  // 把搜索词写到新页面的地址上
  if (docSearchTimer !== null) clearTimeout(docSearchTimer)
  docSearchTimer = null
  if (countRefreshTimer !== null) clearTimeout(countRefreshTimer)
  countRefreshTimer = null
  unsubscribeSync?.()
  unsubscribeSync = null
})
</script>

<template>
  <div class="mx-auto w-full max-w-5xl space-y-5 px-4 py-6 md:px-6">
    <!-- 不存在或无权访问 -->
    <Card v-if="notFound" class="space-y-3 p-8 text-center" data-testid="kb-notfound">
      <Icon name="alertCircle" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('knowledge.notFoundTitle') }}</p>
      <p class="text-13 text-fg-secondary">{{ t('knowledge.notFoundBody') }}</p>
      <Button variant="secondary" data-testid="kb-notfound-back" @click="backToList">
        {{ t('knowledge.backToList') }}
      </Button>
    </Card>

    <template v-else>
      <Button variant="ghost" size="md" data-testid="kb-back" @click="backToList">
        <Icon name="chevronLeft" :size="16" />
        {{ t('knowledge.backToList') }}
      </Button>

      <Alert v-if="kbError" variant="danger" :title="kbError">
        <Button variant="secondary" @click="loadKb">{{ t('common.retry') }}</Button>
      </Alert>

      <div v-if="kbLoading" class="space-y-3" data-testid="kb-detail-loading">
        <Skeleton class="h-10 w-2/3" />
        <Skeleton class="h-5 w-1/2" />
      </div>

      <template v-else-if="kb">
        <!-- 页头 -->
        <div class="space-y-2">
          <div class="flex flex-wrap items-start justify-between gap-3">
            <div class="min-w-0">
              <h1 class="text-20 font-semibold text-fg" data-testid="kb-detail-name">
                {{ kb.name }}
              </h1>
              <p class="mt-1 text-13 leading-5 text-fg-secondary">
                {{ kb.description || t('knowledge.noDescription') }}
              </p>
            </div>
            <Button
              v-if="isOwner"
              variant="secondary"
              data-testid="kb-settings-open"
              @click="settingsOpen = true"
            >
              <Icon name="settings" :size="15" />
              {{ t('knowledge.settings') }}
            </Button>
          </div>
          <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-12 text-fg-secondary">
            <span>{{ t(`knowledge.visibility.${kb.visibility}`) }}</span>
            <span>
              {{ t('knowledge.embedding.shortLabel') }} {{ kb.embedding.model
              }}<template v-if="kb.embedding.dims"> ({{ kb.embedding.dims }}d)</template>
            </span>
            <span>
              {{ t(`knowledge.chunking.strategy.${kb.chunking.strategy}`) }}
              {{ t('knowledge.chunking.summary', { size: kb.chunking.chunkSize, overlap: kb.chunking.overlap }) }}
            </span>
            <span>{{ t('knowledge.rerank.badge', { on: kb.rerank ? t('common.on') : t('common.off') }) }}</span>
          </div>
          <!-- 非所有者：共享库只读提示 -->
          <Alert
            v-if="!isOwner"
            variant="info"
            :title="t('knowledge.sharedReadonly')"
            data-testid="kb-readonly-banner"
          />
        </div>

        <!-- 区块切换 -->
        <div class="flex flex-wrap gap-1.5 border-b border-line" role="tablist" @keydown="onTabKeydown">
          <button
            v-for="item in TABS.filter((item) => item !== 'settings' || isOwner)"
            :id="`kb-tab-${item}`"
            :key="item"
            type="button"
            role="tab"
            :aria-selected="tab === item"
            :aria-controls="`kb-tabpanel-${item}`"
            :tabindex="tab === item ? 0 : -1"
            class="min-h-10 rounded-t-control px-3 text-14 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="tab === item ? 'border-b-2 border-primary text-primary' : 'text-fg-secondary hover:text-fg'"
            :data-testid="`kb-tab-${item}`"
            @click="setTab(item)"
          >
            {{ t(`knowledge.tab.${item}`) }}
          </button>
        </div>

        <!-- 文档 -->
        <div v-if="tab === 'documents'" id="kb-tabpanel-documents" role="tabpanel" aria-labelledby="kb-tab-documents" class="space-y-4">
          <div class="flex flex-wrap items-center gap-2">
            <template v-if="isOwner">
              <input
                ref="fileInput"
                type="file"
                multiple
                class="hidden"
                :accept="FILE_ACCEPT"
                :aria-label="t('knowledge.doc.upload')"
                data-testid="kb-doc-file-input"
                @change="onFilesChosen"
              />
              <Button variant="primary" :loading="uploading" data-testid="kb-doc-upload" @click="pickFiles">
                <Icon name="plus" :size="15" />
                {{ t('knowledge.doc.upload') }}
              </Button>
              <Button variant="secondary" data-testid="kb-doc-import-url" @click="openUrlDialog">
                {{ t('knowledge.doc.importUrl') }}
              </Button>
            </template>
            <div class="w-36">
              <Select
                :model-value="docStatus || 'all'"
                :items="statusOptions"
                :aria-label="t('knowledge.doc.filterStatus')"
                data-testid="kb-doc-status-filter"
                @update:model-value="onDocStatusChange"
              />
            </div>
            <div class="relative min-w-36 flex-1">
              <Icon
                name="search"
                :size="14"
                class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-placeholder"
              />
              <input
                v-model="docSearchInput"
                type="search"
                maxlength="100"
                class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-3 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
                :placeholder="t('knowledge.doc.searchPlaceholder')"
                :aria-label="t('knowledge.doc.searchLabel')"
                data-testid="kb-doc-search"
                @input="onDocSearchInput(($event.target as HTMLInputElement).value)"
              />
            </div>
          </div>

          <!-- 逐个文件的上传结果 -->
          <ul v-if="uploadResults.length > 0" aria-live="polite" class="space-y-1" data-testid="kb-upload-results">
            <li
              v-for="(result, index) in uploadResults"
              :key="index"
              class="flex items-center gap-2 rounded-control bg-panel px-3 py-1.5 text-13"
              :data-testid="`kb-upload-result-${index}`"
            >
              <Icon
                :name="result.status === 'ok' ? 'checkCircle' : result.status === 'error' ? 'alertCircle' : 'refresh'"
                :size="14"
                :class="result.status === 'ok' ? 'text-success' : result.status === 'error' ? 'text-danger' : 'text-fg-placeholder'"
              />
              <span class="truncate text-fg">{{ result.name }}</span>
              <span v-if="result.status === 'ok'" class="text-success">{{ t('knowledge.doc.uploadOk') }}</span>
              <span v-else-if="result.status === 'error'" class="truncate text-danger">{{ result.error }}</span>
              <span v-else class="text-fg-placeholder">{{ t('common.loading') }}</span>
            </li>
          </ul>

          <Alert v-if="docsError" variant="danger" :title="docsError">
            <Button variant="secondary" @click="loadDocs">{{ t('common.retry') }}</Button>
          </Alert>

          <div v-if="docsLoading" class="space-y-2" data-testid="kb-docs-loading">
            <Skeleton v-for="i in 3" :key="i" class="h-16 w-full" />
          </div>

          <template v-else-if="docs.length > 0">
            <DocumentTable
              :docs="docs"
              :is-owner="isOwner"
              @view-chunks="openChunks"
              @rename="openRename"
              @reindex="reindexDoc"
              @replace="openReplace"
              @retry="retryDoc"
              @remove="deleteDocTarget = $event"
            />
            <div class="flex items-center justify-between text-13 text-fg-secondary">
              <span>{{ t('knowledge.doc.total', { count: docTotal }) }}</span>
              <div class="flex items-center gap-2">
                <Button
                  variant="secondary"
                  :disabled="docPage <= 1"
                  data-testid="kb-doc-prev"
                  @click="updateDocQuery({ page: String(docPage - 1) })"
                >
                  {{ t('knowledge.prevPage') }}
                </Button>
                <span>{{ docPage }} / {{ docTotalPages }}</span>
                <Button
                  variant="secondary"
                  :disabled="docPage >= docTotalPages"
                  data-testid="kb-doc-next"
                  @click="updateDocQuery({ page: String(docPage + 1) })"
                >
                  {{ t('knowledge.nextPage') }}
                </Button>
              </div>
            </div>
          </template>

          <!-- 空态区分「还没有文档」与「筛选无结果」，后者提供一键清除 -->
          <Card v-else class="p-8 text-center" data-testid="kb-docs-empty">
            <template v-if="docStatus || docQ">
              <p class="text-14 font-medium text-fg" data-testid="kb-docs-empty-filtered">
                {{ t('knowledge.doc.emptyFilteredTitle') }}
              </p>
              <p class="mx-auto mt-1 max-w-md text-13 leading-6 text-fg-secondary">
                {{ t('knowledge.doc.emptyFilteredBody') }}
              </p>
              <Button
                variant="secondary"
                class="mt-4"
                data-testid="kb-docs-empty-clear"
                @click="updateDocQuery({ status: undefined, q: undefined, page: undefined })"
              >
                {{ t('knowledge.clearFilters') }}
              </Button>
            </template>
            <template v-else>
              <p class="text-14 font-medium text-fg">{{ t('knowledge.doc.emptyTitle') }}</p>
              <p class="mx-auto mt-1 max-w-md text-13 leading-6 text-fg-secondary">
                {{ t('knowledge.doc.emptyBody') }}
              </p>
            </template>
          </Card>
        </div>

        <!-- 检索测试 -->
        <div v-else-if="tab === 'search'" id="kb-tabpanel-search" role="tabpanel" aria-labelledby="kb-tab-search">
          <SearchPanel :kb-id="kbId" :default-rerank="kb.rerank" />
        </div>

        <!-- 分块预览 -->
        <div v-else-if="tab === 'preview'" id="kb-tabpanel-preview" role="tabpanel" aria-labelledby="kb-tab-preview">
          <PreviewPanel :kb-id="kbId" :chunking="kb.chunking" />
        </div>

        <!-- 设置（仅所有者） -->
        <div
          v-else-if="tab === 'settings' && isOwner"
          id="kb-tabpanel-settings"
          role="tabpanel"
          aria-labelledby="kb-tab-settings"
          class="space-y-3"
        >
          <Card class="space-y-4 p-4" data-testid="kb-settings-panel">
            <div class="flex items-center justify-between gap-3">
              <div class="min-w-0">
                <p class="text-14 font-medium text-fg">{{ t('knowledge.settingsEntryTitle') }}</p>
                <p class="mt-1 text-12 text-fg-secondary">{{ t('knowledge.settingsEntryBody') }}</p>
              </div>
              <Button variant="secondary" data-testid="kb-settings-entry" @click="settingsOpen = true">
                {{ t('knowledge.settings') }}
              </Button>
            </div>
            <div class="flex items-center justify-between gap-3 border-t border-line pt-4">
              <div class="min-w-0">
                <p class="text-14 font-medium text-fg">{{ t('knowledge.reindexEntryTitle') }}</p>
                <p class="mt-1 text-12 text-fg-secondary">{{ t('knowledge.reindexConfirmBody', { name: kb.name }) }}</p>
              </div>
              <Button variant="secondary" data-testid="kb-reindex-entry" @click="reindexOpen = true">
                {{ t('knowledge.reindexAll') }}
              </Button>
            </div>
            <div class="flex items-center justify-between gap-3 border-t border-line pt-4">
              <div class="min-w-0">
                <p class="text-14 font-medium text-fg">{{ t('knowledge.deleteEntryTitle') }}</p>
                <p class="mt-1 text-12 text-fg-secondary">{{ t('knowledge.deleteEntryBody') }}</p>
              </div>
              <Button variant="danger" data-testid="kb-delete-entry" @click="deleteOpen = true">
                {{ t('common.delete') }}
              </Button>
            </div>
          </Card>
        </div>
      </template>
    </template>

    <!-- 设置对话框（新建对话框复用，编辑模式） -->
    <KnowledgeFormDialog
      :open="settingsOpen"
      :kb="kb"
      :providers="embeddingProviders"
      :providers-error="providersError"
      @update:open="settingsOpen = $event"
      @saved="onKbUpdated"
      @retry-providers="reloadProviders"
    />

    <!-- 重新索引全部确认 -->
    <Dialog
      :open="reindexOpen"
      :title="t('knowledge.reindexConfirmTitle')"
      :description="t('knowledge.reindexConfirmBody', { name: kb?.name ?? '' })"
      @update:open="reindexOpen = $event"
    >
      <template #footer>
        <Button variant="ghost" :disabled="reindexing" @click="reindexOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button :loading="reindexing" data-testid="kb-reindex-confirm" @click="submitReindexAll">
          {{ t('knowledge.reindexAll') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除知识库（含 409 级联） -->
    <KnowledgeDeleteDialog
      :open="deleteOpen"
      :kb-id="kbId"
      :name="kb?.name ?? ''"
      @update:open="deleteOpen = $event"
      @deleted="backToList"
    />

    <!-- 从链接导入 -->
    <Dialog
      :open="urlOpen"
      :title="t('knowledge.doc.importUrlTitle')"
      :description="t('knowledge.doc.importUrlDescription')"
      @update:open="urlOpen = $event"
    >
      <div class="space-y-4">
        <Alert v-if="urlError" variant="danger" :title="urlError" />
        <div class="space-y-1.5">
          <Label for="kb-url-input">{{ t('knowledge.doc.fieldUrl') }}</Label>
          <Input
            id="kb-url-input"
            v-model="urlForm.url"
            type="url"
            placeholder="https://example.com/article"
            :invalid="Boolean(urlError)"
            data-testid="kb-url-input"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="kb-url-title">{{ t('knowledge.doc.fieldTitle') }}</Label>
          <Input
            id="kb-url-title"
            v-model="urlForm.title"
            :maxlength="512"
            :placeholder="t('knowledge.doc.titlePlaceholder')"
            data-testid="kb-url-title"
          />
          <p class="text-12 text-fg-secondary">{{ t('knowledge.doc.titleHint') }}</p>
        </div>
      </div>
      <template #footer>
        <Button variant="ghost" :disabled="importingUrl" @click="urlOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button :loading="importingUrl" data-testid="kb-url-submit" @click="submitUrl">
          {{ t('knowledge.doc.importUrl') }}
        </Button>
      </template>
    </Dialog>

    <!-- 重命名文档 -->
    <Dialog
      :open="renameTarget !== null"
      :title="t('knowledge.doc.renameTitle')"
      :description="t('knowledge.doc.renameDescription')"
      @update:open="(v) => (v ? null : (renameTarget = null))"
    >
      <div class="space-y-4">
        <Alert v-if="renameError" variant="danger" :title="renameError" />
        <div class="space-y-1.5">
          <Label for="kb-rename-title">{{ t('knowledge.doc.fieldTitle') }}</Label>
          <Input
            id="kb-rename-title"
            v-model="renameTitle"
            :maxlength="512"
            data-testid="kb-rename-title"
          />
        </div>
      </div>
      <template #footer>
        <Button variant="ghost" :disabled="renaming" @click="renameTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button :loading="renaming" data-testid="kb-rename-submit" @click="submitRename">
          {{ t('common.save') }}
        </Button>
      </template>
    </Dialog>

    <!-- 替换源文件 -->
    <Dialog
      :open="replaceTarget !== null"
      :title="t('knowledge.doc.replaceTitle')"
      :description="t('knowledge.doc.replaceBody', { title: replaceTarget?.title ?? '' })"
      @update:open="(v) => (v ? null : (replaceTarget = null))"
    >
      <input
        ref="replaceInput"
        type="file"
        class="hidden"
        :accept="FILE_ACCEPT"
        :aria-label="t('knowledge.doc.replace')"
        data-testid="kb-doc-replace-input"
        @change="onReplaceFileChosen"
      />
      <p class="text-13 text-fg-secondary">{{ t('knowledge.doc.replaceHint') }}</p>
      <template #footer>
        <Button variant="ghost" :disabled="replacing" @click="replaceTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button :loading="replacing" data-testid="kb-replace-pick" @click="pickReplaceFile">
          {{ t('knowledge.doc.replacePick') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除文档确认 -->
    <Dialog
      :open="deleteDocTarget !== null"
      :title="t('knowledge.doc.deleteTitle')"
      :description="t('knowledge.doc.deleteBody', { title: deleteDocTarget?.title ?? '' })"
      @update:open="(v) => (v ? null : (deleteDocTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deletingDoc" @click="deleteDocTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="deletingDoc"
          data-testid="kb-doc-delete-confirm"
          @click="submitDeleteDoc"
        >
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 分块查看器 -->
    <ChunkViewerDialog
      :open="chunksOpen"
      :kb-id="kbId"
      :doc="chunksTarget"
      @update:open="chunksOpen = $event"
    />
  </div>
</template>
