<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon, type IconName } from '@/components/icons/Icon'
import type { ToolCallRecord } from '@/api/conversations'
import { chatToolNameKey } from '@/lib/builtin-tools'
import { cn } from '@/lib/utils'

/**
 * 工具过程条（F1/F2/F3）：每个工具调用一行，进行中 / 成功 / 失败三种状态，
 * 可展开看入参与结果摘要。相邻的联网调用（web_search / fetch_url）合并成
 * 一个分组行「联网搜索 · N 步」默认收起，点击才展开成逐条过程行——一次
 * 回答连续搜五六次时不再堆一屏。夹着其它工具即断开；组里只有一个调用时
 * 照普通行显示，不套分组头。
 */
const props = defineProps<{ calls: ToolCallRecord[] }>()

const { t } = useI18n()

/** 单行（入参 / 结果摘要）的展开状态，键是 callId */
const expanded = ref<Record<string, boolean>>({})

/** 联网分组的展开状态，键是「组内第一个调用的 callId」：流式期间新成员
 * 并入同一组时组首不变，展开状态不丢；组件卸载后随组件销毁不保留 */
const groupExpanded = ref<Record<string, boolean>>({})

function toggle(callId: string) {
  expanded.value = { ...expanded.value, [callId]: !expanded.value[callId] }
}

function toggleGroup(key: string) {
  groupExpanded.value = { ...groupExpanded.value, [key]: !groupExpanded.value[key] }
}

/** 「联网」这一族的工具（knowledge_search 属知识库一族，不并入） */
const WEB_FAMILY_TOOLS: readonly string[] = ['web_search', 'fetch_url']
const isWebFamily = (toolName: string): boolean => WEB_FAMILY_TOOLS.includes(toolName)

interface TrailGroup {
  /** 组键 = 组内第一个调用的 callId */
  key: string
  calls: ToolCallRecord[]
  /** 纯联网组才可能套分组头 */
  web: boolean
}

/** 相邻同类合并：联网调用只有紧跟在联网组后面才并入，夹了其它工具就断开 */
const groups = computed<TrailGroup[]>(() => {
  const out: TrailGroup[] = []
  for (const call of props.calls) {
    const last = out[out.length - 1]
    if (last && last.web && isWebFamily(call.toolName)) {
      last.calls.push(call)
    } else {
      out.push({ key: call.callId, calls: [call], web: isWebFamily(call.toolName) })
    }
  }
  return out
})

type ToolStatus = 'pending' | 'success' | 'failure'

function statusOf(call: ToolCallRecord): ToolStatus {
  if (call.success === true) return 'success'
  if (call.success === false) return 'failure'
  return 'pending'
}

/** 分组行状态：组内有进行中的显示进行中；全部失败显示失败；否则显示成功 */
function groupStatus(group: TrailGroup): ToolStatus {
  if (group.calls.some((call) => statusOf(call) === 'pending')) return 'pending'
  if (group.calls.every((call) => statusOf(call) === 'failure')) return 'failure'
  return 'success'
}

/** 已知工具（内置与运行时内置）显示本地化名称，其余显示原始名；
 * 与确认卡共用 chatToolNameKey 这一个解析，别处再添工具名只改一处 */
function displayName(call: ToolCallRecord): string {
  const key = chatToolNameKey(call.toolName)
  return key ? t(`agents.tool.${key}`) : call.toolName
}

const argsText = (call: ToolCallRecord) => JSON.stringify(call.arguments ?? {}, null, 2)

const statusIcon = computed<Record<ToolStatus, IconName>>(() => ({
  pending: 'info',
  success: 'checkCircle',
  failure: 'alertCircle',
}))

const statusColorClass = (status: ToolStatus): string =>
  status === 'pending'
    ? 'animate-pulse text-primary'
    : status === 'success'
      ? 'text-success'
      : 'text-danger'
</script>

<template>
  <div class="flex flex-col gap-1" data-testid="tool-trail">
    <template v-for="group in groups" :key="group.key">
      <!-- 联网分组头：组内多于一个调用才套；整行是按钮，展开后露逐条过程行 -->
      <div
        v-if="group.web && group.calls.length > 1"
        class="overflow-hidden rounded-card border border-line bg-panel-secondary"
      >
        <button
          type="button"
          class="flex w-full items-center gap-2 px-3 py-2 text-13 text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-primary/40"
          data-testid="tool-trail-group"
          :aria-expanded="!!groupExpanded[group.key]"
          @click="toggleGroup(group.key)"
        >
          <Icon
            :name="statusIcon[groupStatus(group)]"
            :size="14"
            :class="statusColorClass(groupStatus(group))"
          />
          <span class="font-medium text-fg">
            {{ t('chat.toolSearchGroup', { count: group.calls.length }) }}
          </span>
          <span v-if="groupStatus(group) === 'pending'" class="text-12">
            {{ t('chat.toolPending') }}
          </span>
          <Icon
            name="chevronDown"
            :size="14"
            :class="
              cn(
                'ml-auto transition-transform duration-200',
                groupExpanded[group.key] ? '' : '-rotate-90',
              )
            "
          />
        </button>
      </div>

      <!-- 组员行：未分组的普通调用直接显示；联网组只在展开后显示 -->
      <div
        v-if="!(group.web && group.calls.length > 1) || groupExpanded[group.key]"
        class="flex flex-col gap-1"
        data-testid="tool-trail-group-content"
      >
        <div
          v-for="call in group.calls"
          :key="call.callId"
          class="overflow-hidden rounded-card border border-line bg-panel-secondary"
        >
          <button
            type="button"
            class="flex w-full items-center gap-2 px-3 py-2 text-13 text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-primary/40"
            :aria-expanded="!!expanded[call.callId]"
            @click="toggle(call.callId)"
          >
            <Icon
              :name="statusIcon[statusOf(call)]"
              :size="14"
              :class="statusColorClass(statusOf(call))"
            />
            <span class="font-medium text-fg">{{ displayName(call) }}</span>
            <span v-if="statusOf(call) === 'pending'" class="text-12">
              {{ t('chat.toolPending') }}
            </span>
            <Icon
              name="chevronDown"
              :size="14"
              :class="
                cn(
                  'ml-auto transition-transform duration-200',
                  expanded[call.callId] ? '' : '-rotate-90',
                )
              "
            />
          </button>
          <div v-if="expanded[call.callId]" class="border-t border-line px-3 py-2 text-13">
            <p class="mb-1 text-12 text-fg-placeholder">{{ t('chat.toolArguments') }}</p>
            <pre class="overflow-x-auto whitespace-pre-wrap break-all text-12 text-fg-secondary">{{
              argsText(call)
            }}</pre>
            <template v-if="call.resultSummary">
              <p class="mb-1 mt-2 text-12 text-fg-placeholder">{{ t('chat.toolResult') }}</p>
              <p class="whitespace-pre-wrap text-12 text-fg-secondary">{{ call.resultSummary }}</p>
            </template>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>
