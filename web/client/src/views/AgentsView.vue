<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiCloneAgent,
  apiDeleteAgent,
  apiGetAgent,
  apiImportAgent,
  apiListAgents,
  readAgentExportFile,
  type Agent,
} from '@/api/agents'
import AgentAvatar from '@/components/agents/AgentAvatar.vue'
import AgentFamiliarityBadge from '@/components/agents/AgentFamiliarityBadge.vue'
import { apiListProviders, type Provider } from '@/api/providers'
import { formatToolRef, loadToolNameMaps, type ToolNameMaps } from '@/components/tools/toolRefs'
import { onSyncAgentUpdated } from '@/stores/sync'
import { agentAccentVars } from '@/lib/agents/theme'

/**
 * 智能体列表：内置与我的两区。
 * 内置可查看与克隆；我的可编辑与删除。
 * 克隆失败最常见的场景是没有对话渠道（后端会说明），此时给出到服务渠道的引导。
 * 「导入」（C6）：从导出的 JSON 文件新建自定义智能体。
 */
const { t } = useI18n()
const router = useRouter()

const agents = ref<Agent[]>([])
const loading = ref(true)
const error = ref<string | null>(null)
const cloneError = ref<string | null>(null)

const chatProviders = ref<Provider[]>([])

/** 工具与 MCP 服务器映射：把 enabled_tools 里的 custom:/mcp: 引用翻成名称 */
const toolMaps = ref<ToolNameMaps | null>(null)
/** 映射加载失败时退化成原样显示，不把引用误标成失效 */
const toolMapsFailed = ref(false)

const cloning = ref(false)
const deletingAgent = ref<Agent | null>(null)
const deleting = ref(false)
/** 删除保护（契约第三批预览）：409 + data.conversation_count 时的确认框 */
const conflictAgent = ref<Agent | null>(null)
const conflictCount = ref(0)
const forcing = ref(false)

const builtinAgents = computed(() => agents.value.filter((a) => a.isBuiltin))
const myAgents = computed(() => agents.value.filter((a) => !a.isBuiltin))

async function load() {
  loading.value = true
  error.value = null
  try {
    const [page, providers] = await Promise.all([
      apiListAgents({ page: 1, pageSize: 100 }),
      apiListProviders({ page: 1, pageSize: 100 }),
    ])
    agents.value = page.list
    // 只列启用中的渠道：停用的渠道不参与解析，选了也调不通
    chatProviders.value = providers.list.filter((p) => p.status === 'enabled')
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void load()
  // 非阻塞：映射只影响徽标文案，加载失败不影响列表本身
  loadToolNameMaps()
    .then((maps) => (toolMaps.value = maps))
    .catch(() => (toolMapsFailed.value = true))
})

// ---- 智能体形象实时刷新（agent.updated） ----
// AI 生成头像的后台任务完成时的广播：重新拉取该智能体并原位替换列表项，
// 头像与主题色即刷新；列表里没有它（其它页删过等）时是空操作。失败静默

const unsubscribeAgentUpdated = onSyncAgentUpdated(async (agentId) => {
  try {
    const fresh = await apiGetAgent(agentId)
    const index = agents.value.findIndex((agent) => agent.id === agentId)
    if (index >= 0) agents.value.splice(index, 1, fresh)
  } catch {
    /* 静默：单个小刷新失败不值得打扰用户 */
  }
})

onBeforeUnmount(() => {
  unsubscribeAgentUpdated()
})

function toolLabel(tool: string) {
  return formatToolRef(tool, toolMaps.value, toolMapsFailed.value, t)
}

async function clone(agent: Agent) {
  cloneError.value = null
  cloning.value = true
  try {
    const cloned = await apiCloneAgent(agent.id)
    toast.success(t('agents.cloneSuccess', { name: cloned.name }))
    // 克隆后进入可编辑状态
    router.push({ name: 'agent-detail', params: { id: cloned.id } })
  } catch (e) {
    cloneError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    cloning.value = false
  }
}

/** 克隆失败是不是因为缺对话渠道（后端业务码 11403 或文案提示） */
const cloneErrorNeedsProvider = computed(
  () => cloneError.value !== null && /渠道/.test(cloneError.value),
)

async function confirmDelete() {
  if (!deletingAgent.value) return
  deleting.value = true
  try {
    await apiDeleteAgent(deletingAgent.value.id)
    toast.success(t('agents.deleteSuccess'))
    deletingAgent.value = null
    await load()
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      // 有会话在用：弹出「取消 / 连同会话一起删除」确认框
      const data = e.data as { conversation_count?: number } | undefined
      conflictAgent.value = deletingAgent.value
      conflictCount.value = Number(data?.conversation_count ?? 0)
      deletingAgent.value = null
    } else {
      error.value = e instanceof ApiError ? e.message : t('common.error')
      deletingAgent.value = null
    }
  } finally {
    deleting.value = false
  }
}

