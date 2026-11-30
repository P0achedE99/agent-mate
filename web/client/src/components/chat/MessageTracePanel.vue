<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { Button, Spinner } from '@/components/ui'
import { ApiError } from '@/api/client'
import {
  apiGetMessageTrace,
  type MessageTrace,
  type TraceToolCall,
} from '@/api/trace'
import { chatToolNameKey } from '@/lib/builtin-tools'
import { cn } from '@/lib/utils'

/**
 * 运行轨迹面板（调试模式）：展示一次生成的过程记录——顶部汇总、逐轮模型
 * 调用与工具入参出参、发给模型的上下文快照。入口按钮由 MessageItem 的
 * 操作栏提供，本组件随消息常驻挂载（open=false 时隐藏）：open 首次为真
 * 才发请求（点开才请求），结果缓存在本实例里，收起再展开不重复请求。
 * 后端口径：读取要求 debug_mode 打开（否则一律 404），生成时没记录的
 * 消息同样 404，所以 404 按「没有轨迹」展示而不是错误。
 */
const props = defineProps<{
  conversationId: string
  messageId: string
  /** 入口按钮的展开态：首次为真时才懒加载 */
  open: boolean
}>()

const { t } = useI18n()

const status = ref<'idle' | 'loading' | 'ready' | 'notFound' | 'error'>('idle')
const trace = ref<MessageTrace | null>(null)

async function load() {
  status.value = 'loading'
  try {
    trace.value = await apiGetMessageTrace(props.conversationId, props.messageId)
    status.value = 'ready'
  } catch (e) {
    status.value = e instanceof ApiError && e.status === 404 ? 'notFound' : 'error'
  }
}

// 点开才请求：只在第一次展开时拉取，之后（含收起再展开）用本实例缓存
watch(
  () => props.open,
  (open) => {
    if (open && status.value === 'idle') void load()
  },
)

/** 收起再展开不重复请求（ready 后不再拉取）；失败可用重试按钮重拉 */
async function retry() {
  if (status.value === 'loading') return
  await load()
}

// ---- 摘要 ----

const totals = computed(() => trace.value?.trace.totals ?? null)

/** 耗时按秒展示：一位小数，超过 20 秒取整避免无意义的精度 */
function secondsOf(ms: number): string {
  return (ms / 1000).toFixed(ms >= 20000 ? 0 : 1)
}

const summaryStats = computed(() => {
  const value = totals.value
  if (!value) return ''
  return t('chat.trace.summaryStats', {
    rounds: value.rounds,
    input: value.inputTokens,
    output: value.outputTokens,
    seconds: secondsOf(value.durationMs),
  })
})

const STATUS_BADGES: Record<string, { labelKey: string; class: string }> = {
  completed: {
    labelKey: 'chat.trace.statusCompleted',
    class: 'border-success/40 bg-success-soft text-success',
  },
  stopped: {
    labelKey: 'chat.trace.statusStopped',
    class: 'border-warning/40 bg-warning-soft text-warning',
  },
  failed: {
    labelKey: 'chat.trace.statusFailed',
    class: 'border-danger/40 bg-danger/10 text-danger',
  },
}

const badge = computed(() => {
  const value = totals.value?.finalStatus
  return value ? STATUS_BADGES[value] ?? null : null
})

// ---- 轮次与工具调用 ----

const FINISH_REASON_KEYS: Record<string, string> = {
  tool_calls: 'chat.trace.finishReason.tool_calls',
  stop: 'chat.trace.finishReason.stop',
  length: 'chat.trace.finishReason.length',
  stopped: 'chat.trace.finishReason.stopped',
  error: 'chat.trace.finishReason.error',
}

/** 契约枚举内的结束原因走文案，枚举外（如 content_filter）原样展示 */
function finishReasonLabel(reason: string): string {
  const key = FINISH_REASON_KEYS[reason]
  return key ? t(key) : reason
}

/** 已知工具走 agents.tool 的中文名映射；自定义 / MCP 工具原样显示 */
function toolLabel(toolName: string): string {
  const key = chatToolNameKey(toolName)
  return key ? t(`agents.tool.${key}`) : toolName
}

function toolStatusLabel(call: TraceToolCall): string {
  if (call.skipped) return t('chat.trace.toolSkipped')
  return call.success ? t('chat.trace.toolSuccess') : t('chat.trace.toolFailed')
}

function toolStatusClass(call: TraceToolCall): string {
  if (call.skipped) return 'border-line bg-panel text-fg-placeholder'
  return call.success
    ? 'border-success/40 bg-success-soft text-success'
    : 'border-danger/40 bg-danger/10 text-danger'
}

