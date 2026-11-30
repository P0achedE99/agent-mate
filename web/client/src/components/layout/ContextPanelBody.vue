<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Icon } from '@/components/icons/Icon'
import AgentAvatar from '@/components/agents/AgentAvatar.vue'
import CitationList from '@/components/chat/CitationList.vue'
import { Button, Switch } from '@/components/ui'
import { useChatContextStore } from '@/stores/chat-context'
import { onSyncAgentUpdated } from '@/stores/sync'
import { apiGetAgent, type Agent } from '@/api/agents'
import { apiUpdateConversation } from '@/api/conversations'
import { ApiError } from '@/api/client'

/**
 * 右侧上下文面板内容（W1）：当前智能体信息、本会话引用来源汇总、
 * 会话信息（创建时间、消息数）。「笔记」在 M1 不做，留禁用占位。
 */
const { t } = useI18n()
const chatContext = useChatContextStore()

const agentDetail = ref<Agent | null>(null)
const agentLoading = ref(false)

/** 提示词变量（C2）：本地草稿，保存时整体替换 */
const variableDraft = reactive<Record<string, string>>({})
const variablesSaving = ref(false)
/** 会话级记忆开关（E 节）：开关亮 = 本会话使用记忆；关闭则不抽取也不注入 */
const memoryToggleBusy = ref(false)

function loadVariableDraft() {
  for (const key of Object.keys(variableDraft)) delete variableDraft[key]
  const declared = agentDetail.value?.variables ?? []
  const current = chatContext.conversation?.variables ?? {}
  for (const name of declared) variableDraft[name] = current[name] ?? ''
}

async function toggleMemory(on: boolean) {
  const conversation = chatContext.conversation
  if (!conversation || memoryToggleBusy.value) return
  memoryToggleBusy.value = true
  try {
    const updated = await apiUpdateConversation(conversation.id, { memoryEnabled: on })
    chatContext.setConversation(updated)
    toast.success(t(on ? 'context.memoryOnToast' : 'context.memoryOffToast'))
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  } finally {
    memoryToggleBusy.value = false
  }
}

async function saveVariables() {
  const conversation = chatContext.conversation
  if (!conversation || variablesSaving.value) return
  variablesSaving.value = true
  try {
    // 整体替换：键是（当前）智能体声明的变量名，留空按空值处理
    const variables: Record<string, string> = {}
    for (const name of agentDetail.value?.variables ?? []) {
      variables[name] = variableDraft[name]?.trim() ?? ''
    }
    const updated = await apiUpdateConversation(conversation.id, { variables })
    chatContext.setConversation(updated)
    loadVariableDraft()
    toast.success(t('context.variablesSaved'))
  } catch (error) {
    toast.error(error instanceof ApiError ? error.message : t('common.error'))
  } finally {
    variablesSaving.value = false
  }
}

watch(
  () => chatContext.conversation?.agentId,
  async (agentId) => {
    agentDetail.value = null
    if (!agentId) return
    agentLoading.value = true
    try {
      agentDetail.value = await apiGetAgent(agentId)
    } catch {
      agentDetail.value = null
    } finally {
      agentLoading.value = false
    }
  },
  { immediate: true },
)

// 智能体形象实时刷新（agent.updated）：是面板正在展示的智能体时重新拉取，
// 头像与主题色即更新。失败静默：下次切会话自然拿到新数据
const unsubscribeAgentUpdated = onSyncAgentUpdated(async (agentId) => {
  if (agentDetail.value?.id !== agentId && chatContext.conversation?.agentId !== agentId) return
  try {
    const fresh = await apiGetAgent(agentId)
    if (agentDetail.value?.id === agentId || chatContext.conversation?.agentId === agentId) {
      agentDetail.value = fresh
    }
  } catch {
    /* 静默：单个小刷新失败不值得打扰用户 */
  }
})

onBeforeUnmount(() => {
  unsubscribeAgentUpdated()
})

// 智能体详情或会话变化后重建变量草稿
watch([agentDetail, () => chatContext.conversation?.id], loadVariableDraft, { immediate: true })

const createdLabel = computed(() => {
  const createdAt = chatContext.conversation?.createdAt
  if (!createdAt) return ''
  return new Date(createdAt).toLocaleString()
})

/** 滚动摘要（M1）：字段缺失按「无摘要」处理，无摘要不占行 */
const summaryNote = computed(() => {
  const state = chatContext.conversation?.rollingSummaryState
  if (!state?.hasSummary || !(state.summarizedMessageCount > 0)) return null
  return t('context.summaryNote', { count: state.summarizedMessageCount })
})

const generating = computed(() => chatContext.generating)

defineEmits<{ close: [] }>()
</script>

