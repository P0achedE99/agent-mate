<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Badge, Button, Input, Label, Spinner } from '@/components/ui'
import { ApiError } from '@/api/client'
import { apiTestTool, type Tool, type ToolTestResult } from '@/api/tools'

/**
 * 试调面板（F8）：按参数声明生成输入，真实调用一次工具。
 * 参数值按声明类型换算；结果展示成功与否、状态码、耗时、内容类型与响应预览。
 * 网络失败与上游错误不进状态码——看 success 与 error_message。
 */
const props = defineProps<{ tool: Tool }>()

const { t } = useI18n()

/** 每个声明参数一行输入，值以文本编辑、提交时按类型换算 */
const argInputs = reactive<Record<string, string>>({})
for (const p of props.tool.definition.parameters) {
  argInputs[p.name] = p.default !== undefined ? String(p.default) : ''
}

const running = ref(false)
const result = ref<ToolTestResult | null>(null)
const error = ref<string | null>(null)

/** 类型不对的参数（如数字栏填了非数字）：本地先指出，不发请求 */
const argProblems = computed<Record<string, string>>(() => {
  const problems: Record<string, string> = {}
  for (const p of props.tool.definition.parameters) {
    const text = (argInputs[p.name] ?? '').trim()
    if (text === '') continue
    if (p.type === 'number' && !Number.isFinite(Number(text))) {
      problems[p.name] = t('tools.testArgNotNumber', { name: p.name })
    } else if (p.type === 'integer' && !Number.isInteger(Number(text))) {
      problems[p.name] = t('tools.testArgNotInteger', { name: p.name })
    } else if (p.type === 'boolean' && text !== 'true' && text !== 'false') {
      problems[p.name] = t('tools.testArgNotBoolean', { name: p.name })
    }
  }
  return problems
})

/** 组装参数：空值不传（必填缺失交给后端 422 指名） */
function buildArgs(): Record<string, unknown> {
  const args: Record<string, unknown> = {}
  for (const p of props.tool.definition.parameters) {
    const text = (argInputs[p.name] ?? '').trim()
    if (text === '') continue
    switch (p.type) {
      case 'string':
        args[p.name] = text
        break
      case 'number':
      case 'integer':
        args[p.name] = Number(text)
        break
      case 'boolean':
        args[p.name] = text === 'true'
        break
    }
  }
  return args
}

async function run() {
  if (running.value) return
  error.value = null
  if (Object.keys(argProblems.value).length > 0) return
  running.value = true
  try {
    result.value = await apiTestTool(props.tool.id, buildArgs())
  } catch (e) {
    // 422（缺必填/类型不符）、429（并发超限）与网络错误都给出中文说明
    result.value = null
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    running.value = false
  }
}
</script>

<template>
  <div class="space-y-4" data-testid="tool-test-panel">
    <p class="text-13 text-fg-secondary">
      {{ t('tools.testDescription', { method: tool.definition.method, path: tool.definition.path || '/' }) }}
    </p>

    <div v-if="tool.definition.parameters.length > 0" class="space-y-2">
      <div v-for="p in tool.definition.parameters" :key="p.name" class="space-y-1">
        <Label :for="`tool-test-arg-${p.name}`">
          {{ p.name }}
          <span class="ml-1 text-12 font-normal text-fg-placeholder">
            {{ t(`tools.paramType.${p.type}`) }} · {{ t(`tools.paramIn.${p.in}`) }}{{ p.required ? ' · ' + t('tools.paramRequiredTag') : '' }}
          </span>
        </Label>
        <Input
          :id="`tool-test-arg-${p.name}`"
          v-model="argInputs[p.name]"
          :placeholder="p.description"
          :invalid="Boolean(argProblems[p.name])"
          :data-testid="`tool-test-arg-${p.name}`"
        />
        <p v-if="argProblems[p.name]" class="text-12 text-danger">{{ argProblems[p.name] }}</p>
      </div>
    </div>
    <p v-else class="text-13 text-fg-placeholder">{{ t('tools.testNoParams') }}</p>

    <div class="flex items-center gap-2">
      <Button :loading="running" data-testid="tool-test-run" @click="run">
        {{ t('tools.testRun') }}
      </Button>
      <Spinner v-if="running" :size="14" />
    </div>

    <p v-if="error" class="text-13 text-danger" data-testid="tool-test-error">{{ error }}</p>

    <div
      v-if="result"
      class="space-y-2 rounded-card border border-line p-3"
      data-testid="tool-test-result"
    >
      <div class="flex flex-wrap items-center gap-2">
        <Badge :variant="result.success ? 'primary' : 'danger'">
          {{ result.success ? t('tools.testSuccess') : t('tools.testFailure') }}
        </Badge>
        <span v-if="result.statusCode != null" class="text-13 tabular-nums text-fg">
          {{ t('tools.testStatusCode', { code: result.statusCode }) }}
        </span>
        <span v-else class="text-13 text-fg-secondary">{{ t('tools.testNoConnection') }}</span>
        <span class="text-13 tabular-nums text-fg-secondary">
          {{ t('tools.testDuration', { ms: result.durationMs }) }}
        </span>
        <span v-if="result.contentType" class="text-13 text-fg-placeholder">
          {{ result.contentType }}
        </span>
      </div>
      <p
        v-if="result.errorMessage"
        class="text-13 leading-5 text-danger"
        data-testid="tool-test-result-error"
      >
        {{ result.errorMessage }}
      </p>
      <pre
        v-if="result.bodyPreview"
        class="max-h-48 overflow-y-auto whitespace-pre-wrap break-all rounded-control bg-panel-secondary p-2 text-12 leading-4 text-fg-secondary"
        data-testid="tool-test-body"
      >{{ result.bodyPreview }}</pre>
    </div>
  </div>
</template>
