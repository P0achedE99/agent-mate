<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Checkbox, Dialog, Spinner } from '@/components/ui'
import { ApiError } from '@/api/client'
import {
  apiCreateTool,
  apiImportToolsFromOpenAPI,
  importRequestBodyBytes,
  IMPORT_BODY_MAX_BYTES,
  type ToolCandidate,
} from '@/api/tools'

/**
 * 从 OpenAPI 文档导入工具（F8）：选文件 → 后端解析（只解析不落库）→
 * 展示候选清单（勾选）→ 逐个创建。文档不合法 / 候选超过 50 个返回 422，
 * 请求体超过 1 MiB 是 413；错误说明直接展示。
 */
const props = defineProps<{ open: boolean }>()

const emit = defineEmits<{
  'update:open': [boolean]
  /** 至少创建成功一个后触发，参数是成功数量 */
  imported: [number]
}>()

const { t } = useI18n()

/** 候选行：selected 是「待创建」，done 是「已创建成功」（不再参与后续提交） */
interface CandidateRow {
  candidate: ToolCandidate
  selected: boolean
  done: boolean
}

const fileInput = ref<HTMLInputElement | null>(null)
const parsing = ref(false)
const parseError = ref<string | null>(null)
const candidates = ref<CandidateRow[]>([])
const importing = ref(false)
/** 创建进度与逐个失败的原因（部分成功也要讲清楚） */
const progress = ref({ done: 0, total: 0 })
const createErrors = ref<string[]>([])

const selectedCount = computed(() => candidates.value.filter((c) => c.selected).length)
/** 还没创建成功的候选：全选/全不选只作用于它们 */
const pendingRows = computed(() => candidates.value.filter((c) => !c.done))

function close() {
  if (parsing.value || importing.value) return
  emit('update:open', false)
  reset()
}

function reset() {
  parseError.value = null
  candidates.value = []
  importing.value = false
  progress.value = { done: 0, total: 0 }
  createErrors.value = []
}

function pickFile() {
  fileInput.value?.click()
}

/** 读文件全文：用 FileReader 而不是 Blob.text()（后者在 jsdom 缺失） */
function readFileText(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result ?? ''))
    // 错误最终在 onFile 里翻成通用的「导入失败」文案，这里不用再带用户文案
    reader.onerror = () => reject(reader.error ?? new Error('import file read failed'))
    reader.readAsText(file)
  })
}

async function onFile(file: File | undefined | null) {
  if (!file || parsing.value) return
  parseError.value = null
  // 快速拒绝：请求体至少是原文的转义包装，文件本体超限必然超限，不必先读全文
  if (file.size > IMPORT_BODY_MAX_BYTES) {
    parseError.value = t('tools.importTooLarge')
    return
  }
  parsing.value = true
  try {
    const document = await readFileText(file)
    // 后端限的是整个请求体：document 会被 JSON 转义（引号/反斜杠/换行翻倍），
    // pretty-print 的原文不到 1 MiB 也可能超，按实际请求体字节预检
    if (importRequestBodyBytes(document) > IMPORT_BODY_MAX_BYTES) {
      parseError.value = t('tools.importTooLarge')
      return
    }
    const parsed = await apiImportToolsFromOpenAPI(document)
    if (parsed.length === 0) {
      parseError.value = t('tools.importNoCandidates')
      return
    }
    candidates.value = parsed.map((candidate) => ({ candidate, selected: true, done: false }))
  } catch (e) {
    parseError.value = e instanceof ApiError ? e.message : t('tools.importFailed')
  } finally {
    parsing.value = false
  }
}

/** 全选 / 全不选（已创建成功的候选不参与） */
function toggleAll(on: boolean) {
  candidates.value = candidates.value.map((c) => ({ ...c, selected: c.done ? false : on }))
}

/** 逐个创建勾选的候选：单个失败不中断其余，结束后汇总说明 */
async function importSelected() {
  if (importing.value || selectedCount.value === 0) return
  importing.value = true
  createErrors.value = []
  const picked = candidates.value.filter((c) => c.selected)
  progress.value = { done: 0, total: picked.length }
  let created = 0
  for (const { candidate } of picked) {
    try {
      await apiCreateTool({
        name: candidate.name,
        displayName: candidate.displayName,
        description: candidate.description,
        definition: candidate.definition,
        sensitive: false,
      })
      created += 1
      // 成功的候选标为已完成并取消勾选：再次点「创建所选」只重试失败的，
      // 不会把已建成的再提交一遍（后端会按重名 422 拒掉）
      markDone(candidate.name)
    } catch (e) {
      createErrors.value.push(
        `${candidate.displayName}: ${e instanceof ApiError ? e.message : t('tools.importFailed')}`,
      )
    } finally {
      progress.value = { ...progress.value, done: progress.value.done + 1 }
    }
  }
  importing.value = false
  if (created > 0) {
    toast.success(t('tools.importCreatedToast', { count: created }))
    emit('imported', created)
  }
  if (created === picked.length) {
    emit('update:open', false)
    reset()
  }
}

