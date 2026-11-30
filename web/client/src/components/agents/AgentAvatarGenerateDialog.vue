<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Dialog, Textarea } from '@/components/ui'
import { ApiError } from '@/api/client'
import { apiGenerateAgentAvatar, type Agent } from '@/api/agents'

/**
 * 「用 AI 生成头像」对话框（智能体形象）：输入画面描述（1–500 字）后调用
 * 生成接口。接口同步等待最长约 50 秒，请求期间提交按钮带加载态与预期提示；
 * 结局只有两种——
 * - ready（200）：头像已换上（含主题色），emit ready 关闭；
 * - pending（202）：后台还在生成 / 落库，emit pending 关闭，结果由
 *   `agent.updated` 事件驱动编辑页刷新；
 * - 失败（422 / 429 / 502 / 404 等）：错误就地展示服务端文案，可改描述重试。
 */
const props = defineProps<{
  open: boolean
  /** 目标智能体 ID；只在已保存的自建智能体上打开 */
  agentId: string | null
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  /** 200：头像已生成并换上，带更新后的智能体（含新 avatar_url 与 theme_color） */
  ready: [Agent]
  /** 202：任务受理，结果稍后由 agent.updated 事件送达 */
  pending: []
}>()

const { t } = useI18n()

/** 契约：prompt 1–500 字，超限由输入框 maxlength 兜住 */
const PROMPT_MAX_LENGTH = 500

const prompt = ref('')
const busy = ref(false)
const error = ref<string | null>(null)

// 每次打开都是一次新的生成：清掉上一轮的描述与错误
watch(
  () => props.open,
  (open) => {
    if (open) {
      prompt.value = ''
      error.value = null
    }
  },
)

function close() {
  emit('update:open', false)
}

async function submit() {
  if (!props.agentId || busy.value) return
  const description = prompt.value.trim()
  if (!description) {
    error.value = t('agents.avatarGeneratePromptRequired')
    return
  }
  busy.value = true
  error.value = null
  try {
    const result = await apiGenerateAgentAvatar(props.agentId, description)
    if (result.kind === 'ready') {
      emit('ready', result.agent)
    } else {
      emit('pending')
    }
    prompt.value = ''
    close()
  } catch (e) {
    // 429 限速 / 502 上游失败 / 422 描述不合法等：就地展示可重试，不关对话框
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t('agents.avatarGenerateTitle')"
    :description="t('agents.avatarGenerateDesc')"
    data-testid="agent-avatar-generate-dialog"
    @update:open="(v) => (v ? null : close())"
  >
    <form class="space-y-3" novalidate @submit.prevent="submit">
      <Textarea
        v-model="prompt"
        :rows="4"
        :maxlength="PROMPT_MAX_LENGTH"
        :placeholder="t('agents.avatarGeneratePlaceholder')"
        :invalid="Boolean(error)"
        :disabled="busy"
        :aria-label="t('agents.avatarGeneratePromptLabel')"
        data-testid="agent-avatar-generate-prompt"
      />
      <Alert v-if="error" variant="danger" :title="error" data-testid="agent-avatar-generate-error" />
      <p v-if="busy" class="text-12 text-fg-secondary" data-testid="agent-avatar-generate-busy">
        {{ t('agents.avatarGenerateBusy') }}
      </p>
    </form>
    <template #footer>
      <Button variant="ghost" :disabled="busy" data-testid="agent-avatar-generate-cancel" @click="close">
        {{ t('common.cancel') }}
      </Button>
      <Button
        :loading="busy"
        :disabled="!prompt.trim()"
        data-testid="agent-avatar-generate-submit"
        @click="submit"
      >
        {{ t('agents.avatarGenerateSubmit') }}
      </Button>
    </template>
  </Dialog>
</template>