function argsText(call: TraceToolCall): string {
  return JSON.stringify(call.arguments, null, 2)
}

/** 展开态按 callId 记（一轮可能有多个工具调用），ref 包 Set 即响应式 */
const argsOpen = ref(new Set<string>())
const resultsOpen = ref(new Set<string>())

function toggleArgs(callId: string) {
  const next = new Set(argsOpen.value)
  if (next.has(callId)) next.delete(callId)
  else next.add(callId)
  argsOpen.value = next
}

function toggleResult(callId: string) {
  const next = new Set(resultsOpen.value)
  if (next.has(callId)) next.delete(callId)
  else next.add(callId)
  resultsOpen.value = next
}

// ---- 上下文快照（默认折叠） ----

const contextOpen = ref(false)
const syspromptOpen = ref(false)

const history = computed(() => trace.value?.trace.context.history ?? null)

/** 分段占比条：按 chars 占总字符的简单比例 */
function segmentWidth(chars: number): string {
  const total = trace.value?.trace.context.systemPromptSegments.reduce((sum, s) => sum + s.chars, 0)
  if (!total || total <= 0) return '0%'
  const percent = Math.round((chars / total) * 100)
  // 占比极小（长尾分段）也给一条可见的最小宽度，否则 0 宽度看不出有这一段
  return `${Math.max(percent, 1)}%`
}
</script>

