<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Checkbox, Input, Label, Select, Switch, Textarea } from '@/components/ui'
import { ApiError } from '@/api/client'
import {
  apiCreateTool,
  apiUpdateTool,
  type Tool,
  type ToolAuthType,
  type ToolBodyType,
  type ToolDefinition,
  type ToolMethod,
  type ToolParamIn,
  type ToolParamType,
} from '@/api/tools'
import { coerceParameterDefault, validateDefinition } from './toolDefinition'

/**
 * 自定义工具新建 / 编辑表单（F8，可视化配置）。
 * 校验规则镜像服务端 validate.go（模板 {{参数名}} 必须已声明、path 占位符与
 * in=path 声明一一对应等），后端仍是权威：422 的中文说明原样展示。
 * 密钥只写不读：编辑时显示掩码，留空表示不修改。
 */
const props = defineProps<{
  /** null 表示新建 */
  tool: Tool | null
}>()

const emit = defineEmits<{ saved: [Tool] }>()

const { t } = useI18n()

const METHODS: ToolMethod[] = ['GET', 'POST', 'PUT', 'PATCH', 'DELETE']
const AUTH_TYPES: ToolAuthType[] = ['none', 'bearer', 'header', 'query']
const BODY_TYPES: ToolBodyType[] = ['none', 'json', 'form']
const PARAM_TYPES: ToolParamType[] = ['string', 'number', 'integer', 'boolean']
const PARAM_INS: ToolParamIn[] = ['path', 'query', 'header', 'body']

/** 参数声明的表单行：default 以文本编辑，提交时按类型换算 */
interface ParamRow {
  name: string
  type: ToolParamType
  required: boolean
  description: string
  in: ToolParamIn
  defaultText: string
}

function emptyParam(): ParamRow {
  return { name: '', type: 'string', required: false, description: '', in: 'query', defaultText: '' }
}

const form = reactive({
  name: '',
  displayName: '',
  description: '',
  baseUrl: '',
  method: 'GET' as ToolMethod,
  path: '',
  headers: [] as { name: string; value: string }[],
  query: [] as { name: string; value: string }[],
  bodyType: 'none' as ToolBodyType,
  bodyTemplate: '',
  authType: 'none' as ToolAuthType,
  authHeaderName: '',
  authQueryName: '',
  apiKey: '',
  parameters: [emptyParam()],
  timeoutMs: 10000,
  sensitive: false,
})

const errors = reactive<Record<string, string | undefined>>({})
const saving = ref(false)

watch(
  () => props.tool,
  (tool) => {
    if (!tool) return
    form.name = tool.name
    form.displayName = tool.displayName
    form.description = tool.description
    form.baseUrl = tool.definition.baseUrl
    form.method = tool.definition.method
    form.path = tool.definition.path
    form.headers = tool.definition.headers.map((kv) => ({ ...kv }))
    form.query = tool.definition.query.map((kv) => ({ ...kv }))
    form.bodyType = tool.definition.body.type
    form.bodyTemplate = tool.definition.body.template
    form.authType = tool.definition.auth.type
    form.authHeaderName = tool.definition.auth.headerName ?? ''
    form.authQueryName = tool.definition.auth.queryName ?? ''
    form.apiKey = ''
    form.parameters = tool.definition.parameters.length
      ? tool.definition.parameters.map((p) => ({
          name: p.name,
          type: p.type,
          required: p.required,
          description: p.description,
          in: p.in,
          defaultText: p.default === undefined ? '' : String(p.default),
        }))
      : [emptyParam()]
    form.timeoutMs = tool.definition.timeoutMs
    form.sensitive = tool.sensitive
  },
  { immediate: true },
)

function addHeader() {
  form.headers.push({ name: '', value: '' })
}

function addQuery() {
  form.query.push({ name: '', value: '' })
}

function addParam() {
  form.parameters.push(emptyParam())
}

/** 切到 path 时自动置为必填（契约要求 in=path 必须必填） */
function onParamInChange(row: ParamRow, value: string) {
  row.in = value as ToolParamIn
  if (row.in === 'path') row.required = true
}

