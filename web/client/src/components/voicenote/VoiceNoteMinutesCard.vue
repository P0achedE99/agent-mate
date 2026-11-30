<script setup lang="ts">
/**
 * 会议纪要卡片：生成（同步，可能要几十秒：按钮转圈、防重复点击）、展示
 * （标题、摘要、讨论要点、决议、待办事项——每条带勾选框与「已建成待办」
 * 标记）、编辑（可编辑形态整份 PUT 保存）、勾选建待办（逐条结果明细）、
 * 重新生成（确认会覆盖已编辑内容）与删除（二次确认）。
 * 无纪要时只给「生成会议纪要」入口；速记未就绪时禁用。
 */
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Checkbox, Dialog, Input, Label, Spinner, Textarea } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiCreateVoiceNoteMinutesTodos,
  apiDeleteVoiceNoteMinutes,
  apiGenerateVoiceNoteMinutes,
  apiGetVoiceNoteMinutes,
  apiUpdateVoiceNoteMinutes,
  type VoiceNoteMinutes,
  type VoiceNoteMinutesTodoItemResult,
  type VoiceNoteStatus,
} from '@/api/voiceNotes'
import {
  buildMinutesTodosBody,
  buildMinutesUpdateBody,
  minutesToDraft,
  splitLines,
  toDateTimeInputValue,
  summarizeTodosResults,
  type MinutesDraft,
} from './minutes'

const props = defineProps<{
  noteId: string
  /** 速记状态：未就绪时禁用生成 */
  noteStatus: VoiceNoteStatus
  /** 速记是否已有纪要（详情页 DTO 的 has_minutes）：有则挂载即拉详情 */
  hasMinutes: boolean
}>()

const emit = defineEmits<{
  /** 纪要有增删改（父级据此刷新速记的 has_minutes） */
  changed: []
}>()

const { t } = useI18n()

const minutes = ref<VoiceNoteMinutes | null>(null)
const loading = ref(false)
const loadError = ref<string | null>(null)

const generating = ref(false)

// ---- 编辑形态 ----
const mode = ref<'view' | 'edit'>('view')
const draft = ref<MinutesDraft | null>(null)
const editError = ref<string | null>(null)
const saving = ref(false)

// ---- 建待办 ----
/** 勾选的待办事项 ID */
const selectedItems = ref(new Set<string>())
const todosCreating = ref(false)
const todosResults = ref<VoiceNoteMinutesTodoItemResult[] | null>(null)

// ---- 确认框 ----
const regenerateOpen = ref(false)
const deleteOpen = ref(false)

function errorMessage(e: unknown): string {
  return e instanceof ApiError ? e.message : t('common.error')
}

/** 速记未就绪（非 ready）时不能生成/重新生成 */
const noteReady = computed(() => props.noteStatus === 'ready')