<template>
  <div
    class="w-full rounded-card border border-line bg-panel-secondary p-3 text-13 text-fg"
    data-testid="message-trace-panel"
  >
    <!-- 加载中 -->
    <div v-if="status === 'loading'" class="flex items-center gap-2 text-fg-secondary" data-testid="trace-loading">
      <Spinner :size="14" />
      {{ t('common.loading') }}
    </div>

    <!-- 生成时调试模式没打开（或本来就没记录）：后端一律 404 -->
    <p v-else-if="status === 'notFound'" class="text-fg-secondary" data-testid="trace-not-found">
      {{ t('chat.trace.notFound') }}
    </p>

    <!-- 请求失败：就地提示 + 可重试 -->
    <div v-else-if="status === 'error'" class="flex flex-wrap items-center gap-2" data-testid="trace-error">
      <Icon name="alertCircle" :size="14" class="shrink-0 text-danger" />
      <span class="min-w-0 flex-1 text-fg-secondary">{{ t('chat.trace.loadFailed') }}</span>
      <Button size="sm" variant="secondary" @click="retry">{{ t('common.retry') }}</Button>
    </div>

    <template v-else-if="status === 'ready' && trace">
      <!-- 顶部摘要：结果徽标 + 汇总数字（+ 费用，非空时） -->
      <div class="flex flex-wrap items-center gap-2" data-testid="trace-summary">
        <span
          v-if="badge"
          :class="badge.class"
          class="inline-flex items-center rounded-full border px-2 py-0.5 text-11 font-medium"
          data-testid="trace-status-badge"
        >
          {{ t(badge.labelKey) }}
        </span>
        <span class="text-fg-secondary" data-testid="trace-summary-stats">{{ summaryStats }}</span>
        <span v-if="totals?.cost" class="text-fg-secondary">
          {{ t('chat.usageCost', { cost: totals.cost }) }}
        </span>
      </div>
      <p
        v-if="totals?.finalStatus === 'failed' && totals?.error"
        class="mt-1.5 text-12 text-danger"
        data-testid="trace-totals-error"
      >
        {{ t('chat.trace.errorLabel') }}：{{ totals.error }}
      </p>

      <!-- 逐轮时间线 -->
      <div class="mt-3" data-testid="trace-rounds">
        <p class="text-12 font-medium text-fg-placeholder">{{ t('chat.trace.roundsTitle') }}</p>
        <p v-if="trace.trace.rounds.length === 0" class="mt-1.5 text-fg-secondary" data-testid="trace-empty-rounds">
          {{ t('chat.trace.emptyRounds') }}
        </p>
        <div class="mt-1.5 space-y-2">
          <div
            v-for="round in trace.trace.rounds"
            :key="round.round"
            class="rounded-card border border-line bg-panel p-2.5"
            :data-testid="`trace-round-${round.round}`"
          >
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <span class="font-medium">{{ t('chat.trace.roundLabel', { round: round.round }) }}</span>
              <span class="text-fg-secondary">{{ round.model }}</span>
              <span
                class="rounded-full border border-line bg-panel-secondary px-1.5 py-0.5 text-11 text-fg-secondary"
                :data-testid="`trace-finish-${round.round}`"
              >
                {{ finishReasonLabel(round.finishReason) }}
              </span>
              <span class="text-11 text-fg-placeholder">
                {{ t('chat.trace.durationMs', { ms: round.durationMs }) }}
              </span>
            </div>
            <p class="mt-1 text-12 text-fg-secondary">
              {{ t('chat.trace.roundTokens', { input: round.inputTokens, output: round.outputTokens }) }}
              <template v-if="round.cost">
                · {{ t('chat.usageCost', { cost: round.cost }) }}
              </template>
            </p>

            <!-- 本轮工具调用：名称、成败（跳过标「未执行」）、耗时、入参、结果 -->
            <div v-if="round.toolCalls.length > 0" class="mt-2 space-y-2">
              <div
                v-for="call in round.toolCalls"
                :key="call.callId"
                class="rounded-control border border-line bg-panel-secondary p-2"
                :data-testid="`trace-tool-${call.callId}`"
              >
                <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span class="font-medium" data-testid="trace-tool-name">{{ toolLabel(call.toolName) }}</span>
                  <span
                    :class="toolStatusClass(call)"
                    class="rounded-full border px-1.5 py-0.5 text-11"
                    :data-testid="`trace-tool-status-${call.callId}`"
                  >
                    {{ toolStatusLabel(call) }}
                  </span>
                  <span class="text-11 text-fg-placeholder">
                    {{ t('chat.trace.durationMs', { ms: call.durationMs }) }}
                  </span>
                  <span v-if="call.resultTruncated" class="text-11 text-fg-placeholder" data-testid="trace-tool-truncated">
                    {{ t('chat.trace.resultTruncated') }}
                  </span>
                </div>

                <!-- 入参：代码块，默认折叠可展开，横向可滚 -->
                <div class="mt-1.5">
                  <button
                    type="button"
                    class="text-12 text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
                    :aria-expanded="argsOpen.has(call.callId)"
                    :data-testid="`trace-args-toggle-${call.callId}`"
                    @click="toggleArgs(call.callId)"
                  >
                    {{ t('chat.trace.argsLabel') }}
                    {{ argsOpen.has(call.callId) ? t('chat.trace.collapse') : t('chat.trace.expand') }}
                  </button>
                  <pre
                    v-if="argsOpen.has(call.callId)"
                    class="mt-1 max-h-40 overflow-auto rounded-control bg-panel p-2 font-mono text-12 leading-4 whitespace-pre"
                    :data-testid="`trace-args-${call.callId}`"
                  >{{ argsText(call) }}</pre>
                </div>

                <!-- 结果：预格式化，默认限高可展开，横向可滚 -->
                <div v-if="call.result" class="mt-1.5">
                  <div class="flex items-center gap-2">
                    <span class="text-12 text-fg-secondary">{{ t('chat.trace.resultLabel') }}</span>
                    <button
                      type="button"
                      class="text-12 text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
                      :aria-expanded="resultsOpen.has(call.callId)"
                      :data-testid="`trace-result-toggle-${call.callId}`"
                      @click="toggleResult(call.callId)"
                    >
                      {{ resultsOpen.has(call.callId) ? t('chat.trace.collapse') : t('chat.trace.expand') }}
                    </button>
                  </div>
                  <pre
                    class="mt-1 overflow-auto rounded-control bg-panel p-2 font-mono text-12 leading-4 whitespace-pre"
                    :class="resultsOpen.has(call.callId) ? '' : 'max-h-24'"
                  >{{ call.result }}</pre>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- 发给模型的上下文（默认折叠） -->
      <div class="mt-3 rounded-card border border-line bg-panel p-2.5" data-testid="trace-context-section">
        <button
          type="button"
          class="flex w-full items-center gap-1.5 text-12 font-medium text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-expanded="contextOpen"
          data-testid="trace-context-toggle"
          @click="contextOpen = !contextOpen"
        >
          <Icon name="chevronRight" :size="12" :class="cn('shrink-0 transition-transform', contextOpen && 'rotate-90')" />
          {{ t('chat.trace.contextTitle') }}
        </button>

        <div v-if="contextOpen" class="mt-2 space-y-3" data-testid="trace-context">
          <!-- 提示词分段占比条 -->
          <section v-if="trace.trace.context.systemPromptSegments.length > 0" data-testid="trace-segments-section">
            <p class="text-12 font-medium text-fg">{{ t('chat.trace.segmentsTitle') }}</p>
            <div class="mt-1.5 space-y-1.5" data-testid="trace-segments">
              <div v-for="segment in trace.trace.context.systemPromptSegments" :key="segment.name">
                <div class="flex items-center justify-between gap-2 text-12">
                  <span class="min-w-0 truncate text-fg-secondary">{{ segment.name }}</span>
                  <span class="shrink-0 text-fg-placeholder">
                    {{ t('chat.trace.segmentChars', { chars: segment.chars }) }}
                  </span>
                </div>
                <div class="mt-0.5 h-1.5 overflow-hidden rounded-full bg-line">
                  <div class="h-full rounded-full bg-primary" :style="{ width: segmentWidth(segment.chars) }" />
                </div>
              </div>
            </div>
          </section>

          <!-- 历史回放统计 -->
          <section v-if="history" data-testid="trace-history">
            <p class="text-12 font-medium text-fg">{{ t('chat.trace.historyTitle') }}</p>
            <p class="mt-1 text-12 text-fg-secondary">
              {{
                t('chat.trace.historyLine', {
                  replayed: history.replayedMessages,
                  tokens: history.estimatedTokens,
                  trimmed: history.trimmedMessages,
                })
              }}
              · {{ history.summaryUsed ? t('chat.trace.summaryUsed') : t('chat.trace.summaryNotUsed') }}
            </p>
          </section>

          <!-- 诊断事件（上下文被裁剪、工具被跳过、检索失败降级等） -->
          <section v-if="trace.trace.context.events.length > 0" data-testid="trace-events">
            <p class="text-12 font-medium text-fg">{{ t('chat.trace.eventsTitle') }}</p>
            <ul class="mt-1 space-y-1 text-12 text-fg-secondary">
              <li v-for="(event, index) in trace.trace.context.events" :key="`${event.name}-${index}`">
                <span class="text-fg-placeholder">{{ event.name }}</span>
                · {{ event.detail }}
              </li>
            </ul>
          </section>

          <!-- 注入的记忆预览 -->
          <section v-if="trace.trace.context.memories.length > 0" data-testid="trace-memories">
            <p class="text-12 font-medium text-fg">{{ t('chat.trace.memoriesTitle') }}</p>
            <ul class="mt-1 space-y-1 text-12 text-fg-secondary">
              <li v-for="memory in trace.trace.context.memories" :key="memory.id">
                <span class="text-fg-placeholder">{{ memory.type }}</span>
                · {{ memory.preview }}
              </li>
            </ul>
          </section>

          <!-- 命中的知识分块（带相似度） -->
          <section v-if="trace.trace.context.knowledgeChunks.length > 0" data-testid="trace-knowledge">
            <p class="text-12 font-medium text-fg">{{ t('chat.trace.knowledgeTitle') }}</p>
            <ul class="mt-1 space-y-1 text-12 text-fg-secondary">
              <li v-for="chunk in trace.trace.context.knowledgeChunks" :key="chunk.chunkId">
                <span v-if="chunk.score != null" class="text-fg-placeholder">
                  {{ t('chat.trace.chunkScore', { score: chunk.score }) }}
                </span>
                {{ chunk.preview }}
              </li>
            </ul>
          </section>

          <!-- 技能包名 -->
          <section v-if="trace.trace.context.skills.length > 0" data-testid="trace-skills">
            <p class="text-12 font-medium text-fg">{{ t('chat.trace.skillsTitle') }}</p>
            <ul class="mt-1 space-y-1 text-12 text-fg-secondary">
              <li v-for="skill in trace.trace.context.skills" :key="skill.name">{{ skill.name }}</li>
            </ul>
          </section>

          <!-- 最终系统提示词全文：默认折叠，展开后限高可滚 -->
          <section>
            <button
              type="button"
              class="text-12 text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
              :aria-expanded="syspromptOpen"
              data-testid="trace-sysprompt-toggle"
              @click="syspromptOpen = !syspromptOpen"
            >
              {{ t('chat.trace.syspromptTitle') }}
              {{ syspromptOpen ? t('chat.trace.collapse') : t('chat.trace.expand') }}
            </button>
            <pre
              v-if="syspromptOpen"
              class="mt-1 max-h-60 overflow-auto rounded-control bg-panel-secondary p-2 font-mono text-12 leading-4 whitespace-pre"
              data-testid="trace-sysprompt"
            >{{ trace.trace.context.systemPrompt }}</pre>
          </section>
        </div>
      </div>
    </template>
  </div>
</template>