/** 连同会话一起删除（force=true） */
async function confirmForceDelete() {
  const agent = conflictAgent.value
  if (!agent) return
  forcing.value = true
  try {
    await apiDeleteAgent(agent.id, true)
    toast.success(t('agents.forceDeleteSuccess', { count: conflictCount.value }))
    conflictAgent.value = null
    await load()
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : t('common.error')
    conflictAgent.value = null
  } finally {
    forcing.value = false
  }
}

// ---- 导入（C6）：先本地校验 JSON 形状，再交给后端建新智能体 ----

const importInput = ref<HTMLInputElement | null>(null)
const importing = ref(false)
/** 导入失败说明走页内 Alert：与同页其它错误一致，toast 3 秒后消失来不及对照 */
const importError = ref<string | null>(null)

function pickImportFile() {
  importInput.value?.click()
}

async function onImportFile(file: File | undefined | null) {
  if (!file || importing.value) return
  importError.value = null
  importing.value = true
  try {
    // 前置校验：大小在限、合法 JSON、format 为 agentmate.agent、version 为 1
    const document = await readAgentExportFile(file)
    const created = await apiImportAgent(document)
    toast.success(t('agents.importSuccess', { name: created.name }))
    // 成功后跳到新智能体的编辑页
    void router.push({ name: 'agent-detail', params: { id: created.id } })
  } catch (e) {
    // 非法文件（前端校验）与后端拒绝（版本不匹配、名称不合法等）都用后端/前端的中文说明
    importError.value = e instanceof ApiError ? e.message : t('agents.importFailed')
  } finally {
    importing.value = false
  }
}
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-6 px-4 py-6 md:px-6">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('agents.listTitle') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('agents.listSubtitle') }}</p>
      </div>
      <div class="flex items-center gap-2">
        <Button
          variant="secondary"
          :loading="importing"
          data-testid="agent-import"
          @click="pickImportFile"
        >
          <Icon name="arrowUp" :size="16" />
          {{ t('agents.import') }}
        </Button>
        <Button @click="router.push({ name: 'agent-new' })">
          <Icon name="plus" :size="16" />
          {{ t('agents.create') }}
        </Button>
      </div>
    </div>

    <!-- 导入文件选择：只接受 .json；读取与校验都在本地完成后才发请求 -->
    <input
      ref="importInput"
      type="file"
      accept=".json,application/json"
      class="hidden"
      :aria-hidden="true"
      data-testid="agent-import-input"
      @change="
        (event) => {
          const target = event.target as HTMLInputElement
          void onImportFile(target.files?.[0])
          target.value = ''
        }
      "
    />

    <Alert v-if="error" variant="danger" :title="error" />

    <!-- 克隆失败提示；缺渠道时附引导链接 -->
    <Alert
      v-if="cloneError"
      :variant="cloneErrorNeedsProvider ? 'warning' : 'danger'"
      :title="cloneError"
    >
      <template v-if="cloneErrorNeedsProvider">
        {{ t('agents.cloneNoProviderBody') }}
        <RouterLink to="/settings/providers" class="font-medium text-link hover:underline">
          {{ t('agents.noProviderAction') }}
        </RouterLink>
      </template>
    </Alert>

    <!-- 导入失败说明：页内 Alert 而不是一闪而过的 toast，方便对照修改文件 -->
    <Alert
      v-if="importError"
      variant="danger"
      :title="importError"
      data-testid="agent-import-error"
    />

    <div v-if="loading" class="grid gap-3 md:grid-cols-2">
      <Skeleton v-for="i in 4" :key="i" class="h-36 w-full" />
    </div>

    <template v-else>
      <section class="space-y-3">
        <h2 class="text-15 font-medium text-fg-secondary">{{ t('agents.builtinSection') }}</h2>
        <ul class="grid gap-3 md:grid-cols-2">
          <li v-for="agent in builtinAgents" :key="agent.id">
            <Card class="flex h-full flex-col gap-2 p-4" :style="agentAccentVars(agent.themeColor)">
              <div class="flex items-start justify-between gap-2">
                <div class="flex min-w-0 items-center gap-2.5">
                  <AgentAvatar
                    :name="agent.name"
                    :avatar-url="agent.avatarUrl"
                    :theme-color="agent.themeColor"
                    :size="36"
                  />
                  <h3
                    class="min-w-0 truncate text-15 font-medium"
                    :class="agent.themeColor ? 'text-primary' : 'text-fg'"
                  >
                    {{ agent.name }}
                  </h3>
                </div>
                <!-- 熟悉度徽标独立加载，失败静默不显示 -->
                <div class="flex shrink-0 items-center gap-1.5">
                  <AgentFamiliarityBadge :agent-id="agent.id" />
                  <Badge variant="primary">{{ t('agents.builtinBadge') }}</Badge>
                </div>
              </div>
              <p class="line-clamp-2 min-h-10 text-13 text-fg-secondary">
                {{ agent.description || t('agents.noDescription') }}
              </p>
              <div v-if="agent.enabledTools.length" class="flex flex-wrap gap-1.5">
                <Badge v-for="tool in agent.enabledTools" :key="tool">
                  {{ toolLabel(tool) }}
                </Badge>
              </div>
              <div class="mt-auto flex justify-end gap-2 border-t border-line pt-3">
                <Button variant="secondary" size="sm" :disabled="cloning" @click="clone(agent)">
                  <Icon name="copy" :size="14" />
                  {{ t('agents.clone') }}
                </Button>
                <RouterLink
                  :to="{ name: 'agent-detail', params: { id: agent.id } }"
                  class="inline-flex h-8 items-center rounded-control border border-line bg-panel px-3 text-13 font-medium text-fg transition-colors duration-150 hover:bg-panel-secondary"
                >
                  {{ t('agents.view') }}
                </RouterLink>
              </div>
            </Card>
          </li>
        </ul>
      </section>

      <section class="space-y-3">
        <h2 class="text-15 font-medium text-fg-secondary">{{ t('agents.mySection') }}</h2>
        <Card v-if="myAgents.length === 0" class="p-6 text-center">
          <p class="text-14 text-fg-secondary">{{ t('agents.myEmpty') }}</p>
        </Card>
        <ul v-else class="grid gap-3 md:grid-cols-2">
          <li v-for="agent in myAgents" :key="agent.id">
            <Card class="flex h-full flex-col gap-2 p-4" :style="agentAccentVars(agent.themeColor)">
              <div class="flex items-start justify-between gap-2">
                <div class="flex min-w-0 items-center gap-2.5">
                  <AgentAvatar
                    :name="agent.name"
                    :avatar-url="agent.avatarUrl"
                    :theme-color="agent.themeColor"
                    :size="36"
                  />
                  <h3
                    class="min-w-0 truncate text-15 font-medium"
                    :class="agent.themeColor ? 'text-primary' : 'text-fg'"
                  >
                    {{ agent.name }}
                  </h3>
                </div>
                <!-- 熟悉度徽标独立加载，失败静默不显示 -->
                <AgentFamiliarityBadge :agent-id="agent.id" />
              </div>
              <p class="line-clamp-2 min-h-10 text-13 text-fg-secondary">
                {{ agent.description || t('agents.noDescription') }}
              </p>
              <div v-if="agent.enabledTools.length" class="flex flex-wrap gap-1.5">
                <Badge v-for="tool in agent.enabledTools" :key="tool">
                  {{ toolLabel(tool) }}
                </Badge>
              </div>
              <div class="mt-auto flex justify-end gap-2 border-t border-line pt-3">
                <Button variant="ghost" size="sm" @click="deletingAgent = agent">
                  <Icon name="trash" :size="14" />
                  {{ t('common.delete') }}
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  @click="router.push({ name: 'agent-detail', params: { id: agent.id } })"
                >
                  <Icon name="pencil" :size="14" />
                  {{ t('common.edit') }}
                </Button>
              </div>
            </Card>
          </li>
        </ul>
      </section>
    </template>

    <Dialog
      :open="deletingAgent !== null"
      :title="t('agents.deleteConfirmTitle')"
      :description="
        deletingAgent ? t('agents.deleteConfirmBody', { name: deletingAgent.name }) : ''
      "
      @update:open="(v) => (v ? null : (deletingAgent = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deleting" @click="deletingAgent = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleting" @click="confirmDelete">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除保护：有会话在用（契约第三批预览，后端上线前用桩测覆盖） -->
    <Dialog
      :open="conflictAgent !== null"
      :title="t('agents.conflictTitle')"
      :description="
        conflictAgent
          ? t('agents.conflictBody', { name: conflictAgent.name, count: conflictCount })
          : ''
      "
      @update:open="(v) => (v ? null : (conflictAgent = null))"
    >
      <template #footer>
        <Button variant="ghost" data-testid="conflict-cancel" @click="conflictAgent = null">
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="forcing"
          data-testid="conflict-force"
          @click="confirmForceDelete"
        >
          {{ t('agents.conflictForce') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
