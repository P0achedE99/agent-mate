<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Dialog, Input, Label, Spinner, Textarea } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiListSkills,
  apiGetSkill,
  apiCreateSkill,
  apiUpdateSkill,
  apiDeleteSkill,
  SKILL_MOUNT_MAX,
  SKILL_TRIGGER_MAX_COUNT,
  SKILL_TRIGGER_MAX_LENGTH,
  type SkillItem,
} from '@/api/skills'

/**
 * 智能体表单里的「技能包」区：列出本人的技能包（勾选挂载，显示名称与描述）、
 * 新建（粘贴或上传 .md；描述与触发词留空由服务端用对话模型生成一次）、
 * 编辑 / 删除 / 启用停用。挂载清单经 v-model:skillIds 与父级表单双向绑定
 * ——保存智能体时由父级整体替换（PUT /agents/{agentId}/skills），这里只
 * 维护勾选状态；已停用的技能包复选框禁用（后端 15103 拒绝挂载停用项，
 * 前端直接不给勾），加载到的清单经 update:skills 交给父级供 PUT 前剔除。
 */
const props = defineProps<{
  /** 挂载的技能包 ID 清单（顺序即挂载顺序） */
  skillIds: string[]
}>()

const emit = defineEmits<{
  'update:skillIds': [string[]]
  /** 清单加载完成（供父级在 PUT 前剔除已停用的 ID） */
  'update:skills': [SkillItem[]]
}>()

const { t } = useI18n()

// ---- 清单加载：挂载勾选项的来源 ----

const skills = ref<SkillItem[]>([])
const skillsLoading = ref(true)
const skillsError = ref<string | null>(null)

const SKILL_PAGE_SIZE = 100
/** 分页取全的防御性封顶：异常 total 不能变成无限循环（与知识库区同一做法） */
const SKILL_MAX_PAGES = 10

async function loadSkills() {
  skillsLoading.value = true
  skillsError.value = null
  try {
    // 按 total 续页取全：只取第 1 页会漏掉分页后面的技能包
    const first = await apiListSkills({ page: 1, pageSize: SKILL_PAGE_SIZE })
    const list = [...first.list]
    const totalPages = Math.min(Math.ceil(first.total / SKILL_PAGE_SIZE), SKILL_MAX_PAGES)
    for (let page = 2; page <= totalPages; page += 1) {
      const next = await apiListSkills({ page, pageSize: SKILL_PAGE_SIZE })
      list.push(...next.list)
    }
    skills.value = list
    emit('update:skills', list)
  } catch (e) {
    // 失败不静默成空列表：给出原因与重试
    skillsError.value = e instanceof ApiError ? e.message : t('agents.skillsLoadFailed')
  } finally {
    skillsLoading.value = false
  }
}

onMounted(() => {
  void loadSkills()
})

function toggleSkill(skill: SkillItem, target: HTMLInputElement) {
  // 已停用的技能包后端 15103 拒绝挂载：复选框禁用，这里只是防御
  if (!skill.enabled) {
    target.checked = false
    return
  }
  const on = target.checked
  if (on) {
    // 契约上限：达到上限后前端直接拦下；DOM 回写未勾选，
    // 否则浏览器已把复选框翻成勾选态而计数仍是上限，界面自相矛盾
    if (props.skillIds.length >= SKILL_MOUNT_MAX) {
      target.checked = false
      toast.error(t('agents.skillsLimitReached', { count: SKILL_MOUNT_MAX }))
      return
    }
    emit('update:skillIds', [...props.skillIds, skill.id])
  } else {
    emit(
      'update:skillIds',
      props.skillIds.filter((id) => id !== skill.id),
    )
  }
}

const skillLimitReached = computed(() => props.skillIds.length >= SKILL_MOUNT_MAX)

/** 勾选态：挂载且启用（停用项在挂载记录里保留但不可勾选，勾选展示为未选） */
function isChecked(sk: SkillItem): boolean {
  return sk.enabled && props.skillIds.includes(sk.id)
}

// ---- 新建 / 编辑表单 ----

const editor = reactive({
  open: false,
  editingId: null as string | null,
  name: '',
  content: '',
  description: '',
  /** 触发词的输入形状：逗号分隔，提交时拆开规整 */
  triggers: '',
  saving: false,
  /** 创建后服务端走了元数据回退（metadata_generated=false）：留在表单里让用户补全 */
  metaFallback: false,
})
const editorErrors = reactive<{ name?: string; content?: string; triggers?: string }>({})

/** 契约：正文 1-20000 字符（前端先拦一道，后端 15100 兜底） */
const SKILL_CONTENT_MAX_LENGTH = 20000
/** 上传文件的大小防线：2 MB（纯文本 .md 不该更大，读取前拦住异常大对象） */
const SKILL_UPLOAD_MAX_BYTES = 2 * 1024 * 1024

