<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Input, Label, Select, Skeleton, Switch, Textarea } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiCreateMcpServer,
  apiDeleteMcpServer,
  apiDiscoverMcpServer,
  apiListMcpServers,
  apiUpdateMcpServer,
  type McpServer,
  type McpTransport,
} from '@/api/mcp'

/**
 * MCP 服务器页（F9）：登记 streamable_http / SSE 两种传输的服务器，
 * 「发现工具」连接服务器刷新工具清单（失败不进状态码，看 status 与
 * last_error）；删除被智能体引用时给出「有 N 个智能体在用」并允许级联。
 */
const { t } = useI18n()

const TRANSPORTS: McpTransport[] = ['streamable_http', 'sse']

const servers = ref<McpServer[]>([])
const loading = ref(true)
const listError = ref<string | null>(null)

const MAX_PAGE_SIZE = 100
const MAX_PAGES = 10

async function load() {
  loading.value = true
  listError.value = null
  try {
    const first = await apiListMcpServers({ page: 1, pageSize: MAX_PAGE_SIZE })
    const list = [...first.list]
    const totalPages = Math.min(Math.ceil(first.total / MAX_PAGE_SIZE), MAX_PAGES)
    for (let page = 2; page <= totalPages; page += 1) {
      const next = await apiListMcpServers({ page, pageSize: MAX_PAGE_SIZE })
      list.push(...next.list)
    }
    servers.value = list
  } catch (e) {
    listError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

onMounted(load)

// ---- 新建 / 编辑 ----
const dialogOpen = ref(false)
const editTarget = ref<McpServer | null>(null)
const form = reactive({
  name: '',
  description: '',
  transport: 'streamable_http' as McpTransport,
  url: '',
  authHeader: '',
  sensitive: false,
})
const formErrors = reactive<Record<string, string | undefined>>({})
const saving = ref(false)

function openCreate() {
  editTarget.value = null
  form.name = ''
  form.description = ''
  form.transport = 'streamable_http'
  form.url = ''
  form.authHeader = ''
  form.sensitive = false
  clearFormErrors()
  dialogOpen.value = true
}

function openEdit(server: McpServer) {
  editTarget.value = server
  form.name = server.name
  form.description = server.description
  form.transport = server.transport
  form.url = server.url
  // 鉴权头只写不读：留空表示不修改，掩码单独展示
  form.authHeader = ''
  form.sensitive = server.sensitive
  clearFormErrors()
  dialogOpen.value = true
}

function clearFormErrors() {
  for (const key of Object.keys(formErrors)) formErrors[key] = undefined
}

function validate(): boolean {
  clearFormErrors()
  if (!form.name.trim()) formErrors.name = t('mcp.errorNameRequired')
  if (!form.url.trim()) {
    formErrors.url = t('mcp.errorUrlRequired')
  } else {
    try {
      const parsed = new URL(form.url.trim())
      if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
        formErrors.url = t('mcp.errorUrlInvalid')
      }
    } catch {
      formErrors.url = t('mcp.errorUrlInvalid')
    }
  }
  return !formErrors.name && !formErrors.url
}

async function save() {
  if (!validate() || saving.value) return
  saving.value = true
  formErrors.form = undefined
  try {
    const saved = editTarget.value
      ? await apiUpdateMcpServer(editTarget.value.id, {
          name: form.name.trim(),
          description: form.description.trim(),
          transport: form.transport,
          url: form.url.trim(),
          // 鉴权头只写：留空不传即保持不变
          ...(form.authHeader ? { authHeader: form.authHeader } : {}),
          sensitive: form.sensitive,
        })
      : await apiCreateMcpServer({
          name: form.name.trim(),
          description: form.description.trim(),
          transport: form.transport,
          url: form.url.trim(),
          ...(form.authHeader ? { authHeader: form.authHeader } : {}),
          sensitive: form.sensitive,
        })
    dialogOpen.value = false
    toast.success(t('mcp.savedToast'))
    // 保存后用响应原位替换，避免整表重拉
    const index = servers.value.findIndex((s) => s.id === saved.id)
    if (index >= 0) servers.value[index] = saved
    else await load()
  } catch (e) {
    formErrors.form = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    saving.value = false
  }
}

// ---- 发现工具 ----
/** 每行的发现状态：进行中 / HTTP 错误（SSRF 拒绝、太频繁等） */
const discoverState = reactive<Record<string, { loading: boolean; error: string | null }>>({})
/** 展开查看工具清单的行（发现成功后自动展开；也提供独立的展开入口） */
const expandedId = ref<string | null>(null)

/** 13602（地址被 SSRF 防护拒绝）与 13603（发现太频繁）用界面文案说明 */
function discoverErrorMessage(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === '13602') return t('mcp.discoverRejectedAddress')
    if (e.code === '13603') return t('mcp.discoverTooFrequent')
    return e.message
  }
  return t('common.error')
}

