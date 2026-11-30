<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiCloneAgent,
  apiExportAgent,
  apiGetAgent,
  downloadAgentExport,
  type Agent,
} from '@/api/agents'
import { apiListProviders, type Provider } from '@/api/providers'
import { formatToolRef, loadToolNameMaps, type ToolNameMaps } from '@/components/tools/toolRefs'
import AgentForm from '@/components/agents/AgentForm.vue'
import AgentFamiliarityCard from '@/components/agents/AgentFamiliarityCard.vue'
import { onSyncAgentUpdated } from '@/stores/sync'

/**
 * 智能体详情与编辑：/agents/new 新建；/agents/:id 查看。
 * 内置智能体只读，提供「克隆」；克隆成功跳到新副本的编辑页。
 * 「导出」（C6）：内置与自定义都可以导出为 JSON 文件下载。
 */
const { t } = useI18n()
const route = useRoute()
const router = useRouter()

const agent = ref<Agent | null>(null)
const chatProviders = ref<Provider[]>([])
const loading = ref(true)
const error = ref<string | null>(null)
const cloning = ref(false)
const exporting = ref(false)

/** 工具与 MCP 服务器映射：把 enabled_tools 里的 custom:/mcp: 引用翻成名称 */
const toolMaps = ref<ToolNameMaps | null>(null)
/** 映射加载失败时退化成原样显示，不把引用误标成失效 */
const toolMapsFailed = ref(false)

const agentId = computed(() => (route.name === 'agent-new' ? null : (route.params.id as string)))

async function load() {
  loading.value = true
  error.value = null
  try {
    const providers = await apiListProviders({ page: 1, pageSize: 100 })
    // 只列启用中的渠道：停用的渠道不参与解析，选了也调不通
    chatProviders.value = providers.list.filter(
      (p) => p.status === 'enabled' && p.capabilities.includes('chat'),
    )
    agent.value = agentId.value ? await apiGetAgent(agentId.value) : null
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  // 只读卡片只对内置智能体渲染：只有内置时才需要拉映射；新建页与可编辑智能体
  // 的表单会自己拉一遍，这里再拉就是重复请求
  void load().then(() => {
    if (!agent.value?.isBuiltin) return
    // 非阻塞：映射只影响只读视图的徽标文案，加载失败不影响页面本身
    loadToolNameMaps()
      .then((maps) => (toolMaps.value = maps))
      .catch(() => (toolMapsFailed.value = true))
  })
})

async function clone() {
  if (!agent.value) return
  cloning.value = true
  try {
    const cloned = await apiCloneAgent(agent.value.id)
    toast.success(t('agents.cloneSuccess', { name: cloned.name }))
    router.replace({ name: 'agent-detail', params: { id: cloned.id } })
  } catch (e) {
    // 缺对话渠道是克隆失败最常见的原因（后端业务码 11403），给出引导
    const message = e instanceof ApiError ? e.message : t('common.error')
    if (/渠道/.test(message)) {
      router.push({ name: 'agent-new', query: { needProvider: '1' } })
    } else {
      error.value = message
    }
  } finally {
    cloning.value = false
  }
}

/** 导出为 JSON 文件；文件名沿用响应头 Content-Disposition，解析不了用 agent-<名称>.json（下载前统一清洗） */
async function exportAgent() {
  if (!agent.value || exporting.value) return
  exporting.value = true
  try {
    const file = await apiExportAgent(agent.value.id)
    const filename = file.filename ?? `agent-${agent.value.name}.json`
    downloadAgentExport(file.document, filename)
    toast.success(t('agents.exportSuccess', { name: filename }))
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('agents.exportFailed'))
  } finally {
    exporting.value = false
  }
}

function onSaved(saved: Agent) {
  toast.success(t('agents.saveSuccess'))
  if (route.name === 'agent-new') {
    router.replace({ name: 'agent-detail', params: { id: saved.id } })
  }
}

// ---- 智能体形象实时刷新（agent.updated） ----
// AI 生成头像的后台任务完成（表单里走 202 受理后）或其它设备换了头像时广播：
// 只刷新头像与主题色相关字段，不整体替换 agent 引用——表单的整份回显 watch
// 会把用户未保存的其它修改冲掉。头像落点在表单内，经 refreshAvatar 就地更新
const formRef = ref<InstanceType<typeof AgentForm> | null>(null)

const unsubscribeAgentUpdated = onSyncAgentUpdated(async (agentId) => {
  if (!agent.value || agent.value.id !== agentId) return
  let fresh: Agent
  try {
    fresh = await apiGetAgent(agentId)
  } catch {
    return // 静默：下次进入页面自然拿到新形象
  }
  if (!agent.value || agent.value.id !== agentId) return
  agent.value.avatarFileId = fresh.avatarFileId
  agent.value.avatarUrl = fresh.avatarUrl
  agent.value.themeColor = fresh.themeColor
  formRef.value?.refreshAvatar(fresh)
})

onBeforeUnmount(() => {
  unsubscribeAgentUpdated()
})

function goProviders() {
  router.push({ name: 'settings-providers' })
}

// 详情页只读展示的工具徽标：内置显示本地化名称，custom:/mcp: 显示
// 工具名 / 服务器名，已删除的对应资源显示「已失效」
function toolLabel(tool: string) {
  return formatToolRef(tool, toolMaps.value, toolMapsFailed.value, t)
}
</script>