function openCreate() {
  editor.open = true
  editor.editingId = null
  editor.name = ''
  editor.content = ''
  editor.description = ''
  editor.triggers = ''
  editor.metaFallback = false
  clearEditorErrors()
}

async function openEdit(skillId: string) {
  clearEditorErrors()
  try {
    // 清单里的条目带全量字段，直接回填；取一次详情保证是最新内容
    const sk = await apiGetSkill(skillId)
    editor.open = true
    editor.editingId = sk.id
    editor.name = sk.name
    editor.content = sk.content
    editor.description = sk.description
    editor.triggers = sk.triggers.join(', ')
    editor.metaFallback = false
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  }
}

function closeEditor() {
  editor.open = false
}

function clearEditorErrors() {
  editorErrors.name = undefined
  editorErrors.content = undefined
  editorErrors.triggers = undefined
}

/** 触发词输入解析：逗号 / 顿号 / 分号 / 换行拆开，逐段去首尾空白、丢弃空段 */
function parseSkillTriggers(raw: string): string[] {
  return raw
    .split(/[,，、;；\n]/)
    .map((part) => part.trim())
    .filter((part) => part.length > 0)
}

function validateSkillForm(): boolean {
  clearEditorErrors()
  editorErrors.name = editor.name.trim() ? undefined : t('agents.skillNameRequired')
  const contentLen = [...editor.content.trim()].length
  editorErrors.content =
    contentLen === 0
      ? t('agents.skillContentRequired')
      : contentLen > SKILL_CONTENT_MAX_LENGTH
        ? t('agents.skillContentTooLong', { count: SKILL_CONTENT_MAX_LENGTH })
        : undefined
  const triggers = parseSkillTriggers(editor.triggers)
  const invalid =
    triggers.length > SKILL_TRIGGER_MAX_COUNT ||
    triggers.some((tw) => tw.length > SKILL_TRIGGER_MAX_LENGTH)
  editorErrors.triggers = invalid
    ? t('agents.skillTriggersInvalid', {
        count: SKILL_TRIGGER_MAX_COUNT,
        length: SKILL_TRIGGER_MAX_LENGTH,
      })
    : undefined
  return !editorErrors.name && !editorErrors.content && !editorErrors.triggers
}

// ---- 上传 .md：读文本进正文（不自动发送，不做格式校验） ----

const mdInput = ref<HTMLInputElement | null>(null)

function onPickMd() {
  mdInput.value?.click()
}

async function onMdFile(raw: File | undefined | null) {
  if (!raw) return
  // 类型白名单：只收 Markdown 与纯文本（text/* 一刀切会放行 html、csv），
  // 大小 2 MB 防线在读取之前拦（技能包正文上限 20000 字，2 MB 绰绰有余）
  const okName = /\.(md|markdown|txt)$/i.test(raw.name)
  const okMime = raw.type === 'text/markdown' || raw.type === 'text/plain'
  if (!okName && !okMime) {
    toast.error(t('agents.skillUploadOnlyMd'))
    return
  }
  if (raw.size > SKILL_UPLOAD_MAX_BYTES) {
    toast.error(t('agents.skillUploadTooLarge'))
    return
  }
  // FileReader 而不是 Blob.text()：后者在 jsdom 测试环境不可用
  //（真浏览器两者都行），读文本进正文，不做格式校验
  try {
    editor.content = await new Promise<string>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(String(reader.result ?? ''))
      reader.onerror = () => reject(reader.error ?? new Error('read failed'))
      reader.readAsText(raw)
    })
  } catch {
    toast.error(t('agents.skillUploadReadFailed'))
  }
}

// ---- 启用 / 停用：PUT 需要全量 name + content，用清单里的当前值回传 ----

async function toggleEnabled(sk: SkillItem) {
  try {
    await apiUpdateSkill(sk.id, { name: sk.name, content: sk.content, enabled: !sk.enabled })
    await loadSkills()
    // 刚停用且还在挂载清单里：从清单中剔除（界面不再显示为已勾选；
    // 后端会保留挂载记录但索引与匹配都过滤它）
    if (sk.enabled && props.skillIds.includes(sk.id)) {
      emit(
        'update:skillIds',
        props.skillIds.filter((id) => id !== sk.id),
      )
    }
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  }
}

// ---- 保存 ----