async function discover(server: McpServer) {
  if (discoverState[server.id]?.loading) return
  discoverState[server.id] = { loading: true, error: null }
  expandedId.value = server.id
  try {
    const updated = await apiDiscoverMcpServer(server.id)
    const index = servers.value.findIndex((s) => s.id === server.id)
    if (index >= 0) servers.value[index] = updated
    if (updated.status === 'error') {
      // 连接失败不进状态码：200 + status=error + last_error
      toast.error(updated.lastError ?? t('mcp.discoverFailedGeneric'))
    } else {
      toast.success(t('mcp.discoverSuccessToast', { count: updated.tools.length }))
    }
  } catch (e) {
    discoverState[server.id] = { loading: false, error: discoverErrorMessage(e) }
    return
  }
  discoverState[server.id] = { loading: false, error: null }
}

function toggleExpand(id: string) {
  expandedId.value = expandedId.value === id ? null : id
}

/** 参数 schema 的只读展示：一行一个属性名与类型 */
function schemaSummary(server: McpServer): Record<string, string> {
  const out: Record<string, string> = {}
  for (const tool of server.tools) {
    const props = tool.inputSchema['properties']
    if (props && typeof props === 'object' && !Array.isArray(props)) {
      out[tool.name] = Object.keys(props)
        .map((key) => {
          const def = (props as Record<string, Record<string, unknown>>)[key]
          const type = def && typeof def['type'] === 'string' ? def['type'] : '?'
          return `${key}: ${type}`
        })
        .join('、')
    } else {
      out[tool.name] = ''
    }
  }
  return out
}

/**
 * 每个服务器的参数摘要按服务器 id 预先算好：之前在模板里对每个工具调一次
 * schemaSummary(server)，展开一个服务器是 O(工具数²) 的重复计算
 */
const schemaSummaries = computed<Record<string, Record<string, string>>>(() => {
  const out: Record<string, Record<string, string>> = {}
  for (const server of servers.value) out[server.id] = schemaSummary(server)
  return out
})

// ---- 删除 ----
const deleteTarget = ref<McpServer | null>(null)
const deleting = ref(false)
const conflictTarget = ref<McpServer | null>(null)
const conflictCount = ref(0)
const cascading = ref(false)

