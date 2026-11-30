<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import { apiDeleteTool, apiListTools, type Tool } from '@/api/tools'
import ToolForm from '@/components/tools/ToolForm.vue'
import ToolImportDialog from '@/components/tools/ToolImportDialog.vue'
import ToolTestPanel from '@/components/tools/ToolTestPanel.vue'

/**
 * 工具管理页（F8）：自定义 HTTP 工具的列表、新建 / 编辑（可视化配置）、
 * 从 OpenAPI 导入、试调与删除。删除被智能体启用时给出「有 N 个智能体在用」
 * 并允许级联（先取消引用再删）。
 */
const { t } = useI18n()

const tools = ref<Tool[]>([])
const loading = ref(true)
const listError = ref<string | null>(null)

/** 后端 page_size 上限；分页取全的防御性封顶 */
const MAX_PAGE_SIZE = 100
const MAX_PAGES = 10

async function load() {
  loading.value = true
  listError.value = null
  try {
    const first = await apiListTools({ page: 1, pageSize: MAX_PAGE_SIZE })
    const list = [...first.list]
    const totalPages = Math.min(Math.ceil(first.total / MAX_PAGE_SIZE), MAX_PAGES)
    for (let page = 2; page <= totalPages; page += 1) {
      const next = await apiListTools({ page, pageSize: MAX_PAGE_SIZE })
      list.push(...next.list)
    }
    tools.value = list
  } catch (e) {
    listError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

onMounted(load)

// ---- 新建 / 编辑 ----
const createOpen = ref(false)
const editTarget = ref<Tool | null>(null)

function onSaved() {
  createOpen.value = false
  editTarget.value = null
  toast.success(t('tools.savedToast'))
  void load()
}

// ---- 导入 ----
const importOpen = ref(false)

// ---- 试调 ----
const testTarget = ref<Tool | null>(null)

// ---- 删除 ----
const deleteTarget = ref<Tool | null>(null)
const deleting = ref(false)
/** 删除保护：409/13104 时的「有 N 个智能体在用」确认框 */
const conflictTarget = ref<Tool | null>(null)
const conflictCount = ref(0)
const cascading = ref(false)

async function confirmDelete() {
  const target = deleteTarget.value
  if (!target || deleting.value) return
  deleting.value = true
  try {
    await apiDeleteTool(target.id)
    deleteTarget.value = null
    toast.success(t('tools.deletedToast'))
    await load()
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      // 契约 13104：data.agent_count 是启用它的智能体数
      const data = e.data as { agent_count?: number } | undefined
      conflictTarget.value = target
      conflictCount.value = Number(data?.agent_count ?? 0)
      deleteTarget.value = null
    } else {
      toast.error(e instanceof ApiError ? e.message : t('common.error'))
      deleteTarget.value = null
    }
  } finally {
    deleting.value = false
  }
}

/** 级联删除：先从启用它的智能体上取消引用再删（cascade=true） */
async function confirmCascadeDelete() {
  const target = conflictTarget.value
  if (!target || cascading.value) return
  cascading.value = true
  try {
    await apiDeleteTool(target.id, true)
    conflictTarget.value = null
    toast.success(t('tools.cascadeDeletedToast', { count: conflictCount.value }))
    await load()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
    conflictTarget.value = null
  } finally {
    cascading.value = false
  }
}

/** 请求方法与路径摘要：如 GET /weather/{city}；路径为空显示 / */
function requestSummary(tool: Tool): string {
  return `${tool.definition.method} ${tool.definition.path || '/'}`
}

const emptyState = computed(() => !loading.value && !listError.value && tools.value.length === 0)
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('tools.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('tools.subtitle') }}</p>
      </div>
      <div class="flex shrink-0 gap-2">
        <Button variant="secondary" data-testid="tools-import" @click="importOpen = true">
          <Icon name="arrowUp" :size="16" />
          {{ t('tools.import') }}
        </Button>
        <Button data-testid="tools-create" @click="createOpen = true">
          <Icon name="plus" :size="16" />
          {{ t('tools.create') }}
        </Button>
      </div>
    </div>

    <!-- 加载态 -->
    <div v-if="loading" class="space-y-2" data-testid="tools-loading">
      <Skeleton v-for="i in 3" :key="i" class="h-16 w-full" />
    </div>

    <!-- 失败可重试 -->
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="tools-error">
      <Button variant="secondary" size="sm" data-testid="tools-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <!-- 空态 -->
    <Card v-else-if="emptyState" class="space-y-2 p-6 text-center" data-testid="tools-empty">
      <Icon name="zap" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('tools.emptyTitle') }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">{{ t('tools.emptyBody') }}</p>
      <Button variant="secondary" size="sm" @click="createOpen = true">
        {{ t('tools.create') }}
      </Button>
    </Card>

    <!-- 列表 -->
    <template v-else>
      <ul class="space-y-2" data-testid="tools-list">
        <li v-for="tool in tools" :key="tool.id" :data-testid="`tool-item-${tool.id}`">
          <Card class="flex items-start gap-3 p-4">
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-1.5">
                <h3 class="min-w-0 truncate text-15 font-medium text-fg">
                  {{ tool.displayName }}
                </h3>
                <Badge variant="neutral">{{ tool.name }}</Badge>
                <Badge v-if="tool.sensitive" variant="warning">
                  {{ t('tools.sensitiveBadge') }}
                </Badge>
                <Badge :variant="tool.hasApiKey ? 'primary' : 'neutral'">
                  {{ tool.hasApiKey ? t('tools.keyConfigured') : t('tools.keyMissing') }}
                </Badge>
              </div>
              <p v-if="tool.description" class="mt-1 line-clamp-2 text-13 text-fg-secondary">
                {{ tool.description }}
              </p>
              <p class="mt-1 text-12 tabular-nums text-fg-placeholder">
                {{ requestSummary(tool) }}
              </p>
            </div>
            <div class="flex shrink-0 items-center gap-1">
              <Button
                variant="ghost"
                size="sm"
                :aria-label="t('tools.test')"
                :title="t('tools.test')"
                :data-testid="`tool-test-open-${tool.id}`"
                @click="testTarget = tool"
              >
                <Icon name="zap" :size="14" />
              </Button>
              <Button
                variant="ghost"
                size="sm"
                :aria-label="t('common.edit')"
                :data-testid="`tool-edit-${tool.id}`"
                @click="editTarget = tool"
              >
                <Icon name="pencil" :size="14" />
              </Button>
              <Button
                variant="ghost"
                size="sm"
                :aria-label="t('common.delete')"
                :data-testid="`tool-delete-${tool.id}`"
                @click="deleteTarget = tool"
              >
                <Icon name="trash" :size="14" />
              </Button>
            </div>
          </Card>
        </li>
      </ul>
    </template>

    <!-- 新建 / 编辑表单：内容较长，对话框本身可滚动 -->
    <Dialog
      :open="createOpen || editTarget !== null"
      :title="editTarget ? t('tools.editTitle', { name: editTarget.displayName }) : t('tools.createTitle')"
      :description="t('tools.formDialogDescription')"
      @update:open="(v) => (v ? null : ((createOpen = false), (editTarget = null)))"
    >
      <ToolForm :key="editTarget?.id ?? 'new'" :tool="editTarget" @saved="onSaved" />
    </Dialog>

    <!-- 从 OpenAPI 导入 -->
    <ToolImportDialog v-model:open="importOpen" @imported="() => void load()" />

    <!-- 试调面板 -->
    <Dialog
      :open="testTarget !== null"
      :title="testTarget ? t('tools.testTitle', { name: testTarget.displayName }) : ''"
      :description="t('tools.testDialogDescription')"
      @update:open="(v) => (v ? null : (testTarget = null))"
    >
      <ToolTestPanel v-if="testTarget" :key="testTarget.id" :tool="testTarget" />
    </Dialog>

    <!-- 删除确认 -->
    <Dialog
      :open="deleteTarget !== null"
      :title="t('tools.deleteConfirmTitle')"
      :description="deleteTarget ? t('tools.deleteConfirmBody', { name: deleteTarget.displayName }) : ''"
      @update:open="(v) => (v ? null : (deleteTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deleting" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleting" data-testid="tool-delete-confirm" @click="confirmDelete">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 引用冲突：有 N 个智能体在用，可选级联删除 -->
    <Dialog
      :open="conflictTarget !== null"
      :title="t('tools.conflictTitle')"
      :description="
        conflictTarget
          ? t('tools.conflictBody', { name: conflictTarget.displayName, count: conflictCount })
          : ''
      "
      @update:open="(v) => (v ? null : (conflictTarget = null))"
    >
      <template #footer>
        <!-- 级联进行中取消也要禁用：关掉对话框后删除仍在后台继续，状态会与界面脱节 -->
        <Button
          variant="ghost"
          :disabled="cascading"
          data-testid="tool-conflict-cancel"
          @click="conflictTarget = null"
        >
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="cascading"
          data-testid="tool-conflict-cascade"
          @click="confirmCascadeDelete"
        >
          {{ t('tools.conflictCascade') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