async function loadMinutes(): Promise<void> {
  loading.value = true
  loadError.value = null
  try {
    minutes.value = await apiGetVoiceNoteMinutes(props.noteId)
  } catch (e) {
    loadError.value = errorMessage(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  if (props.hasMinutes) void loadMinutes()
})

/** 生成或重新生成（重新生成需先确认，会覆盖已编辑的内容） */
async function generate(): Promise<void> {
  if (generating.value || !noteReady.value) return
  generating.value = true
  editError.value = null
  try {
    minutes.value = await apiGenerateVoiceNoteMinutes(props.noteId)
    mode.value = 'view'
    draft.value = null
    selectedItems.value = new Set()
    todosResults.value = null
    toast.success(t('voiceNote.minutes.generatedToast'))
    emit('changed')
  } catch (e) {
    // 503/13309 生成失败可重试；429/13310 太频繁。服务端消息可直接展示
    toast.error(errorMessage(e))
  } finally {
    generating.value = false
  }
}

function startEdit(): void {
  if (!minutes.value) return
  draft.value = minutesToDraft(minutes.value)
  editError.value = null
  mode.value = 'edit'
}

function cancelEdit(): void {
  draft.value = null
  editError.value = null
  mode.value = 'view'
}

async function saveEdit(): Promise<void> {
  if (!draft.value || saving.value) return
  const body = buildMinutesUpdateBody(draft.value)
  if (!body) {
    editError.value = t('voiceNote.minutes.errorDraftInvalid')
    return
  }
  saving.value = true
  editError.value = null
  try {
    minutes.value = await apiUpdateVoiceNoteMinutes(props.noteId, body)
    mode.value = 'view'
    draft.value = null
    toast.success(t('voiceNote.minutes.savedToast'))
    emit('changed')
  } catch (e) {
    editError.value = errorMessage(e)
  } finally {
    saving.value = false
  }
}

// ---- 建待办 ----

function toggleItem(id: string, value: boolean): void {
  const next = new Set(selectedItems.value)
  if (value) next.add(id)
  else next.delete(id)
  selectedItems.value = next
}

/** 事项已建成待办：显示标记，勾选框禁用 */
function isBuilt(item: { todo_id?: string | null }): boolean {
  return Boolean(item.todo_id)
}

async function createTodos(): Promise<void> {
  if (!minutes.value || todosCreating.value) return
  todosCreating.value = true
  try {
    const ids = buildMinutesTodosBody(minutes.value.action_items, selectedItems.value)
    const data = await apiCreateVoiceNoteMinutesTodos(props.noteId, ids)
    minutes.value = data.minutes
    todosResults.value = data.results
    selectedItems.value = new Set()
    const { okCount, failures } = summarizeTodosResults(data.results)
    if (failures.length === 0) toast.success(t('voiceNote.minutes.todosOkToast', { count: okCount }))
    else toast.error(t('voiceNote.minutes.todosPartialToast', { ok: okCount, total: data.results.length }))
    emit('changed')
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    todosCreating.value = false
  }
}

/** 建待办的单条结果（展示在事项旁边） */
function todoResultFor(itemId: string): VoiceNoteMinutesTodoItemResult | null {
  return todosResults.value?.find((r) => r.item_id === itemId) ?? null
}

// ---- 删除 ----

async function removeMinutes(): Promise<void> {
  if (!minutes.value) return
  try {
    await apiDeleteVoiceNoteMinutes(props.noteId)
    minutes.value = null
    mode.value = 'view'
    draft.value = null
    todosResults.value = null
    deleteOpen.value = false
    toast.success(t('voiceNote.minutes.deletedToast'))
    emit('changed')
  } catch (e) {
    toast.error(errorMessage(e))
  }
}

/** topics / decisions 的行数（编辑态用） */
function linesCount(text: string): number {
  return splitLines(text).length
}
</script>

<template>
  <Card class="space-y-3 p-4" data-testid="minutes-card">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.minutes.title') }}</p>
      <Badge v-if="minutes" variant="neutral">{{ t(`voiceNote.minutes.source.${minutes.source}`) }}</Badge>
    </div>

    <!-- 加载中 -->
    <div v-if="loading" class="flex items-center gap-2 py-2 text-13 text-fg-secondary" data-testid="minutes-loading">
      <Spinner :size="16" />
      {{ t('common.loading') }}
    </div>

    <!-- 加载失败（有纪要但拉取失败）：给重试 -->
    <Alert
      v-else-if="loadError"
      variant="danger"
      :title="loadError"
      data-testid="minutes-load-error"
    >
      <Button variant="secondary" size="sm" data-testid="minutes-load-retry" @click="loadMinutes">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <!-- 无纪要：给生成入口（同步，可能几十秒；按钮转圈防重复点击） -->
    <div v-else-if="!minutes" class="space-y-2" data-testid="minutes-empty">
      <p class="text-13 text-fg-secondary">{{ t('voiceNote.minutes.emptyHint') }}</p>
      <Button
        :loading="generating"
        :disabled="!noteReady"
        data-testid="minutes-generate"
        @click="generate"
      >
        <Icon name="sparkles" :size="14" />
        {{ generating ? t('voiceNote.minutes.generating') : t('voiceNote.minutes.generate') }}
      </Button>
      <p v-if="generating" class="text-12 text-fg-placeholder">{{ t('voiceNote.minutes.generatingHint') }}</p>
    </div>

    <!-- 纪要展示 / 编辑 -->
    <template v-else>
      <!-- 浏览态 -->
      <div v-if="mode === 'view'" class="space-y-3" data-testid="minutes-view">
        <h3 class="text-16 font-semibold text-fg" data-testid="minutes-title">{{ minutes.title }}</h3>
        <p class="whitespace-pre-wrap text-14 leading-7 text-fg" data-testid="minutes-summary">
          {{ minutes.summary }}
        </p>

        <section v-if="minutes.topics.length" class="space-y-1.5">
          <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.minutes.topicsTitle') }}</p>
          <ul class="space-y-1">
            <li
              v-for="(topic, i) in minutes.topics"
              :key="i"
              class="text-14 leading-6 text-fg"
              :data-testid="`minutes-topic-${i}`"
            >
              {{ topic }}
            </li>
          </ul>
        </section>

        <section v-if="minutes.decisions.length" class="space-y-1.5">
          <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.minutes.decisionsTitle') }}</p>
          <ul class="space-y-1">
            <li
              v-for="(decision, i) in minutes.decisions"
              :key="i"
              class="text-14 leading-6 text-fg"
              :data-testid="`minutes-decision-${i}`"
            >
              {{ decision }}
            </li>
          </ul>
        </section>

        <!-- 待办事项：勾选后建为待办；已建成的显示标记、勾选框禁用 -->
        <section v-if="minutes.action_items.length" class="space-y-1.5">
          <p class="text-13 font-medium text-fg-secondary">{{ t('voiceNote.minutes.itemsTitle') }}</p>
          <ul class="space-y-2" data-testid="minutes-items">
            <li
              v-for="item in minutes.action_items"
              :key="item.id"
              class="rounded-control bg-panel-secondary px-3 py-2"
              :data-testid="`minutes-item-${item.id}`"
            >
              <div class="flex items-start gap-2.5">
                <Checkbox
                  :model-value="selectedItems.has(item.id)"
                  :disabled="isBuilt(item)"
                  :aria-label="t('voiceNote.minutes.selectItem')"
                  :data-testid="`minutes-item-select-${item.id}`"
                  @update:model-value="(v: boolean) => toggleItem(item.id, v)"
                />
                <div class="min-w-0 flex-1">
                  <p class="text-14 leading-6 text-fg">{{ item.title }}</p>
                  <div class="mt-0.5 flex flex-wrap items-center gap-2 text-12 text-fg-placeholder">
                    <span v-if="item.owner">{{ t('voiceNote.minutes.itemOwner', { owner: item.owner }) }}</span>
                    <span v-if="item.due_date">{{ t('voiceNote.minutes.itemDue', { date: toDateTimeInputValue(item.due_date).replace('T', ' ') }) }}</span>
                    <Badge v-if="isBuilt(item)" variant="primary" data-testid="minutes-item-built">
                      {{ t('voiceNote.minutes.itemBuilt') }}
                    </Badge>
                    <span
                      v-if="todoResultFor(item.id) && !todoResultFor(item.id)!.ok"
                      class="text-danger"
                      :data-testid="`minutes-item-failure-${item.id}`"
                    >
                      {{ todoResultFor(item.id)!.reason }}
                    </span>
                  </div>
                </div>
              </div>
            </li>
          </ul>
          <div class="flex items-center gap-2 pt-1">
            <Button
              variant="secondary"
              size="sm"
              :loading="todosCreating"
              data-testid="minutes-create-todos"
              @click="createTodos"
            >
              {{ t('voiceNote.minutes.createTodos', { count: selectedItems.size }) }}
            </Button>
            <p class="text-12 text-fg-placeholder">{{ t('voiceNote.minutes.createTodosHint') }}</p>
          </div>
        </section>

        <!-- 操作：编辑 / 重新生成（确认覆盖）/ 删除（确认） -->
        <div class="flex flex-wrap items-center gap-2 pt-1">
          <Button variant="secondary" size="sm" data-testid="minutes-edit" @click="startEdit">
            <Icon name="pencil" :size="14" />
            {{ t('common.edit') }}
          </Button>
          <Button
            variant="secondary"
            size="sm"
            :loading="generating"
            :disabled="!noteReady"
            data-testid="minutes-regenerate"
            @click="regenerateOpen = true"
          >
            <Icon name="refresh" :size="14" />
            {{ t('voiceNote.minutes.regenerate') }}
          </Button>
          <Button variant="ghost" size="sm" data-testid="minutes-delete" @click="deleteOpen = true">
            <Icon name="trash" :size="14" />
            {{ t('common.delete') }}
          </Button>
        </div>
      </div>

      <!-- 编辑态：整份提交（PUT） -->
      <form v-else class="space-y-3" novalidate data-testid="minutes-edit-form" @submit.prevent="saveEdit">
        <Alert v-if="editError" variant="danger" :title="editError" data-testid="minutes-edit-error" />
        <div class="space-y-1">
          <Label for="minutes-edit-title">{{ t('voiceNote.minutes.fieldTitle') }}</Label>
          <Input id="minutes-edit-title" v-model="draft!.title" :maxlength="200" data-testid="minutes-edit-title" />
        </div>
        <div class="space-y-1">
          <Label for="minutes-edit-summary">{{ t('voiceNote.minutes.fieldSummary') }}</Label>
          <Textarea id="minutes-edit-summary" v-model="draft!.summary" :rows="4" :maxlength="4000" data-testid="minutes-edit-summary" />
        </div>
        <div class="grid gap-3 md:grid-cols-2">
          <div class="space-y-1">
            <Label for="minutes-edit-topics">{{ t('voiceNote.minutes.fieldTopics') }}</Label>
            <Textarea
              id="minutes-edit-topics"
              v-model="draft!.topicsText"
              :rows="5"
              :placeholder="t('voiceNote.minutes.linesPlaceholder', { count: linesCount(draft!.topicsText) })"
              data-testid="minutes-edit-topics"
            />
          </div>
          <div class="space-y-1">
            <Label for="minutes-edit-decisions">{{ t('voiceNote.minutes.fieldDecisions') }}</Label>
            <Textarea
              id="minutes-edit-decisions"
              v-model="draft!.decisionsText"
              :rows="5"
              :placeholder="t('voiceNote.minutes.linesPlaceholder', { count: linesCount(draft!.decisionsText) })"
              data-testid="minutes-edit-decisions"
            />
          </div>
        </div>

        <!-- 待办事项编辑：标题必填，负责人与截止日期可选 -->
        <div class="space-y-2">
          <Label>{{ t('voiceNote.minutes.itemsTitle') }}</Label>
          <div
            v-for="(item, i) in draft!.items"
            :key="item.id || i"
            class="grid gap-2 rounded-control border border-line p-2.5 md:grid-cols-[1fr_120px_180px_auto]"
            :data-testid="`minutes-edit-item-${i}`"
          >
            <Input
              v-model="item.title"
              :maxlength="200"
              :placeholder="t('voiceNote.minutes.fieldItemTitle')"
              :aria-label="t('voiceNote.minutes.fieldItemTitle')"
              :data-testid="`minutes-edit-item-title-${i}`"
            />
            <Input
              v-model="item.owner"
              :maxlength="100"
              :placeholder="t('voiceNote.minutes.fieldItemOwner')"
              :aria-label="t('voiceNote.minutes.fieldItemOwner')"
              :data-testid="`minutes-edit-item-owner-${i}`"
            />
            <Input
              v-model="item.dueDate"
              type="datetime-local"
              :aria-label="t('voiceNote.minutes.fieldItemDue')"
              :data-testid="`minutes-edit-item-due-${i}`"
            />
            <Button
              type="button"
              variant="ghost"
              size="sm"
              :aria-label="t('voiceNote.minutes.removeItem')"
              :data-testid="`minutes-edit-item-remove-${i}`"
              @click="draft!.items.splice(i, 1)"
            >
              <Icon name="x" :size="14" />
            </Button>
          </div>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            data-testid="minutes-edit-item-add"
            @click="draft!.items.push({ id: '', title: '', owner: '', dueDate: '', todoId: null })"
          >
            {{ t('voiceNote.minutes.addItem') }}
          </Button>
        </div>

        <div class="flex items-center gap-2">
          <Button variant="ghost" :disabled="saving" data-testid="minutes-edit-cancel" @click="cancelEdit">
            {{ t('common.cancel') }}
          </Button>
          <Button type="submit" :loading="saving" data-testid="minutes-edit-save">
            {{ t('common.save') }}
          </Button>
        </div>
      </form>
    </template>

    <!-- 重新生成确认：会覆盖已编辑的内容 -->
    <Dialog
      :open="regenerateOpen"
      :title="t('voiceNote.minutes.regenerateConfirmTitle')"
      :description="t('voiceNote.minutes.regenerateConfirmBody')"
      @update:open="(v) => (v ? null : (regenerateOpen = false))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="generating" @click="regenerateOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button
          :loading="generating"
          data-testid="minutes-regenerate-confirm"
          @click="async () => { regenerateOpen = false; await generate() }"
        >
          {{ t('voiceNote.minutes.regenerate') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除确认 -->
    <Dialog
      :open="deleteOpen"
      :title="t('voiceNote.minutes.deleteConfirmTitle')"
      :description="t('voiceNote.minutes.deleteConfirmBody')"
      @update:open="(v) => (v ? null : (deleteOpen = false))"
    >
      <template #footer>
        <Button variant="ghost" @click="deleteOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" data-testid="minutes-delete-confirm" @click="removeMinutes">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>
  </Card>
</template>
