<script setup lang="ts">
/**
 * 笔记页（M4）：左侧标签（全部 + /notes/tags 的标签与计数），右侧搜索 +
 * 笔记卡片（标题 / 正文前两行 / 标签 / 来源链接），新建与编辑共用一个弹层
 * （标题、正文 + 预览切换、标签输入），删除二次确认。卡片排序按服务端
 * updated_at 倒序。来源会话存在时显示「来自对话」链接，点击跳回原对话。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import {
  apiCreateNote,
  apiDeleteNote,
  apiListNoteTags,
  apiListNotes,
  apiUpdateNote,
  type NoteItem,
  type NoteTagItem,
} from '@/api/notes'
import NoteFormDialog from '@/components/notes/NoteFormDialog.vue'
import {
  emptyNoteForm,
  noteFormToCreateInput,
  noteFormToPatch,
  noteToForm,
  type NoteFormState,
} from '@/components/notes/noteForm'

const PAGE_SIZE = 20

const { t } = useI18n()
const router = useRouter()

// ---- 标签侧栏 ----
const tags = ref<NoteTagItem[]>([])
const tagFilter = ref<string | null>(null) // null = 全部

// ---- 列表状态 ----
const items = ref<NoteItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
const hasMore = computed(() => items.value.length < total.value)

const searchInput = ref('')
const search = ref('')
let searchTimer: ReturnType<typeof setTimeout> | null = null

/** 请求竞态守卫：防抖搜索/切换标签时只认最新一次的结果 */
let loadSeq = 0

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  try {
    const result = await apiListNotes({
      tag: tagFilter.value ?? undefined,
      q: search.value || undefined,
      page: 1,
      pageSize: PAGE_SIZE,
    })
    if (seq !== loadSeq) return
    items.value = result.list
    total.value = result.total
    page.value = result.page
  } catch (e) {
    if (seq !== loadSeq) return
    listError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

async function loadMore(): Promise<void> {
  if (loadingMore.value) return
  const seq = loadSeq
  loadingMore.value = true
  try {
    const result = await apiListNotes({
      tag: tagFilter.value ?? undefined,
      q: search.value || undefined,
      page: page.value + 1,
      pageSize: PAGE_SIZE,
    })
    if (seq !== loadSeq) return
    items.value = [...items.value, ...result.list]
    total.value = result.total
    page.value = result.page
  } catch (e) {
    if (seq === loadSeq) toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    loadingMore.value = false
  }
}

async function loadTags(): Promise<void> {
  try {
    tags.value = await apiListNoteTags()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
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

function setTagFilter(tag: string | null): void {
  if (tagFilter.value === tag) return
  tagFilter.value = tag
  page.value = 1
  void load()
}

// ---- 新建 / 编辑（同一弹层） ----
const formOpen = ref(false)
const formBusy = ref(false)
const editing = ref<NoteItem | null>(null)
const formInitial = ref<NoteFormState>(emptyNoteForm())

const formTitle = computed(() => (editing.value ? t('notes.editTitle') : t('notes.createTitle')))
const formSubmitLabel = computed(() => (editing.value ? t('common.save') : t('notes.create')))

function openCreate(): void {
  editing.value = null
  formInitial.value = emptyNoteForm()
  formOpen.value = true
}

function openEdit(note: NoteItem): void {
  editing.value = note
  formInitial.value = noteToForm(note)
  formOpen.value = true
}

/** 删除/标签筛选变化后回写列表；不再匹配筛选时移除 */
function removeLocal(id: string): void {
  const index = items.value.findIndex((item) => item.id === id)
  if (index !== -1) {
    items.value.splice(index, 1)
    total.value = Math.max(0, total.value - 1)
  }
}

async function submitForm(form: NoteFormState): Promise<void> {
  formBusy.value = true
  try {
    if (editing.value) {
      const patch = noteFormToPatch(form, editing.value)
      // 没有任何改动就不发请求（空 patch 后端会 422），直接关弹层
      if (Object.keys(patch).length > 0) {
        await apiUpdateNote(editing.value.id, patch)
        toast.success(t('notes.updatedToast'))
        // 服务端排序（updated_at 倒序）可能变化：整页重拉比本地插队可靠
        await Promise.all([load(), loadTags()])
      }
    } else {
      await apiCreateNote(noteFormToCreateInput(form))
      toast.success(t('notes.createdToast'))
      await Promise.all([load(), loadTags()])
    }
    formOpen.value = false
  } catch (e) {
    // 弹层保持打开：后端中文说明（标题/正文/标签约束、2000 条上限 15001）就地提示
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    formBusy.value = false
  }
}

// ---- 删除（二次确认） ----
const deleteTarget = ref<NoteItem | null>(null)
const deleteBusy = ref(false)

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  try {
    await apiDeleteNote(target.id)
    removeLocal(target.id)
    deleteTarget.value = null
    toast.success(t('notes.deletedToast'))
    void loadTags()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusy.value = false
  }
}

// ---- 展示辅助 ----
/** 正文前两行（Markdown 原文照展示，让用户认得出是哪条） */
function contentPreview(note: NoteItem): string {
  return note.content.split('\n').slice(0, 2).join('\n')
}

function openSource(note: NoteItem): void {
  if (note.source) void router.push(`/c/${note.source.conversationId}`)
}

onMounted(() => {
  void loadTags()
  void load()
})

onBeforeUnmount(() => {
  if (searchTimer) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
})
</script>

<template>
  <div class="mx-auto w-full max-w-6xl px-4 py-6 md:px-6" data-testid="notes-view">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('notes.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('notes.subtitle') }}</p>
      </div>
      <Button data-testid="notes-create" @click="openCreate">
        <Icon name="plus" :size="16" />
        {{ t('notes.create') }}
      </Button>
    </div>

    <div class="mt-5 flex flex-col gap-5 lg:flex-row">
      <!-- 左侧标签 -->
      <aside class="lg:w-56 lg:shrink-0" data-testid="note-tags">
        <div class="flex gap-2 space-y-1 lg:flex-col">
          <button
            type="button"
            class="flex h-9 items-center gap-2 rounded-control px-2.5 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="
              tagFilter === null
                ? 'bg-primary-soft text-primary'
                : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
            "
            data-testid="note-tag-all"
            @click="setTagFilter(null)"
          >
            <Icon name="list" :size="15" />
            {{ t('notes.all') }}
          </button>
          <button
            v-for="item in tags"
            :key="item.tag"
            type="button"
            class="flex h-9 items-center gap-2 rounded-control px-2.5 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="
              tagFilter === item.tag
                ? 'bg-primary-soft text-primary'
                : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
            "
            :data-testid="`note-tag-${item.tag}`"
            @click="setTagFilter(item.tag)"
          >
            <Icon name="bookmark" :size="15" />
            <span class="min-w-0 flex-1 truncate text-left">{{ item.tag }}</span>
            <span class="shrink-0 text-11 tabular-nums text-fg-placeholder">
              {{ item.noteCount }}
            </span>
          </button>
        </div>
      </aside>

      <!-- 右侧列表 -->
      <section class="min-w-0 flex-1 space-y-4">
        <div class="relative">
          <Icon
            name="search"
            :size="14"
            class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-placeholder"
          />
          <input
            v-model="searchInput"
            type="search"
            class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-3 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
            :placeholder="t('notes.searchPlaceholder')"
            :aria-label="t('notes.searchLabel')"
            maxlength="100"
            data-testid="notes-search"
            @input="searchDebounced(($event.target as HTMLInputElement).value)"
          />
        </div>

        <!-- 三态：加载 / 失败重试 / 空态 -->
        <div v-if="loading" class="space-y-2" data-testid="notes-loading">
          <Skeleton v-for="i in 4" :key="i" class="h-20 w-full" />
        </div>
        <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="notes-error">
          <Button variant="secondary" size="sm" data-testid="notes-retry" @click="load">
            {{ t('common.retry') }}
          </Button>
        </Alert>

        <template v-else-if="items.length > 0">
          <ul class="space-y-2" data-testid="notes-list">
            <li v-for="note in items" :key="note.id" :data-testid="`note-item-${note.id}`">
              <Card
                class="cursor-pointer transition-colors duration-150 [&>div]:hover:bg-panel-secondary"
                @click="openEdit(note)"
              >
                <div class="flex items-start gap-3 p-4">
                  <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-2">
                      <p class="min-w-0 truncate text-14 font-medium text-fg">{{ note.title }}</p>
                      <!-- 来源会话：点击跳回原对话（不冒泡到卡片的编辑行为） -->
                      <button
                        v-if="note.source"
                        type="button"
                        class="inline-flex shrink-0 items-center gap-1 rounded-control px-1.5 py-0.5 text-12 text-primary outline-none transition-colors duration-150 hover:bg-primary-soft focus-visible:ring-2 focus-visible:ring-primary/40"
                        :data-testid="`note-source-${note.id}`"
                        @click.stop="openSource(note)"
                      >
                        <Icon name="message" :size="12" />
                        {{ t('notes.sourceLink') }}
                      </button>
                    </div>
                    <p
                      class="mt-1 line-clamp-2 whitespace-pre-wrap text-13 leading-5 text-fg-secondary"
                    >
                      {{ contentPreview(note) }}
                    </p>
                    <div class="mt-1.5 flex flex-wrap items-center gap-1.5">
                      <Badge v-for="tag in note.tags" :key="tag" variant="primary">{{ tag }}</Badge>
                      <span class="ml-auto text-11 text-fg-placeholder">
                        {{ formatDateTime(note.updatedAt) }}
                      </span>
                    </div>
                  </div>

                  <div class="flex shrink-0 items-center gap-1">
                    <Button
                      variant="ghost"
                      size="sm"
                      :aria-label="t('common.edit')"
                      :data-testid="`note-edit-${note.id}`"
                      @click.stop="openEdit(note)"
                    >
                      <Icon name="pencil" :size="14" />
                    </Button>
                    <Button
                      variant="ghost"
                      size="sm"
                      :aria-label="t('common.delete')"
                      :data-testid="`note-delete-${note.id}`"
                      @click.stop="deleteTarget = note"
                    >
                      <Icon name="trash" :size="14" />
                    </Button>
                  </div>
                </div>
              </Card>
            </li>
          </ul>

          <div class="flex items-center justify-between text-13 text-fg-secondary">
            <span data-testid="notes-total">{{ t('notes.total', { count: total }) }}</span>
            <Button
              v-if="hasMore"
              variant="secondary"
              size="sm"
              :loading="loadingMore"
              data-testid="notes-load-more"
              @click="loadMore"
            >
              {{ loadingMore ? t('common.loading') : t('notes.loadMore') }}
            </Button>
          </div>
        </template>

        <Card v-else class="space-y-3 p-6 text-center" data-testid="notes-empty">
          <Icon name="bookmark" :size="28" class="mx-auto text-fg-placeholder" />
          <p class="text-14 font-medium text-fg">
            {{ search || tagFilter ? t('notes.emptyFilteredTitle') : t('notes.emptyTitle') }}
          </p>
          <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">
            {{ search || tagFilter ? t('notes.emptyFilteredBody') : t('notes.emptyBody') }}
          </p>
          <Button v-if="!search && !tagFilter" data-testid="notes-empty-create" @click="openCreate">
            {{ t('notes.create') }}
          </Button>
        </Card>
      </section>
    </div>

    <!-- 新建 / 编辑：同一弹层 -->
    <NoteFormDialog
      :open="formOpen"
      :title="formTitle"
      :submit-label="formSubmitLabel"
      :busy="formBusy"
      :initial="formInitial"
      @update:open="formOpen = $event"
      @submit="submitForm"
    />

    <!-- 删除笔记：二次确认 -->
    <Dialog
      :open="deleteTarget != null"
      :title="t('notes.deleteTitle')"
      :description="deleteTarget ? t('notes.deleteBody', { title: deleteTarget.title }) : ''"
      @update:open="(v) => !v && (deleteTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="notes-delete-confirm">
        <Button variant="secondary" :disabled="deleteBusy" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="deleteBusy"
          data-testid="notes-delete-confirm-button"
          @click="confirmDelete"
        >
          {{ t('common.delete') }}
        </Button>
      </div>
    </Dialog>
  </div>
</template>
