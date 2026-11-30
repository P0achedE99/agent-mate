<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Button, Dialog } from '@/components/ui'
import { ApiError } from '@/api/client'
import { apiDeleteKnowledgeBase } from '@/api/knowledge'

/**
 * 删除知识库确认框。直接删除若被智能体挂载会返回 409（data.agent_count
 * 是挂载它的智能体数），此时展示数量并提供「同时取消挂载并删除」（cascade=true）。
 * 列表页与详情页共用。
 */
const props = defineProps<{
  open: boolean
  kbId: string
  name: string
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  /** 删除成功（含级联）后触发 */
  deleted: [void]
}>()

const { t } = useI18n()

/** blocked：被智能体挂载，等待用户决定是否级联 */
const agentCount = ref<number | null>(null)
const deleting = ref(false)
const error = ref<string | null>(null)

watch(
  () => props.open,
  (open) => {
    if (open) {
      agentCount.value = null
      error.value = null
    }
  },
)

async function doDelete(cascade: boolean) {
  if (deleting.value) return
  deleting.value = true
  error.value = null
  try {
    await apiDeleteKnowledgeBase(props.kbId, cascade)
    toast.success(t('knowledge.deletedToast'))
    agentCount.value = null
    emit('update:open', false)
    emit('deleted')
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      // 契约：data.agent_count 给出挂载该库的智能体数；不依赖业务码数字
      const data = e.data as { agent_count?: number } | undefined
      agentCount.value = typeof data?.agent_count === 'number' ? data.agent_count : 0
    } else {
      error.value = e instanceof ApiError ? e.message : t('common.error')
    }
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <Dialog
    :open="open"
    :title="t('knowledge.deleteTitle')"
    :description="
      agentCount === null ? t('knowledge.deleteBody', { name }) : t('knowledge.deleteBlockedBody')
    "
    @update:open="(v) => emit('update:open', v)"
  >
    <div v-if="agentCount !== null" class="space-y-3" data-testid="kb-delete-blocked">
      <Alert variant="warning" :title="t('knowledge.deleteBlocked', { count: agentCount })" />
      <p class="text-13 text-fg-secondary">{{ t('knowledge.deleteBlockedHint') }}</p>
    </div>
    <!-- 错误提示独立判断：级联删除再失败时不能被 409 的提示分支挡住 -->
    <Alert v-if="error" variant="danger" :title="error" data-testid="kb-delete-error" />

    <template #footer>
      <Button variant="ghost" :disabled="deleting" @click="emit('update:open', false)">
        {{ t('common.cancel') }}
      </Button>
      <Button
        v-if="agentCount !== null"
        variant="danger"
        :loading="deleting"
        data-testid="kb-delete-cascade"
        @click="doDelete(true)"
      >
        {{ t('knowledge.deleteCascade') }}
      </Button>
      <Button
        v-else
        variant="danger"
        :loading="deleting"
        data-testid="kb-delete-confirm"
        @click="doDelete(false)"
      >
        {{ t('common.delete') }}
      </Button>
    </template>
  </Dialog>
</template>