async function saveSkill() {
  if (!validateSkillForm()) return
  editor.saving = true
  try {
    const triggers = parseSkillTriggers(editor.triggers)
    // 描述与触发词留空不提交：由服务端用对话模型生成一次（创建时）
    const payload = {
      name: editor.name.trim(),
      content: editor.content,
      ...(editor.editingId || editor.description.trim()
        ? { description: editor.description.trim() }
        : {}),
      ...(editor.editingId || triggers.length > 0 ? { triggers } : {}),
    }
    const saved = editor.editingId
      ? await apiUpdateSkill(editor.editingId, payload)
      : await apiCreateSkill(payload)
    await loadSkills()
    if (editor.editingId) {
      toast.success(t('agents.skillSaved'))
      editor.open = false
    } else if (!saved.metadataGenerated) {
      // 元数据回退：留在表单里让用户补全（描述已回退为正文首段，直接回填）
      editor.editingId = saved.id
      editor.name = saved.name
      editor.content = saved.content
      editor.description = saved.description
      editor.triggers = saved.triggers.join(', ')
      editor.metaFallback = true
      toast.info(t('agents.skillMetaFallbackHint'))
    } else {
      editor.open = false
      toast.success(t('agents.skillSavedAutoMeta'))
    }
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('agents.skillSaveFailed'))
  } finally {
    editor.saving = false
  }
}

// ---- 删除（带确认；删除后从挂载清单里移除） ----

const deleting = reactive({ open: false, target: null as SkillItem | null, busy: false })

function confirmDelete(sk: SkillItem) {
  deleting.open = true
  deleting.target = sk
}

async function doDelete() {
  if (!deleting.target || deleting.busy) return
  deleting.busy = true
  try {
    await apiDeleteSkill(deleting.target.id)
    const removed = deleting.target.id
    emit(
      'update:skillIds',
      props.skillIds.filter((id) => id !== removed),
    )
    deleting.open = false
    deleting.target = null
    toast.success(t('agents.skillDeleted'))
    await loadSkills()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    deleting.busy = false
  }
}
</script>

