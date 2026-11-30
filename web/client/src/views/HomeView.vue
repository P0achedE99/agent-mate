<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import AgentAvatar from '@/components/agents/AgentAvatar.vue'
import AppLogo from '@/components/brand/AppLogo.vue'
import { Button, Dialog, Input, Spinner } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiGetAgent, apiListAgents, type Agent } from '@/api/agents'
import { apiGetMainConversation } from '@/api/conversations'
import { ApiError } from '@/api/client'
import { useConversationsStore } from '@/stores/conversations'
import { onSyncAgentUpdated } from '@/stores/sync'
import { agentAccentVars } from '@/lib/agents/theme'

/**
 * 新对话（B5/B3）：选择一个智能体开始会话；历史会话由左侧栏承接。
 * 主对话（T1）是醒目的固定入口：取或建后直接进入。
 */
const router = useRouter()
const { t } = useI18n()
const conversationsStore = useConversationsStore()

const agents = ref<Agent[]>([])
const loading = ref(true)
const creatingId = ref<string | null>(null)
const loadFailed = ref(false)

// ---- 主对话入口（T1） ----

const openingMain = ref(false)

async function openMainConversation() {
  if (openingMain.value) return
  openingMain.value = true
  try {
    const conversation = await apiGetMainConversation()
    void router.push(`/c/${conversation.id}`)
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  } finally {
    openingMain.value = false
  }
}

/** 带变量的智能体：先填变量再开始（留空允许提交，按空值处理） */
const variableForm = ref<{ agent: Agent; values: Record<string, string> } | null>(null)
const variableSubmitting = ref(false)

const builtinAgents = computed(() => agents.value.filter((agent) => agent.isBuiltin))
const myAgents = computed(() => agents.value.filter((agent) => !agent.isBuiltin))

onMounted(async () => {
  try {
    const result = await apiListAgents({ page: 1, pageSize: 100 })
    agents.value = result.list
  } catch {
    loadFailed.value = true
  } finally {
    loading.value = false
  }
})

// ---- 智能体形象实时刷新（agent.updated） ----
// AI 生成头像的后台任务完成时收到的广播：只重新拉取这一个智能体并原位替换，
// 其余卡片不动。失败静默：下次进入页面自然拿到新数据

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

async function startWith(agent: Agent) {
  if (creatingId.value) return
  // 智能体声明了提示词变量：先填写（留空允许，按空值处理）
  if (agent.variables.length > 0) {
    variableForm.value = { agent, values: {} }
    return
  }
  await doCreate(agent)
}

async function submitVariableForm() {
  const form = variableForm.value
  if (!form || variableSubmitting.value) return
  variableSubmitting.value = true
  try {
    // 只提交智能体声明的变量名（后端会忽略未声明的，这里提前过滤）
    const variables: Record<string, string> = {}
    for (const name of form.agent.variables) {
      variables[name] = form.values[name]?.trim() ?? ''
    }
    const conversation = await conversationsStore.createConversation(form.agent.id, { variables })
    variableForm.value = null
    void router.push(`/c/${conversation.id}`)
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  } finally {
    variableSubmitting.value = false
  }
}

async function doCreate(agent: Agent) {
  creatingId.value = agent.id
  try {
    const conversation = await conversationsStore.createConversation(agent.id)
    void router.push(`/c/${conversation.id}`)
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  } finally {
    creatingId.value = null
  }
}
</script>