async function confirmDelete() {
  const target = deleteTarget.value
  if (!target || deleting.value) return
  deleting.value = true
  try {
    await apiDeleteMcpServer(target.id)
    deleteTarget.value = null
    toast.success(t('mcp.deletedToast'))
    await load()
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      // 契约 13604：data.agent_count 是引用它的智能体数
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

async function confirmCascadeDelete() {
  const target = conflictTarget.value
  if (!target || cascading.value) return
  cascading.value = true
  try {
    await apiDeleteMcpServer(target.id, true)
    conflictTarget.value = null
    toast.success(t('mcp.cascadeDeletedToast', { count: conflictCount.value }))
    await load()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
    conflictTarget.value = null
  } finally {
    cascading.value = false
  }
}

const STATUS_VARIANT: Record<McpServer['status'], 'primary' | 'neutral' | 'danger'> = {
  ok: 'primary',
  never_connected: 'neutral',
  error: 'danger',
}

const emptyState = computed(() => !loading.value && !listError.value && servers.value.length === 0)
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('mcp.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('mcp.subtitle') }}</p>
      </div>
      <Button data-testid="mcp-create" @click="openCreate">
        <Icon name="plus" :size="16" />
        {{ t('mcp.create') }}
      </Button>
    </div>

    <div v-if="loading" class="space-y-2" data-testid="mcp-loading">
      <Skeleton v-for="i in 3" :key="i" class="h-16 w-full" />
    </div>

    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="mcp-error">
      <Button variant="secondary" size="sm" data-testid="mcp-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <Card v-else-if="emptyState" class="space-y-2 p-6 text-center" data-testid="mcp-empty">
      <Icon name="monitor" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('mcp.emptyTitle') }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">{{ t('mcp.emptyBody') }}</p>
      <Button variant="secondary" size="sm" @click="openCreate">{{ t('mcp.create') }}</Button>
    </Card>

    <template v-else>
      <ul class="space-y-2" data-testid="mcp-list">
        <li v-for="server in servers" :key="server.id" :data-testid="`mcp-item-${server.id}`">
          <Card class="space-y-2 p-4">
            <div class="flex items-start gap-3">
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-1.5">
                  <h3 class="min-w-0 truncate text-15 font-medium text-fg">{{ server.name }}</h3>
                  <Badge variant="neutral">{{ t(`mcp.transport.${server.transport}`) }}</Badge>
                  <Badge :variant="STATUS_VARIANT[server.status]">
                    {{ t(`mcp.status.${server.status}`) }}
                  </Badge>
                  <Badge v-if="server.sensitive" variant="warning">
                    {{ t('mcp.sensitiveBadge') }}
                  </Badge>
                </div>
                <p v-if="server.description" class="mt-1 line-clamp-2 text-13 text-fg-secondary">
                  {{ server.description }}
                </p>
                <p class="mt-1 break-all text-12 text-fg-placeholder">{{ server.url }}</p>
                <p class="mt-1 text-12 text-fg-placeholder">
                  {{ t('mcp.toolCount', { count: server.tools.length }) }}
                  <template v-if="server.discoveredAt">
                    · {{ t('mcp.discoveredAt') }}
                    {{ new Date(server.discoveredAt).toLocaleString() }}
                  </template>
                </p>
                <p
                  v-if="server.hasAuthHeader"
                  class="mt-1 text-12 text-fg-placeholder"
                  :data-testid="`mcp-auth-masked-${server.id}`"
                >
                  {{ t('mcp.authMasked', { masked: server.authHeaderMasked ?? '' }) }}
                </p>
                <!-- 失败原因常显：不依赖展开区，刷新后也能看到上次发现失败的原因 -->
                <p
                  v-if="server.status === 'error' && server.lastError"
                  class="mt-1 text-12 text-danger"
                  :data-testid="`mcp-last-error-${server.id}`"
                >
                  {{ t('mcp.lastError') }}{{ server.lastError }}
                </p>
              </div>
              <div class="flex shrink-0 items-center gap-1">
                <!-- 独立的展开入口：刷新后不开「发现工具」也能查看已发现的清单 -->
                <Button
                  variant="secondary"
                  size="sm"
                  :data-testid="`mcp-toggle-${server.id}`"
                  @click="toggleExpand(server.id)"
                >
                  <Icon name="chevronDown" :size="14" />
                  {{ expandedId === server.id ? t('mcp.hideTools') : t('mcp.viewTools') }}
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  :loading="discoverState[server.id]?.loading"
                  :data-testid="`mcp-discover-${server.id}`"
                  @click="discover(server)"
                >
                  <Icon name="refresh" :size="14" />
                  {{ t('mcp.discover') }}
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  :aria-label="t('common.edit')"
                  :data-testid="`mcp-edit-${server.id}`"
                  @click="openEdit(server)"
                >
                  <Icon name="pencil" :size="14" />
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  :aria-label="t('common.delete')"
                  :data-testid="`mcp-delete-${server.id}`"
                  @click="deleteTarget = server"
                >
                  <Icon name="trash" :size="14" />
                </Button>
              </div>
            </div>

            <!-- 发现结果：HTTP 错误（SSRF 拒绝 / 太频繁等）就地说明 -->
            <Alert
              v-if="discoverState[server.id]?.error"
              variant="danger"
              :title="discoverState[server.id]!.error!"
              :data-testid="`mcp-discover-error-${server.id}`"
            />

            <!-- 工具清单：名称、描述与参数 schema 只读展示 -->
            <div
              v-if="expandedId === server.id"
              class="space-y-1.5 rounded-card border border-line p-3"
              :data-testid="`mcp-tools-${server.id}`"
            >
              <div class="flex items-center justify-between">
                <p class="text-12 font-medium text-fg-secondary">{{ t('mcp.toolsTitle') }}</p>
                <Button variant="ghost" size="sm" :aria-label="t('common.close')" @click="toggleExpand(server.id)">
                  <Icon name="x" :size="14" />
                </Button>
              </div>
              <p v-if="server.tools.length === 0" class="text-13 text-fg-placeholder">
                {{ t('mcp.noTools') }}
              </p>
              <ul v-else class="space-y-1.5">
                <li
                  v-for="tool in server.tools"
                  :key="tool.name"
                  class="rounded-control bg-panel-secondary px-2.5 py-2"
                  :data-testid="`mcp-tool-${server.id}-${tool.name}`"
                >
                  <p class="text-13 font-medium text-fg">{{ tool.name }}</p>
                  <p v-if="tool.description" class="mt-0.5 text-12 leading-4 text-fg-secondary">
                    {{ tool.description }}
                  </p>
                  <p
                    v-if="schemaSummaries[server.id]?.[tool.name]"
                    class="mt-0.5 break-all font-mono text-12 leading-4 text-fg-placeholder"
                  >
                    {{ schemaSummaries[server.id]?.[tool.name] }}
                  </p>
                </li>
              </ul>
            </div>
          </Card>
        </li>
      </ul>
    </template>

    <!-- 新建 / 编辑对话框：界面只出现两种传输方式 -->
    <Dialog
      :open="dialogOpen"
      :title="editTarget ? t('mcp.editTitle', { name: editTarget.name }) : t('mcp.createTitle')"
      @update:open="(v) => (v ? null : (dialogOpen = false))"
    >
      <form class="space-y-4" data-testid="mcp-form" novalidate @submit.prevent="save">
        <div class="space-y-1.5">
          <Label for="mcp-name">{{ t('mcp.fieldName') }}</Label>
          <Input
            id="mcp-name"
            v-model="form.name"
            :maxlength="64"
            :placeholder="t('mcp.fieldNamePlaceholder')"
            :invalid="Boolean(formErrors.name)"
            data-testid="mcp-name"
          />
          <p v-if="formErrors.name" class="text-12 text-danger">{{ formErrors.name }}</p>
        </div>
        <div class="space-y-1.5">
          <Label for="mcp-description">{{ t('mcp.fieldDescription') }}</Label>
          <Textarea
            id="mcp-description"
            v-model="form.description"
            :rows="2"
            :maxlength="1024"
            :placeholder="t('mcp.fieldDescriptionPlaceholder')"
          />
        </div>
        <div class="grid gap-4 sm:grid-cols-2">
          <div class="space-y-1.5">
            <Label for="mcp-transport">{{ t('mcp.fieldTransport') }}</Label>
            <Select
              id="mcp-transport"
              :model-value="form.transport"
              :items="TRANSPORTS.map((tr) => ({ value: tr, label: t(`mcp.transport.${tr}`) }))"
              :aria-label="t('mcp.fieldTransport')"
              data-testid="mcp-transport"
              @update:model-value="(v) => (form.transport = v as McpTransport)"
            />
          </div>
          <div class="space-y-1.5">
            <Label for="mcp-url">{{ t('mcp.fieldUrl') }}</Label>
            <Input
              id="mcp-url"
              v-model="form.url"
              :maxlength="2048"
              placeholder="https://mcp.example.com/mcp"
              :invalid="Boolean(formErrors.url)"
              data-testid="mcp-url"
            />
            <p v-if="formErrors.url" class="text-12 text-danger">{{ formErrors.url }}</p>
          </div>
        </div>
        <div class="space-y-1.5">
          <Label for="mcp-auth-header">{{ t('mcp.fieldAuthHeader') }}</Label>
          <Input
            id="mcp-auth-header"
            v-model="form.authHeader"
            type="password"
            :maxlength="2048"
            :placeholder="editTarget ? t('mcp.authEditPlaceholder') : t('mcp.authPlaceholder')"
            data-testid="mcp-auth-header"
          />
          <p class="text-12 text-fg-placeholder">
            {{
              editTarget
                ? editTarget.hasAuthHeader
                  ? t('mcp.authEditHint', { masked: editTarget.authHeaderMasked ?? '' })
                  : t('mcp.authEditNone')
                : t('mcp.authHint')
            }}
          </p>
        </div>
        <div class="flex items-start justify-between gap-4">
          <span class="min-w-0">
            <Label for="mcp-sensitive">{{ t('mcp.fieldSensitive') }}</Label>
            <p class="mt-0.5 text-12 leading-4 text-fg-secondary">{{ t('mcp.sensitiveHint') }}</p>
          </span>
          <Switch
            id="mcp-sensitive"
            :model-value="form.sensitive"
            data-testid="mcp-sensitive"
            @update:checked="form.sensitive = $event"
          />
        </div>
        <Alert v-if="formErrors.form" variant="danger" :title="formErrors.form" data-testid="mcp-form-error" />
      </form>
      <template #footer>
        <Button variant="ghost" :disabled="saving" @click="dialogOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button :loading="saving" data-testid="mcp-save" @click="save">
          {{ t('common.save') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除确认 -->
    <Dialog
      :open="deleteTarget !== null"
      :title="t('mcp.deleteConfirmTitle')"
      :description="deleteTarget ? t('mcp.deleteConfirmBody', { name: deleteTarget.name }) : ''"
      @update:open="(v) => (v ? null : (deleteTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deleting" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleting" data-testid="mcp-delete-confirm" @click="confirmDelete">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 引用冲突：有 N 个智能体在用，可选级联删除 -->
    <Dialog
      :open="conflictTarget !== null"
      :title="t('mcp.conflictTitle')"
      :description="
        conflictTarget ? t('mcp.conflictBody', { name: conflictTarget.name, count: conflictCount }) : ''
      "
      @update:open="(v) => (v ? null : (conflictTarget = null))"
    >
      <template #footer>
        <!-- 级联进行中取消也要禁用：关掉对话框后删除仍在后台继续，状态会与界面脱节 -->
        <Button variant="ghost" :disabled="cascading" data-testid="mcp-conflict-cancel" @click="conflictTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="cascading"
          data-testid="mcp-conflict-cascade"
          @click="confirmCascadeDelete"
        >
          {{ t('mcp.conflictCascade') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