<template>
  <div class="mx-auto w-full max-w-3xl space-y-6 px-4 py-6 md:px-6">
    <div class="flex items-center justify-between gap-3">
      <div class="flex min-w-0 items-center gap-2">
        <Button
          variant="ghost"
          size="sm"
          :aria-label="t('agents.backToList')"
          @click="router.push({ name: 'agents' })"
        >
          <Icon name="chevronLeft" :size="16" />
        </Button>
        <h1 class="truncate text-20 font-semibold text-fg">
          {{ agent ? agent.name : t('agents.createTitle') }}
        </h1>
        <Badge v-if="agent?.isBuiltin" variant="primary">{{ t('agents.builtinBadge') }}</Badge>
      </div>
      <div class="flex items-center gap-2">
        <!-- 默认尺寸（h-10 = 40px）：导出是主要操作，触控目标不低于 40px -->
        <Button
          v-if="agent && !agent.isBuiltin"
          variant="secondary"
          :loading="exporting"
          data-testid="agent-export"
          @click="exportAgent"
        >
          <Icon name="arrowDown" :size="14" />
          {{ t('agents.export') }}
        </Button>
        <Button v-if="agent?.isBuiltin" :loading="cloning" @click="clone">
          <Icon name="copy" :size="14" />
          {{ t('agents.clone') }}
        </Button>
        <Button
          v-if="agent?.isBuiltin"
          variant="secondary"
          :loading="exporting"
          data-testid="agent-export-builtin"
          @click="exportAgent"
        >
          <Icon name="arrowDown" :size="14" />
          {{ t('agents.export') }}
        </Button>
      </div>
    </div>

    <Alert v-if="error" variant="danger" :title="error" />

    <!-- 熟悉度卡片：只对已保存的智能体展示（新建还没有 ID），放在表单 / 只读卡片上方 -->
    <AgentFamiliarityCard
      v-if="agent"
      :agent-id="agent.id"
      :memory-enabled="agent.memoryEnabled"
      :memory-scope="agent.memoryScope"
    />

    <Card v-if="agent?.isBuiltin" class="p-5">
      <p class="text-13 text-fg-secondary">{{ t('agents.builtinReadonly') }}</p>
    </Card>

    <div v-if="loading" class="space-y-3">
      <Skeleton v-for="i in 3" :key="i" class="h-16 w-full" />
    </div>

    <Card v-else-if="agent && agent.isBuiltin" class="space-y-4 p-5">
      <dl class="space-y-3 text-14">
        <div>
          <dt class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldDescription') }}</dt>
          <dd class="mt-1 text-fg">{{ agent.description || t('agents.noDescription') }}</dd>
        </div>
        <div>
          <dt class="text-13 font-medium text-fg-secondary">
            {{ t('agents.fieldSystemPrompt') }}
          </dt>
          <dd class="mt-1 whitespace-pre-wrap text-fg">{{ agent.systemPrompt || '—' }}</dd>
        </div>
        <div>
          <dt class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldGreeting') }}</dt>
          <dd class="mt-1 whitespace-pre-wrap text-fg">{{ agent.greeting || '—' }}</dd>
        </div>
        <div>
          <dt class="text-13 font-medium text-fg-secondary">
            {{ t('agents.fieldSuggestedQuestions') }}
          </dt>
          <dd class="mt-1 text-fg">
            {{ agent.suggestedQuestions.length ? agent.suggestedQuestions.join('；') : '—' }}
          </dd>
        </div>
        <div>
          <dt class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldTools') }}</dt>
          <dd class="mt-1 flex flex-wrap gap-1.5">
            <Badge v-for="tool in agent.enabledTools" :key="tool">{{ toolLabel(tool) }}</Badge>
            <span v-if="agent.enabledTools.length === 0">—</span>
          </dd>
        </div>
        <!-- 能力三项（C5）只读展示 -->
        <div>
          <dt class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldKnowledgeBases') }}</dt>
          <dd class="mt-1 text-fg">
            {{ agent.knowledgeBaseIds.length
              ? t('agents.kbMountedCount', { count: agent.knowledgeBaseIds.length })
              : '—' }}
          </dd>
        </div>
        <div>
          <dt class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldMemoryEnabled') }}</dt>
          <dd class="mt-1 text-fg">
            {{ agent.memoryEnabled ? t('common.on') : t('common.off') }}
          </dd>
        </div>
        <div>
          <dt class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldAllowSubagent') }}</dt>
          <dd class="mt-1 text-fg">
            {{ agent.allowSubagent ? t('common.on') : t('common.off') }}
          </dd>
        </div>
      </dl>
    </Card>

    <!-- 内置智能体只读，不渲染表单 -->
    <template v-else-if="!loading && !(agent && agent.isBuiltin)">
      <Alert
        v-if="route.query.needProvider === '1' && chatProviders.length === 0"
        variant="warning"
        :title="t('agents.noProviderTitle')"
      >
        {{ t('agents.cloneNoProviderBody') }}
        <button type="button" class="font-medium text-link hover:underline" @click="goProviders">
          {{ t('agents.noProviderAction') }}
        </button>
      </Alert>
      <AgentForm
        ref="formRef"
        :key="agentId ?? 'new'"
        :agent="agent"
        :chat-providers="chatProviders"
        @saved="onSaved"
        @need-provider="goProviders"
      />
    </template>
  </div>
</template>