<template>
  <div
    class="mx-auto flex min-h-full max-w-3xl flex-col items-center justify-center gap-8 px-6 py-12 text-center"
  >
    <AppLogo :size="56" />

    <div class="space-y-2">
      <h1 class="text-32 font-semibold text-fg">{{ t('home.greeting') }}</h1>
      <p class="text-15 text-fg-secondary">{{ t('home.subtitle') }}</p>
    </div>

    <!-- 主对话卡片入口（T1）：长期存在的默认会话，取或建后直接进入 -->
    <button
      type="button"
      class="flex w-full items-center gap-3 rounded-card border border-primary/40 bg-primary-soft p-4 text-left outline-none transition-colors duration-150 hover:border-primary/60 hover:bg-primary/15 focus-visible:ring-2 focus-visible:ring-primary/40 disabled:opacity-60"
      data-testid="home-main-conversation"
      :disabled="openingMain"
      @click="openMainConversation"
    >
      <Icon name="sparkles" :size="20" class="shrink-0 text-primary" />
      <span class="min-w-0 flex-1">
        <span class="block truncate text-14 font-medium text-fg">{{
          t('home.mainConversationTitle')
        }}</span>
        <span class="block truncate text-12 text-fg-secondary">{{
          t('home.mainConversationDesc')
        }}</span>
      </span>
      <Spinner v-if="openingMain" :size="14" />
    </button>

    <div v-if="loading" class="flex items-center gap-2 text-13 text-fg-secondary">
      <Spinner :size="14" />
      {{ t('common.loading') }}
    </div>
    <p v-else-if="loadFailed" class="text-13 text-fg-secondary">{{ t('common.error') }}</p>
    <p v-else-if="agents.length === 0" class="text-13 leading-5 text-fg-secondary">
      {{ t('home.noAgents') }}
    </p>

    <div v-else class="w-full space-y-5">
      <section v-if="builtinAgents.length > 0" class="text-left">
        <p class="mb-2 px-1 text-12 font-medium text-fg-placeholder">
          {{ t('agents.builtinSection') }}
        </p>
        <div class="grid grid-cols-1 gap-2 sm:grid-cols-2">
          <button
            v-for="agent in builtinAgents"
            :key="agent.id"
            type="button"
            class="flex items-center gap-3 rounded-card border border-line bg-panel p-3 text-left outline-none transition-colors duration-150 hover:border-primary/40 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40 disabled:opacity-60"
            :style="agentAccentVars(agent.themeColor)"
            :data-testid="`start-agent-${agent.id}`"
            :disabled="creatingId !== null"
            @click="startWith(agent)"
          >
            <AgentAvatar
              :name="agent.name"
              :avatar-url="agent.avatarUrl"
              :theme-color="agent.themeColor"
              :size="36"
            />
            <span class="min-w-0">
              <span
                class="block truncate text-14 font-medium"
                :class="agent.themeColor ? 'text-primary' : 'text-fg'"
                >{{ agent.name }}</span
              >
              <span class="block truncate text-12 text-fg-secondary">
                {{ agent.description || t('agents.noDescription') }}
              </span>
            </span>
          </button>
        </div>
      </section>

      <section v-if="myAgents.length > 0" class="text-left">
        <p class="mb-2 px-1 text-12 font-medium text-fg-placeholder">{{ t('agents.mySection') }}</p>
        <div class="grid grid-cols-1 gap-2 sm:grid-cols-2">
          <button
            v-for="agent in myAgents"
            :key="agent.id"
            type="button"
            class="flex items-center gap-3 rounded-card border border-line bg-panel p-3 text-left outline-none transition-colors duration-150 hover:border-primary/40 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40 disabled:opacity-60"
            :style="agentAccentVars(agent.themeColor)"
            :data-testid="`start-agent-${agent.id}`"
            :disabled="creatingId !== null"
            @click="startWith(agent)"
          >
            <AgentAvatar
              :name="agent.name"
              :avatar-url="agent.avatarUrl"
              :theme-color="agent.themeColor"
              :size="36"
            />
            <span class="min-w-0">
              <span
                class="block truncate text-14 font-medium"
                :class="agent.themeColor ? 'text-primary' : 'text-fg'"
                >{{ agent.name }}</span
              >
              <span class="block truncate text-12 text-fg-secondary">
                {{ agent.description || t('agents.noDescription') }}
              </span>
            </span>
          </button>
        </div>
      </section>
    </div>

    <!-- 提示词变量填写（C2）：留空允许提交，按空值处理 -->
    <Dialog
      :open="variableForm !== null"
      :title="variableForm ? t('home.variablesTitle', { name: variableForm.agent.name }) : ''"
      :description="variableForm ? t('home.variablesHint') : ''"
      @update:open="(open) => (open ? null : (variableForm = null))"
    >
      <div class="space-y-4">
        <div
          v-for="variable in variableForm?.agent.variables ?? []"
          :key="variable"
          class="space-y-1.5"
        >
          <label class="text-13 font-medium text-fg-secondary" :for="`variable-${variable}`">
            {{ variable }}
          </label>
          <Input
            :id="`variable-${variable}`"
            :model-value="variableForm?.values[variable] ?? ''"
            :maxlength="500"
            :placeholder="t('home.variablePlaceholder', { name: variable })"
            :aria-label="variable"
            :data-testid="`variable-input-${variable}`"
            @update:model-value="(value) => variableForm && (variableForm.values[variable] = value)"
          />
        </div>
        <p class="text-12 text-fg-placeholder">{{ t('home.variablesEmptyNote') }}</p>
      </div>
      <template #footer>
        <Button variant="ghost" @click="variableForm = null">{{ t('common.cancel') }}</Button>
        <Button
          :loading="variableSubmitting"
          data-testid="variable-submit"
          @click="submitVariableForm"
        >
          {{ t('home.variablesStart') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