<template>
  <div class="flex h-14 shrink-0 items-center justify-between border-b border-line px-4">
    <h2 class="text-13 font-medium text-fg-secondary">{{ t('context.title') }}</h2>
    <button
      type="button"
      class="inline-flex size-8 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
      :aria-label="t('topbar.contextPanel')"
      data-testid="close-context-panel"
      @click="$emit('close')"
    >
      <Icon name="x" :size="16" />
    </button>
  </div>

  <div v-if="!chatContext.conversation" class="flex-1 overflow-y-auto p-4">
    <p class="text-13 leading-5 text-fg-placeholder">{{ t('context.empty') }}</p>
  </div>

  <div v-else class="min-h-0 flex-1 overflow-y-auto p-4">
    <!-- 当前智能体 -->
    <section class="rounded-card border border-line bg-panel p-3" data-testid="panel-agent">
      <div class="flex items-center gap-2">
        <AgentAvatar
          :name="chatContext.conversation.agent.name"
          :avatar-url="chatContext.conversation.agent.avatarUrl"
          :theme-color="agentDetail?.themeColor ?? null"
          :size="36"
        />
        <span class="min-w-0">
          <span class="block truncate text-14 font-medium text-fg">
            {{ chatContext.conversation.agent.name }}
          </span>
          <span class="text-12 text-fg-placeholder">{{ t('context.currentAgent') }}</span>
        </span>
      </div>
      <p v-if="agentLoading" class="mt-2 text-12 text-fg-placeholder">{{ t('common.loading') }}</p>
      <p v-else-if="agentDetail?.description" class="mt-2 text-13 leading-5 text-fg-secondary">
        {{ agentDetail.description }}
      </p>
      <p v-if="generating" class="mt-2 text-12 text-fg-placeholder">
        {{ t('chat.generatingBadge') }}
      </p>
    </section>

    <!-- 引用来源汇总 -->
    <section v-if="chatContext.citations.length > 0" class="mt-4">
      <CitationList :citations="chatContext.citations" />
    </section>

    <!-- 提示词变量（C2）：查看与修改，整体替换，下一轮回答开始生效 -->
    <section
      v-if="(agentDetail?.variables.length ?? 0) > 0"
      class="mt-4 rounded-card border border-line bg-panel p-3"
      data-testid="panel-variables"
    >
      <p class="mb-2 text-12 font-medium text-fg-secondary">{{ t('context.variablesTitle') }}</p>
      <div class="space-y-2.5">
        <div v-for="name in agentDetail?.variables ?? []" :key="name" class="space-y-1">
          <label class="text-12 text-fg-secondary" :for="`panel-variable-${name}`">{{
            name
          }}</label>
          <input
            :id="`panel-variable-${name}`"
            v-model="variableDraft[name]"
            class="h-8 w-full rounded-control border border-line bg-panel px-2 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
            :maxlength="500"
            :disabled="generating"
            :placeholder="t('context.variablePlaceholder')"
            :data-testid="`panel-variable-${name}`"
          />
        </div>
      </div>
      <div class="mt-3 flex items-center justify-between gap-2">
        <p class="min-w-0 text-11 leading-4 text-fg-placeholder">
          {{ t('context.variablesNextTurn') }}
        </p>
        <Button
          size="sm"
          variant="secondary"
          :loading="variablesSaving"
          :disabled="generating"
          data-testid="panel-variables-save"
          @click="saveVariables"
        >
          {{ t('common.save') }}
        </Button>
      </div>
    </section>

    <!-- 会话级记忆开关（E 节）：两处入口状态同步（另一处在会话列表菜单） -->
    <section
      v-if="chatContext.conversation"
      class="mt-4 rounded-card border border-line bg-panel p-3"
      data-testid="panel-memory-toggle"
    >
      <div class="flex items-center justify-between gap-4">
        <div class="min-w-0">
          <p class="text-14 font-medium text-fg">{{ t('context.memoryToggleTitle') }}</p>
          <p class="mt-1 text-12 leading-4 text-fg-secondary">
            {{ t('context.memoryToggleHint') }}
          </p>
        </div>
        <Switch
          :model-value="chatContext.conversation.memoryEnabled"
          :aria-label="t('context.memoryToggleTitle')"
          :disabled="memoryToggleBusy"
          data-testid="panel-memory-switch"
          @update:checked="(on: boolean) => toggleMemory(on)"
        />
      </div>
    </section>

    <!-- 会话信息 -->
    <section
      class="mt-4 space-y-1.5 rounded-card border border-line bg-panel p-3 text-13"
      data-testid="panel-meta"
    >
      <p class="mb-1 text-12 font-medium text-fg-placeholder">
        {{ t('context.conversationInfo') }}
      </p>
      <div class="flex justify-between gap-2">
        <span class="text-fg-secondary">{{ t('context.createdAt') }}</span>
        <span class="min-w-0 truncate text-right text-fg">{{ createdLabel }}</span>
      </div>
      <div class="flex justify-between gap-2">
        <span class="text-fg-secondary">{{ t('context.messageCount') }}</span>
        <span class="text-fg" data-testid="panel-message-count">{{
          chatContext.messageCount
        }}</span>
      </div>
      <!-- 滚动摘要状态（M1）：已有摘要时说明早期历史被压缩，无摘要不占行 -->
      <p
        v-if="summaryNote"
        class="text-12 leading-4 text-fg-secondary"
        data-testid="panel-summary-note"
      >
        {{ summaryNote }}
      </p>
    </section>

    <!-- 笔记：M1 不做，禁用占位 -->
    <section class="mt-4 rounded-card border border-dashed border-line p-3 opacity-60">
      <div class="flex items-center gap-2 text-13 text-fg-placeholder">
        <Icon name="bookmark" :size="14" />
        {{ t('context.notes') }}
      </div>
      <p class="mt-1 text-12 text-fg-placeholder">{{ t('context.notesHint') }}</p>
    </section>
  </div>
</template>