/** 组装定义；参数默认值换算失败时写入 errors.parameters */
function buildDefinition(): ToolDefinition | null {
  const defaults: Record<string, string | number | boolean> = {}
  let defaultError: string | undefined
  const parameters = form.parameters
    .filter((p) => p.name.trim() !== '')
    .map((row) => {
      const p = {
        name: row.name.trim(),
        type: row.type,
        // path 参数必然要填：声明强制必填
        required: row.in === 'path' ? true : row.required,
        description: row.description.trim(),
        in: row.in,
      }
      if (row.defaultText.trim() !== '') {
        const { value, error } = coerceParameterDefault(p, row.defaultText, t)
        if (error) defaultError = error
        else if (value !== undefined) defaults[p.name] = value
      }
      return p
    })
  if (defaultError) {
    errors.parameters = defaultError
    return null
  }
  return {
    // 与后端 normalizeBaseURL 一致：去尾部斜杠，保证与 path 拼接正确
    baseUrl: form.baseUrl.trim().replace(/\/+$/, ''),
    method: form.method,
    path: form.path.trim(),
    headers: form.headers.filter((kv) => kv.name.trim() !== ''),
    query: form.query.filter((kv) => kv.name.trim() !== ''),
    body: { type: form.bodyType, template: form.bodyType === 'none' ? '' : form.bodyTemplate },
    auth: {
      type: form.authType,
      headerName: form.authType === 'header' ? form.authHeaderName.trim() : undefined,
      queryName: form.authType === 'query' ? form.authQueryName.trim() : undefined,
    },
    parameters: parameters.map((p) => ({
      ...p,
      ...(defaults[p.name] !== undefined ? { default: defaults[p.name] } : {}),
    })),
    timeoutMs: form.timeoutMs,
  }
}

function validate(): boolean {
  for (const key of Object.keys(errors)) errors[key] = undefined
  if (!/^[A-Za-z_][A-Za-z0-9_]{0,63}$/.test(form.name.trim())) {
    errors.name = t('tools.errorNameInvalid')
  }
  if (!form.displayName.trim()) {
    errors.displayName = t('tools.errorDisplayNameRequired')
  }
  // 名称为空的行提交时会被静默丢弃，先指出来让用户补名称或删行，而不是悄悄少配
  if (form.headers.some((kv) => kv.name.trim() === '')) {
    errors.headers = t('tools.errorHeaderRowNameRequired')
  }
  if (form.query.some((kv) => kv.name.trim() === '')) {
    errors.query = t('tools.errorQueryRowNameRequired')
  }
  const definition = buildDefinition()
  if (!definition) return false
  const problems = validateDefinition(definition, t)
  // problems 的键可能是 undefined（区块通过时），只取真实存在的错误
  const messages = Object.entries(problems).filter((entry) => entry[1])
  for (const [key, message] of messages) {
    errors[key] = message
  }
  return messages.length === 0
}