<template>
  <div class="space-y-2" data-testid="agent-skills">
    <div class="flex items-center justify-between gap-2">
      <p class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldSkills') }}</p>
      <span class="text-12 tabular-nums text-fg-placeholder">
        {{ t('agents.skillsSelectedCount', { count: props.skillIds.length, max: SKILL_MOUNT_MAX }) }}
      </span>
    </div>

    <div v-if="skillsLoading" class="flex items-center gap-2 py-2 text-13 text-fg-secondary">
      <Spinner :size="14" />
      <span>{{ t('common.loading') }}</span>
    </div>

    <!-- 加载失败不静默成空：给出原因与重试 -->
    <div v-else-if="skillsError" class="space-y-2 py-1 text-13 text-fg-secondary">
      <p>{{ skillsError }}</p>
      <Button variant="secondary" size="sm" type="button" data-testid="skills-reload" @click="loadSkills">
        {{ t('common.retry') }}
      </Button>
    </div>

    <p v-else-if="skills.length === 0" class="py-1 text-13 text-fg-placeholder">
      {{ t('agents.skillsEmpty') }}
    </p>

    <template v-else>
      <ul class="space-y-1">
        <!-- 整行 label 可点：点击文字同勾选（与知识库区同一做法） -->
        <li v-for="sk in skills" :key="sk.id">
          <div class="flex items-start gap-1">
            <label
              class="flex min-w-0 flex-1 cursor-pointer items-start gap-2.5 rounded-control px-2 py-2.5 outline-none transition-colors duration-150 hover:bg-panel-secondary focus-within:ring-2 focus-within:ring-primary/40"
              :class="[
                sk.enabled && skillLimitReached && !props.skillIds.includes(sk.id) ? 'opacity-55' : '',
                !sk.enabled ? 'cursor-not-allowed opacity-60' : '',
              ]"
              :data-testid="`agent-skill-option-${sk.id}`"
            >
              <input
                type="checkbox"
                class="mt-0.5 size-4 shrink-0 accent-[var(--am-color-primary)]"
                :checked="isChecked(sk)"
                :disabled="!sk.enabled"
                :aria-label="sk.name"
                :data-testid="`agent-skill-checkbox-${sk.id}`"
                @change="toggleSkill(sk, $event.target as HTMLInputElement)"
              />
              <span class="min-w-0 flex-1">
                <span class="flex items-center gap-1.5">
                  <span class="min-w-0 truncate text-14 text-fg">{{ sk.name }}</span>
                  <Badge v-if="!sk.enabled" variant="neutral">
                    {{ t('agents.skillDisabledBadge') }}
                  </Badge>
                </span>
                <span
                  v-if="sk.description"
                  class="mt-0.5 line-clamp-2 block text-12 leading-4 text-fg-secondary"
                >
                  {{ sk.description }}
                </span>
              </span>
            </label>
            <span class="flex shrink-0 items-center gap-0.5 pt-1.5">
              <Button
                variant="ghost"
                size="sm"
                type="button"
                :aria-label="sk.enabled ? t('agents.skillDisable') : t('agents.skillEnable')"
                :data-testid="`agent-skill-toggle-${sk.id}`"
                @click="toggleEnabled(sk)"
              >
                {{ sk.enabled ? t('agents.skillDisable') : t('agents.skillEnable') }}
              </Button>
              <Button
                variant="ghost"
                size="sm"
                type="button"
                :aria-label="t('agents.skillEdit')"
                :data-testid="`agent-skill-edit-${sk.id}`"
                @click="openEdit(sk.id)"
              >
                <Icon name="pencil" :size="14" />
              </Button>
              <Button
                variant="ghost"
                size="sm"
                type="button"
                :aria-label="t('agents.skillDelete')"
                :data-testid="`agent-skill-delete-${sk.id}`"
                @click="confirmDelete(sk)"
              >
                <Icon name="trash" :size="14" />
              </Button>
            </span>
          </div>
        </li>
      </ul>
      <p class="text-12 text-fg-placeholder">
        {{ t('agents.skillsHint', { count: SKILL_MOUNT_MAX }) }}
      </p>
    </template>

    <Button variant="secondary" size="sm" type="button" data-testid="skill-create" @click="openCreate">
      {{ t('agents.skillCreate') }}
    </Button>

    <!-- 新建 / 编辑表单：粘贴或上传 .md；保存后元数据回退时留在表单里补全 -->
    <div
      v-if="editor.open"
      class="space-y-3 rounded-card border border-line p-4"
      data-testid="skill-editor"
    >
      <p class="text-14 font-medium text-fg">
        {{ t(editor.editingId ? 'agents.skillEdit' : 'agents.skillCreate') }}
      </p>

      <Alert v-if="editor.metaFallback" variant="warning" :title="t('agents.skillMetaFallbackHint')" />

      <div class="space-y-1.5">
        <Label for="skill-name">{{ t('agents.skillName') }}</Label>
        <Input
          id="skill-name"
          v-model="editor.name"
          :maxlength="60"
          :placeholder="t('agents.skillNamePlaceholder')"
          :invalid="Boolean(editorErrors.name)"
        />
        <p v-if="editorErrors.name" class="text-12 text-danger">{{ editorErrors.name }}</p>
      </div>

      <div class="space-y-1.5">
        <div class="flex items-center justify-between gap-2">
          <Label for="skill-content">{{ t('agents.skillContent') }}</Label>
          <Button variant="secondary" size="sm" type="button" data-testid="skill-upload-md" @click="onPickMd">
            {{ t('agents.skillUploadMd') }}
          </Button>
        </div>
        <Textarea
          id="skill-content"
          v-model="editor.content"
          :rows="8"
          show-count
          :maxlength="20000"
          :placeholder="t('agents.skillContentPlaceholder')"
          :invalid="Boolean(editorErrors.content)"
        />
        <p v-if="editorErrors.content" class="text-12 text-danger">{{ editorErrors.content }}</p>
        <input
          ref="mdInput"
          type="file"
          accept=".md,.markdown,.txt,text/markdown,text/plain"
          class="hidden"
          :aria-hidden="true"
          @change="
            (event) => {
              const target = event.target as HTMLInputElement
              void onMdFile(target.files?.[0])
              target.value = ''
            }
          "
        />
      </div>

      <div class="space-y-1.5">
        <Label for="skill-description">{{ t('agents.skillDescription') }}</Label>
        <Input
          id="skill-description"
          v-model="editor.description"
          :maxlength="200"
          :placeholder="t('agents.skillDescription')"
        />
      </div>

      <div class="space-y-1.5">
        <Label for="skill-triggers">{{ t('agents.skillTriggers') }}</Label>
        <Input
          id="skill-triggers"
          v-model="editor.triggers"
          :placeholder="t('agents.skillTriggersPlaceholder')"
          :invalid="Boolean(editorErrors.triggers)"
        />
        <p v-if="editorErrors.triggers" class="text-12 text-danger">{{ editorErrors.triggers }}</p>
      </div>

      <div class="flex justify-end gap-2">
        <Button variant="ghost" size="sm" type="button" @click="closeEditor">
          {{ t('common.cancel') }}
        </Button>
        <Button size="sm" type="button" :loading="editor.saving" data-testid="skill-save" @click="saveSkill">
          {{ t('agents.skillSave') }}
        </Button>
      </div>
    </div>

    <!-- 删除确认：删除会从所有智能体上取消挂载 -->
    <Dialog
      :open="deleting.open"
      :title="t('agents.skillDelete')"
      :description="t('agents.skillDeleteConfirm', { name: deleting.target?.name ?? '' })"
      @update:open="(v) => (deleting.open = v)"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deleting.busy" @click="deleting.open = false">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleting.busy" data-testid="skill-delete-confirm" @click="doDelete">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