/** 候选名在文档内唯一（后端解析保证），按名定位行 */
function markDone(name: string) {
  const row = candidates.value.find((c) => c.candidate.name === name)
  if (row) {
    row.done = true
    row.selected = false
  }
}
</script>

<template>
  <Dialog
    :open="props.open"
    :title="t('tools.importTitle')"
    :description="candidates.length === 0 ? t('tools.importDescription') : undefined"
    @update:open="(v) => (v ? null : close())"
  >
    <div class="space-y-4" data-testid="tool-import-dialog">
      <!-- 第一步：选文件 -->
      <div v-if="candidates.length === 0" class="space-y-3">
        <div
          class="flex items-center gap-3 rounded-card border border-dashed border-line p-4 transition-colors duration-150 hover:border-primary/40"
        >
          <Button
            variant="secondary"
            :loading="parsing"
            data-testid="tool-import-pick"
            @click="pickFile"
          >
            {{ t('tools.importPick') }}
          </Button>
          <p class="min-w-0 flex-1 text-12 leading-4 text-fg-placeholder">
            {{ t('tools.importPickHint') }}
          </p>
        </div>
        <p
          v-if="parsing"
          class="flex items-center gap-2 text-13 text-fg-secondary"
          data-testid="tool-import-parsing"
        >
          <Spinner :size="14" />
          {{ t('tools.importParsing') }}
        </p>
        <Alert
          v-if="parseError"
          variant="danger"
          :title="parseError"
          data-testid="tool-import-error"
        />
      </div>

      <!-- 第二步：勾选候选 -->
      <template v-else>
        <div class="flex items-center justify-between gap-2">
          <p class="text-13 text-fg-secondary" data-testid="tool-import-summary">
            {{ t('tools.importCandidateCount', { count: candidates.length }) }}
          </p>
          <Checkbox
            :model-value="pendingRows.length > 0 && selectedCount === pendingRows.length"
            :label="t('tools.importSelectAll')"
            data-testid="tool-import-select-all"
            @update:model-value="toggleAll"
          />
        </div>
        <ul class="max-h-72 space-y-1.5 overflow-y-auto" data-testid="tool-import-candidates">
          <li v-for="(item, index) in candidates" :key="item.candidate.name">
            <label
              class="flex items-start gap-2.5 rounded-control border border-line px-3 py-2.5 transition-colors duration-150"
              :class="[
                item.done ? 'cursor-default opacity-55' : 'cursor-pointer hover:bg-panel-secondary',
                item.selected || item.done ? '' : 'opacity-55',
              ]"
              :data-testid="`tool-import-candidate-${index}`"
            >
              <input
                type="checkbox"
                class="mt-0.5 size-4 shrink-0 accent-[var(--am-color-primary)]"
                :checked="item.selected"
                :disabled="item.done"
                :aria-label="item.candidate.displayName"
                @change="
                  (event) => {
                    candidates[index]!.selected = (event.target as HTMLInputElement).checked
                  }
                "
              />
              <span class="min-w-0 flex-1">
                <span class="flex flex-wrap items-center gap-1.5">
                  <span class="min-w-0 truncate text-14 text-fg">
                    {{ item.candidate.displayName }}
                  </span>
                  <Badge v-if="item.done" variant="primary" :data-testid="`tool-import-done-${index}`">
                    {{ t('tools.importCreatedBadge') }}
                  </Badge>
                  <Badge variant="neutral">
                    {{ item.candidate.definition.method }}
                    {{ item.candidate.definition.path || '/' }}
                  </Badge>
                </span>
                <span
                  v-if="item.candidate.description"
                  class="mt-0.5 line-clamp-2 block text-12 leading-4 text-fg-secondary"
                >
                  {{ item.candidate.description }}
                </span>
              </span>
            </label>
          </li>
        </ul>

        <p v-if="importing" class="text-13 text-fg-secondary" data-testid="tool-import-progress">
          {{ t('tools.importProgress', { done: progress.done, total: progress.total }) }}
        </p>
        <ul v-if="createErrors.length > 0" class="space-y-1" data-testid="tool-import-failures">
          <li v-for="(message, index) in createErrors" :key="index" class="text-12 text-danger">
            {{ message }}
          </li>
        </ul>
      </template>
    </div>

    <template #footer>
      <Button variant="ghost" :disabled="parsing || importing" @click="close">
        {{ t('common.cancel') }}
      </Button>
      <Button
        v-if="candidates.length > 0"
        :loading="importing"
        :disabled="selectedCount === 0"
        data-testid="tool-import-submit"
        @click="importSelected"
      >
        {{ t('tools.importSubmit', { count: selectedCount }) }}
      </Button>
    </template>
  </Dialog>

  <input
    ref="fileInput"
    type="file"
    accept=".json,.yaml,.yml,application/json,application/yaml,text/yaml"
    class="hidden"
    :aria-hidden="true"
    data-testid="tool-import-input"
    @change="
      (event) => {
        const target = event.target as HTMLInputElement
        void onFile(target.files?.[0])
        target.value = ''
      }
    "
  />
</template>