async function save() {
  errors.form = undefined
  if (!validate()) return
  saving.value = true
  try {
    const definition = buildDefinition()!
    // 鉴权方式为「无」时密钥输入框已隐藏：把误填后切回来的值一起吞掉不再提交
    const apiKey = form.authType === 'none' ? '' : form.apiKey.trim()
    const saved = props.tool
      ? await apiUpdateTool(props.tool.id, {
          name: form.name.trim(),
          displayName: form.displayName.trim(),
          description: form.description.trim(),
          definition,
          // 密钥只写不读：留空表示不修改；顺手 trim，避免纯空白被当成已填写
          ...(apiKey ? { apiKey } : {}),
          sensitive: form.sensitive,
        })
      : await apiCreateTool({
          name: form.name.trim(),
          displayName: form.displayName.trim(),
          description: form.description.trim(),
          definition,
          ...(apiKey ? { apiKey } : {}),
          sensitive: form.sensitive,
        })
    emit('saved', saved)
  } catch (e) {
    errors.form = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <form class="space-y-5" data-testid="tool-form" novalidate @submit.prevent="save">
    <div class="grid gap-4 sm:grid-cols-2">
      <div class="space-y-1.5">
        <Label for="tool-name">{{ t('tools.fieldName') }}</Label>
        <Input
          id="tool-name"
          v-model="form.name"
          :maxlength="64"
          :placeholder="t('tools.fieldNamePlaceholder')"
          :invalid="Boolean(errors.name)"
          data-testid="tool-name"
        />
        <p class="text-12 text-fg-placeholder">{{ t('tools.fieldNameHint') }}</p>
        <p v-if="errors.name" class="text-12 text-danger">{{ errors.name }}</p>
      </div>
      <div class="space-y-1.5">
        <Label for="tool-display-name">{{ t('tools.fieldDisplayName') }}</Label>
        <Input
          id="tool-display-name"
          v-model="form.displayName"
          :maxlength="128"
          :placeholder="t('tools.fieldDisplayNamePlaceholder')"
          :invalid="Boolean(errors.displayName)"
          data-testid="tool-display-name"
        />
        <p v-if="errors.displayName" class="text-12 text-danger">{{ errors.displayName }}</p>
      </div>
    </div>

    <div class="space-y-1.5">
      <Label for="tool-description">{{ t('tools.fieldDescription') }}</Label>
      <Textarea
        id="tool-description"
        v-model="form.description"
        :rows="2"
        :maxlength="1024"
        :placeholder="t('tools.fieldDescriptionPlaceholder')"
      />
    </div>

    <!-- 接口配置 -->
    <fieldset class="space-y-4 rounded-card border border-line p-4" data-testid="tool-request-config">
      <legend class="px-1 text-14 font-medium text-fg">{{ t('tools.sectionRequest') }}</legend>
      <div class="grid gap-4 sm:grid-cols-[1fr_120px]">
        <div class="space-y-1.5">
          <Label for="tool-base-url">{{ t('tools.fieldBaseUrl') }}</Label>
          <Input
            id="tool-base-url"
            v-model="form.baseUrl"
            :placeholder="t('tools.fieldBaseUrlPlaceholder')"
            :invalid="Boolean(errors.baseUrl)"
            data-testid="tool-base-url"
          />
          <p v-if="errors.baseUrl" class="text-12 text-danger">{{ errors.baseUrl }}</p>
        </div>
        <div class="space-y-1.5">
          <Label for="tool-method">{{ t('tools.fieldMethod') }}</Label>
          <Select
            id="tool-method"
            :model-value="form.method"
            :items="METHODS.map((m) => ({ value: m, label: m }))"
            :aria-label="t('tools.fieldMethod')"
            data-testid="tool-method"
            @update:model-value="(v) => (form.method = v as ToolMethod)"
          />
        </div>
      </div>
      <div class="grid gap-4 sm:grid-cols-2">
        <div class="space-y-1.5">
          <Label for="tool-path">{{ t('tools.fieldPath') }}</Label>
          <Input
            id="tool-path"
            v-model="form.path"
            :placeholder="t('tools.fieldPathPlaceholder')"
            :invalid="Boolean(errors.path)"
            data-testid="tool-path"
          />
          <p class="text-12 text-fg-placeholder">{{ t('tools.fieldPathHint') }}</p>
          <p v-if="errors.path" class="text-12 text-danger">{{ errors.path }}</p>
        </div>
        <div class="space-y-1.5">
          <Label for="tool-timeout">{{ t('tools.fieldTimeout') }}</Label>
          <Input
            id="tool-timeout"
            :model-value="String(form.timeoutMs)"
            type="number"
            :min="1000"
            :max="30000"
            :step="500"
            :invalid="Boolean(errors.timeout)"
            data-testid="tool-timeout"
            @update:model-value="(v) => (form.timeoutMs = Math.floor(Number(v) || 0))"
          />
          <p v-if="errors.timeout" class="text-12 text-danger">{{ errors.timeout }}</p>
        </div>
      </div>
    </fieldset>

    <!-- 鉴权 -->
    <fieldset class="space-y-3 rounded-card border border-line p-4" data-testid="tool-auth-config">
      <legend class="px-1 text-14 font-medium text-fg">{{ t('tools.sectionAuth') }}</legend>
      <div class="grid gap-4 sm:grid-cols-2">
        <div class="space-y-1.5">
          <Label for="tool-auth-type">{{ t('tools.fieldAuthType') }}</Label>
          <Select
            id="tool-auth-type"
            :model-value="form.authType"
            :items="AUTH_TYPES.map((a) => ({ value: a, label: t(`tools.authType.${a}`) }))"
            :aria-label="t('tools.fieldAuthType')"
            data-testid="tool-auth-type"
            @update:model-value="(v) => (form.authType = v as ToolAuthType)"
          />
        </div>
        <div v-if="form.authType === 'header'" class="space-y-1.5">
          <Label for="tool-auth-header-name">{{ t('tools.fieldAuthHeaderName') }}</Label>
          <Input
            id="tool-auth-header-name"
            v-model="form.authHeaderName"
            placeholder="X-Api-Key"
            :invalid="Boolean(errors.auth)"
            data-testid="tool-auth-header-name"
          />
        </div>
        <div v-if="form.authType === 'query'" class="space-y-1.5">
          <Label for="tool-auth-query-name">{{ t('tools.fieldAuthQueryName') }}</Label>
          <Input
            id="tool-auth-query-name"
            v-model="form.authQueryName"
            placeholder="api_key"
            :invalid="Boolean(errors.auth)"
            data-testid="tool-auth-query-name"
          />
        </div>
        <div v-if="form.authType !== 'none'" class="space-y-1.5">
          <Label for="tool-api-key">{{ t('tools.fieldApiKey') }}</Label>
          <Input
            id="tool-api-key"
            v-model="form.apiKey"
            type="password"
            :placeholder="props.tool ? t('tools.apiKeyEditPlaceholder') : t('tools.fieldApiKeyPlaceholder')"
            data-testid="tool-api-key"
          />
          <p class="text-12 text-fg-placeholder">
            {{
              props.tool
                ? t('tools.apiKeyEditHint', {
                    masked: props.tool.apiKeyMasked ?? t('tools.apiKeyNone'),
                  })
                : t('tools.apiKeyHint')
            }}
          </p>
        </div>
      </div>
      <p v-if="errors.auth" class="text-12 text-danger">{{ errors.auth }}</p>
    </fieldset>

    <!-- 请求头 -->
    <fieldset class="space-y-2" data-testid="tool-headers-config">
      <legend class="text-13 font-medium text-fg-secondary">{{ t('tools.sectionHeaders') }}</legend>
      <div v-for="(kv, index) in form.headers" :key="index" class="flex items-center gap-2">
        <Input
          v-model="kv.name"
          class="w-44"
          :placeholder="t('tools.fieldHeaderName')"
          :aria-label="`${t('tools.sectionHeaders')} ${index + 1}`"
          :data-testid="`tool-header-name-${index}`"
        />
        <Input
          v-model="kv.value"
          class="min-w-0 flex-1"
          :placeholder="t('tools.fieldHeaderValue')"
          :aria-label="`${t('tools.fieldHeaderValue')} ${index + 1}`"
          :data-testid="`tool-header-value-${index}`"
        />
        <Button
          variant="ghost"
          size="sm"
          type="button"
          :aria-label="t('tools.removeRow')"
          :data-testid="`tool-header-remove-${index}`"
          @click="form.headers.splice(index, 1)"
        >
          ×
        </Button>
      </div>
      <p v-if="errors.headers" class="text-12 text-danger">{{ errors.headers }}</p>
      <Button variant="secondary" size="sm" type="button" data-testid="tool-add-header" @click="addHeader">
        {{ t('tools.addRow') }}
      </Button>
    </fieldset>

    <!-- 查询参数 -->
    <fieldset class="space-y-2" data-testid="tool-query-config">
      <legend class="text-13 font-medium text-fg-secondary">{{ t('tools.sectionQuery') }}</legend>
      <div v-for="(kv, index) in form.query" :key="index" class="flex items-center gap-2">
        <Input
          v-model="kv.name"
          class="w-44"
          :placeholder="t('tools.fieldQueryParamName')"
          :aria-label="`${t('tools.sectionQuery')} ${index + 1}`"
          :data-testid="`tool-query-name-${index}`"
        />
        <Input
          v-model="kv.value"
          class="min-w-0 flex-1"
          :placeholder="t('tools.fieldQueryValue')"
          :aria-label="`${t('tools.fieldQueryValue')} ${index + 1}`"
          :data-testid="`tool-query-value-${index}`"
        />
        <Button
          variant="ghost"
          size="sm"
          type="button"
          :aria-label="t('tools.removeRow')"
          :data-testid="`tool-query-remove-${index}`"
          @click="form.query.splice(index, 1)"
        >
          ×
        </Button>
      </div>
      <p v-if="errors.query" class="text-12 text-danger">{{ errors.query }}</p>
      <Button variant="secondary" size="sm" type="button" data-testid="tool-add-query" @click="addQuery">
        {{ t('tools.addRow') }}
      </Button>
    </fieldset>

    <!-- 请求体 -->
    <fieldset class="space-y-3" data-testid="tool-body-config">
      <legend class="text-13 font-medium text-fg-secondary">{{ t('tools.sectionBody') }}</legend>
      <div class="max-w-56 space-y-1.5">
        <Label for="tool-body-type">{{ t('tools.fieldBodyType') }}</Label>
        <Select
          id="tool-body-type"
          :model-value="form.bodyType"
          :items="BODY_TYPES.map((b) => ({ value: b, label: t(`tools.bodyType.${b}`) }))"
          :aria-label="t('tools.fieldBodyType')"
          data-testid="tool-body-type"
          @update:model-value="(v) => (form.bodyType = v as ToolBodyType)"
        />
      </div>
      <div v-if="form.bodyType !== 'none'" class="space-y-1.5">
        <Label for="tool-body-template">{{ t('tools.fieldBodyTemplate') }}</Label>
        <Textarea
          id="tool-body-template"
          v-model="form.bodyTemplate"
          :rows="4"
          :placeholder="form.bodyType === 'json' ? '{&quot;city&quot;: &quot;北京&quot;}' : 'city=北京&amp;days=3'"
          :invalid="Boolean(errors.body)"
          data-testid="tool-body-template"
        />
        <p class="text-12 text-fg-placeholder">{{ t('tools.fieldBodyTemplateHint') }}</p>
        <p v-if="errors.body" class="text-12 text-danger">{{ errors.body }}</p>
      </div>
    </fieldset>

    <!-- 参数声明 -->
    <fieldset class="space-y-2" data-testid="tool-params-config">
      <legend class="text-13 font-medium text-fg-secondary">{{ t('tools.sectionParameters') }}</legend>
      <p class="text-12 text-fg-placeholder">{{ t('tools.parametersHint') }}</p>
      <div
        v-for="(row, index) in form.parameters"
        :key="index"
        class="flex flex-wrap items-center gap-2 rounded-card border border-line p-2"
        :data-testid="`tool-param-row-${index}`"
      >
        <Input
          v-model="row.name"
          class="w-36"
          :placeholder="t('tools.fieldParamName')"
          :aria-label="t('tools.fieldParamName')"
          :data-testid="`tool-param-name-${index}`"
        />
        <div class="w-28">
          <Select
            :model-value="row.type"
            :items="PARAM_TYPES.map((tp) => ({ value: tp, label: t(`tools.paramType.${tp}`) }))"
            :aria-label="t('tools.fieldParamType')"
            :data-testid="`tool-param-type-${index}`"
            @update:model-value="(v) => (row.type = v as ToolParamType)"
          />
        </div>
        <div class="w-28">
          <Select
            :model-value="row.in"
            :items="PARAM_INS.map((loc) => ({ value: loc, label: t(`tools.paramIn.${loc}`) }))"
            :aria-label="t('tools.fieldParamIn')"
            :data-testid="`tool-param-in-${index}`"
            @update:model-value="(v) => onParamInChange(row, v)"
          />
        </div>
        <Checkbox
          :model-value="row.required"
          :label="t('tools.fieldParamRequired')"
          :disabled="row.in === 'path'"
          :data-testid="`tool-param-required-${index}`"
          @update:model-value="(v) => (row.required = v)"
        />
        <Input
          v-model="row.description"
          class="min-w-40 flex-1"
          :placeholder="t('tools.fieldParamDescription')"
          :aria-label="t('tools.fieldParamDescription')"
          :data-testid="`tool-param-description-${index}`"
        />
        <Input
          v-model="row.defaultText"
          class="w-28"
          :placeholder="t('tools.fieldParamDefault')"
          :aria-label="t('tools.fieldParamDefault')"
          :data-testid="`tool-param-default-${index}`"
        />
        <Button
          variant="ghost"
          size="sm"
          type="button"
          :aria-label="t('tools.removeRow')"
          :data-testid="`tool-param-remove-${index}`"
          @click="form.parameters.length > 1 ? form.parameters.splice(index, 1) : (form.parameters = [emptyParam()])"
        >
          ×
        </Button>
      </div>
      <p v-if="errors.parameters" class="text-12 text-danger">{{ errors.parameters }}</p>
      <Button variant="secondary" size="sm" type="button" data-testid="tool-add-param" @click="addParam">
        {{ t('tools.addParam') }}
      </Button>
    </fieldset>

    <!-- 敏感开关 -->
    <div class="flex items-start justify-between gap-4">
      <span class="min-w-0">
        <Label for="tool-sensitive">{{ t('tools.fieldSensitive') }}</Label>
        <p class="mt-0.5 text-12 leading-4 text-fg-secondary">{{ t('tools.sensitiveHint') }}</p>
      </span>
      <Switch
        id="tool-sensitive"
        :model-value="form.sensitive"
        data-testid="tool-sensitive"
        @update:checked="form.sensitive = $event"
      />
    </div>

    <Alert v-if="errors.form" variant="danger" :title="errors.form" data-testid="tool-form-error" />

    <div class="flex justify-end gap-2">
      <Button type="submit" :loading="saving" data-testid="tool-save">
        {{ t('common.save') }}
      </Button>
    </div>
  </form>
</template>
