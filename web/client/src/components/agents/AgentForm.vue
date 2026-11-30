<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import {
  Alert,
  Badge,
  Button,
  Checkbox,
  Input,
  Label,
  Select,
  Slider,
  Spinner,
  Switch,
  Textarea,
} from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import AgentAvatar from '@/components/agents/AgentAvatar.vue'
import AgentAvatarGenerateDialog from '@/components/agents/AgentAvatarGenerateDialog.vue'
import AgentSkillsPanel from '@/components/agents/AgentSkillsPanel.vue'
import { ApiError } from '@/api/client'
import { apiUploadFile } from '@/api/files'
import { apiCreateAgent, apiUpdateAgent, type Agent, type AgentReplyTone } from '@/api/agents'
import type { MemoryScope } from '@/api/memory'
import { apiListKnowledgeBases, type KnowledgeBase } from '@/api/knowledge'
import { apiGetAgentSkills, apiPutAgentSkills, type SkillItem } from '@/api/skills'
import { parsePromptPlaceholders } from '@/lib/agents/variables'
import { isSupportedImage, prepareSquareAvatar } from '@/lib/chat/image'
import {
  BUILTIN_TOOLS,
  DEFAULT_ENABLED_TOOLS,
  CUSTOM_TOOL_PREFIX,
  MCP_TOOL_PREFIX,
} from '@/lib/builtin-tools'
import type { Provider } from '@/api/providers'
import { loadToolNameMaps, toolRefIssue, type ToolNameMaps, type ToolRefIssue } from '@/components/tools/toolRefs'

/**
 * 智能体表单：新建与编辑共用。
 * 渠道下拉只列具备对话能力的渠道；模型下拉列该渠道下具备对话能力的模型。
 * 没有任何对话渠道时在模型配置处给出醒目引导（引导链接由父级处理，这里只发事件）。
 * 「能力」分区（C5）：挂载知识库多选、记忆开关、子 agent 开关。
 */
const props = defineProps<{
  /** null 表示新建 */
  agent: Agent | null
  /** 已过滤出具备 chat 能力的渠道 */
  chatProviders: Provider[]
}>()

const emit = defineEmits<{
  saved: [Agent]
  /** 用户被引导去配置服务渠道 */
  'need-provider': []
}>()

const { t } = useI18n()

/** 契约：knowledge_base_ids 最多 20 个 */
const MAX_KNOWLEDGE_BASES = 20

/** 语气下拉里「跟随我的设置」的哨兵值（reka-ui 的选项不接受空串 value） */
const TONE_SELECT_FOLLOW = 'follow'

const form = reactive({
  name: '',
  description: '',
  avatarFileId: undefined as string | null | undefined,
  systemPrompt: '',
  providerId: '',
  modelId: '',
  temperature: 0.7,
  topP: 1,
  maxOutputTokens: 4096,
  greeting: '',
  suggestedQuestions: [] as string[],
  // 新建时默认勾选内置工具（按张计费的 image_generation 除外）；编辑时由 props.agent 覆盖
  enabledTools: [...DEFAULT_ENABLED_TOOLS] as string[],
  knowledgeBaseIds: [] as string[],
  /** 挂载的技能包 ID 清单（顺序即挂载顺序）；新建智能体保存成功后才回传给后端 */
  skillIds: [] as string[],
  memoryEnabled: true,
  memoryScope: 'global' as MemoryScope,
  /** 回复语气：null = 跟随用户偏好（用户设置里配置的默认语气） */
  tone: null as AgentReplyTone | null,
  toneCustom: '',
  allowSubagent: false,
})

const errors = reactive<{
  name?: string
  provider?: string
  model?: string
  maxTokens?: string
  kbLimit?: string
  toneCustom?: string
  form?: string
}>({})

// ---- 头像（C1）：选图或拖入，居中裁方、压到 2 MB，以 avatar 用途上传 ----
const avatarInput = ref<HTMLInputElement | null>(null)
const previewUrl = ref<string | null>(null)
const uploadingAvatar = ref(false)

/** 预览优先级：新选的本地文件 > 服务端临时地址 > 无（回退首字由 AgentAvatar 处理） */
const hasAvatarPreview = computed(() => Boolean(previewUrl.value))

const saving = ref(false)
const editing = computed(() => props.agent !== null && !props.agent.isBuiltin)

watch(
  () => props.agent,
  (agent) => {
    if (!agent) return
    form.name = agent.name
    form.description = agent.description
    form.avatarFileId = agent.avatarFileId ?? null
    previewUrl.value = agent.avatarUrl ?? null
    form.systemPrompt = agent.systemPrompt
    form.providerId = agent.modelConfig.providerId
    form.modelId = agent.modelConfig.modelId
    form.temperature = agent.modelConfig.temperature
    form.topP = agent.modelConfig.topP
    form.maxOutputTokens = agent.modelConfig.maxOutputTokens
    form.greeting = agent.greeting
    form.suggestedQuestions = [...agent.suggestedQuestions]
    form.enabledTools = [...agent.enabledTools]
    form.knowledgeBaseIds = [...agent.knowledgeBaseIds]
    form.memoryEnabled = agent.memoryEnabled
    form.memoryScope = agent.memoryScope
    // tone 为空 / null 都表示「跟随我的设置」
    form.tone = agent.tone ?? null
    form.toneCustom = agent.toneCustom
    form.allowSubagent = agent.allowSubagent
    // 编辑回显挂载的技能包（独立接口，Agent DTO 不带）；新建从空清单开始
    void loadMountedSkills(agent.id)
  },
  { immediate: true },
)

/** 编辑回显：智能体当前挂载的技能包 ID 清单；失败不拦表单（保存时后端校验） */
const loadMountedSnapshot = ref('')
async function loadMountedSkills(agentId: string) {
  try {
    form.skillIds = await apiGetAgentSkills(agentId)
    loadMountedSnapshot.value = form.skillIds.join(',')
  } catch {
    form.skillIds = []
  }
}

// ---- 技能包挂载的持久化 ----

/** 面板加载到的技能包清单：PUT 前据它剔除已停用的 ID（后端 15103 拒绝挂停用项） */
const knownSkills = ref<SkillItem[]>([])

function onSkillsLoaded(list: SkillItem[]) {
  knownSkills.value = list
}

/**
 * PUT 前剔除已停用的技能包 ID：面板里停用项复选框已禁用，但「挂载后才停用」
 * 的 ID 会随编辑回显进入清单——整单 15103 会卡死保存，先剔除并提示。
 */
function mountIdsForSave(): string[] {
  const disabled = form.skillIds.filter((id) => {
    const sk = knownSkills.value.find((s) => s.id === id)
    return sk ? !sk.enabled : false
  })
  if (disabled.length > 0) {
    toast.info(t('agents.skillsDisabledDropped', { count: disabled.length }))
  }
  return form.skillIds.filter((id) => !disabled.includes(id))
}

/**
 * 新建路径专用的「智能体已创建、挂载还没存上」标记：挂载 PUT 失败时留在
 * 表单里，重试只补挂载请求，避免再次 apiCreateAgent 造出重复智能体。
 * 编辑路径没有重复创建问题，不设这个标记——重试照常再走一次更新 + 挂载，
 * 用户失败后做的其它修改不会丢。
 */
const createdPendingMounts = ref<Agent | null>(null)

async function persistSkillMounts(agent: Agent, ids: string[]): Promise<boolean> {
  try {
    await apiPutAgentSkills(agent.id, ids)
    loadMountedSnapshot.value = ids.join(',')
    return true
  } catch (e) {
    // 挂载保存失败不能吞掉已保存的智能体，也不能照常跳详情：留在表单里
    // 显示原因；新建路径记住已创建的智能体供重试补挂载
    errors.form = e instanceof ApiError ? e.message : t('common.error')
    if (props.agent === null) {
      createdPendingMounts.value = agent
    }
    return false
  }
}

// ---- 提示词变量（C2）：本地解析，语法与后端一致，实时回显 ----
const parsedPlaceholders = computed(() => parsePromptPlaceholders(form.systemPrompt))
const promptVariables = computed(() => parsedPlaceholders.value.variables)
const invalidPlaceholders = computed(() => parsedPlaceholders.value.invalid)

function onPickAvatar() {
  avatarInput.value?.click()
}

async function onAvatarFile(raw: File | undefined | null) {
  if (!raw) return
  if (!isSupportedImage(raw)) {
    toast.error(t('agents.avatarImageOnly'))
    return
  }
  uploadingAvatar.value = true
  try {
    const prepared = await prepareSquareAvatar(raw)
    const meta = await apiUploadFile(prepared.file, 'avatar')
    form.avatarFileId = meta.id
    previewUrl.value = URL.createObjectURL(raw)
    // 预览用本地对象地址（比预签名地址更快），保存后由服务端地址接管
  } catch (error) {
    toast.error(error instanceof Error ? error.message : t('agents.avatarUploadFailed'))
  } finally {
    uploadingAvatar.value = false
  }
}

function onAvatarDrop(event: DragEvent) {
  const file = event.dataTransfer?.files?.[0]
  if (file) void onAvatarFile(file)
}

function clearAvatar() {
  form.avatarFileId = null
  if (previewUrl.value && previewUrl.value.startsWith('blob:'))
    URL.revokeObjectURL(previewUrl.value)
  previewUrl.value = null
  themeOverride.value = undefined
}

// ---- 用 AI 生成头像（智能体形象）----

const generateOpen = ref(false)
/**
 * 生成成功后的主题色承接：接口返回的 theme_color 跟随新头像，而 props.agent
 * 要等父级（编辑页）刷新才更新，这里先用本地值让预览描边立即跟上。
 * undefined = 未覆盖，跟随已保存智能体的主题色。
 */
const themeOverride = ref<string | null | undefined>(undefined)

/** 头像预览的主题色：生成成功后立即跟随新头像，其余时候用已保存智能体的值 */
const formThemeColor = computed(() =>
  themeOverride.value !== undefined ? themeOverride.value : (props.agent?.themeColor ?? null),
)

/** 200：头像已生成并换上——本地预览立即更新（新地址 + 新主题色） */
function onAvatarGenerated(agent: Agent) {
  form.avatarFileId = agent.avatarFileId
  if (previewUrl.value && previewUrl.value.startsWith('blob:'))
    URL.revokeObjectURL(previewUrl.value)
  previewUrl.value = agent.avatarUrl
  themeOverride.value = agent.themeColor
  toast.success(t('agents.avatarGenerateReady'))
}

/** 202：后台还在生成，结果由 agent.updated 事件送达后经编辑页调 refreshAvatar 刷新 */
function onAvatarGenerationPending() {
  toast.info(t('agents.avatarGeneratePending'))
}

/**
 * 供编辑页在收到 agent.updated 事件后就地刷新头像与主题色：只动头像相关的
 * 本地状态，不替换 props.agent 引用（表单的整份回显 watch 会冲掉用户未保存
 * 的其它修改）。
 */
function refreshAvatar(agent: Agent) {
  form.avatarFileId = agent.avatarFileId
  if (previewUrl.value && previewUrl.value.startsWith('blob:'))
    URL.revokeObjectURL(previewUrl.value)
  previewUrl.value = agent.avatarUrl
  themeOverride.value = agent.themeColor
}

defineExpose({ refreshAvatar })

/** 当前渠道下具备对话能力的模型 */
const chatModels = computed(() => {
  const provider = props.chatProviders.find((p) => p.id === form.providerId)
  if (!provider) return []
  return provider.models.filter((m) => m.capabilities.includes('chat'))
})

const providerOptions = computed(() =>
  props.chatProviders.map((p) => ({ value: p.id, label: p.name })),
)

/** 智能体绑定的渠道不在可用列表里：多半是后来被停用（列表只列启用的），
 * 也可能已删除。不提示的话用户只看到模型下拉莫名变空 */
const selectedProviderUnavailable = computed(
  () => Boolean(form.providerId) && !props.chatProviders.some((p) => p.id === form.providerId),
)

function onProviderChange(value: string) {
  form.providerId = value
  // 换渠道后模型要重选：默认选第一个对话模型
  const provider = props.chatProviders.find((p) => p.id === value)
  const firstChatModel = provider?.models.find((m) => m.capabilities.includes('chat'))
  form.modelId = firstChatModel?.modelId ?? ''
}

function toggleTool(tool: string, on: boolean) {
  form.enabledTools = on
    ? [...form.enabledTools, tool]
    : form.enabledTools.filter((tool2) => tool2 !== tool)
}

// ---- 工具选择（F8/F9）：内置 + 我的自定义工具 + MCP 工具 ----

/** 工具与 MCP 服务器清单：勾选项来源，也是判断引用是否已失效的依据 */
const toolMaps = ref<ToolNameMaps | null>(null)
const toolMapsLoading = ref(true)
const toolMapsError = ref<string | null>(null)

async function loadToolMaps() {
  toolMapsLoading.value = true
  toolMapsError.value = null
  try {
    toolMaps.value = await loadToolNameMaps()
  } catch (e) {
    // 失败不静默成「全部已失效」：清掉映射并给出原因与重试
    toolMaps.value = null
    toolMapsError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    toolMapsLoading.value = false
  }
}

const customTools = computed(() => [...(toolMaps.value?.custom.values() ?? [])])
const mcpServers = computed(() => [...(toolMaps.value?.mcp.values() ?? [])])

/** custom:<工具ID> 引用值 */
function customRef(toolId: string): string {
  return `${CUSTOM_TOOL_PREFIX}${toolId}`
}

/** mcp:<服务器ID>:<工具名> 引用值 */
function mcpRef(serverId: string, toolName: string): string {
  return `${MCP_TOOL_PREFIX}${serverId}:${toolName}`
}

/**
 * enabledTools 里需要用户留意的引用：失效的 custom:/mcp:（对应工具或服务器
 * 已删除、服务器不再提供该工具）与不在内置清单里的未知裸名（后端新版本先行
 * 下发）。判定统一走 toolRefIssue：加载中或失败时不下「已失效」的结论（未知
 * 裸名不依赖清单，随时可判）。不自动剔除，展示后由用户决定移除与否。
 */
const problemToolRefs = computed<{ value: string; issue: ToolRefIssue }[]>(() => {
  if (toolMapsLoading.value) return []
  return form.enabledTools.flatMap((value) => {
    const issue = toolRefIssue(value, toolMaps.value, toolMapsError.value !== null)
    return issue ? [{ value, issue }] : []
  })
})

function removeStaleRef(value: string) {
  form.enabledTools = form.enabledTools.filter((item) => item !== value)
}

// ---- 能力（C5）：挂载知识库多选 + 记忆/子 agent 开关 ----

const knowledgeBases = ref<KnowledgeBase[]>([])
const kbLoading = ref(false)
const kbError = ref<string | null>(null)

const KB_PAGE_SIZE = 100
/** 分页取全的防御性封顶：异常 total 不能变成无限循环 */
const KB_MAX_PAGES = 10

/** 契约只允许挂载自己的或可见性为 shared 的知识库：scope=all 已由服务端过滤 */
async function loadKnowledgeBases() {
  kbLoading.value = true
  kbError.value = null
  try {
    // 按 total 续页取全：只取第 1 页会漏掉分页后面的库（默认排序靠后的看不到也挂不了）
    const first = await apiListKnowledgeBases({ scope: 'all', page: 1, pageSize: KB_PAGE_SIZE })
    const list = [...first.list]
    const totalPages = Math.min(Math.ceil(first.total / KB_PAGE_SIZE), KB_MAX_PAGES)
    for (let page = 2; page <= totalPages; page += 1) {
      const next = await apiListKnowledgeBases({ scope: 'all', page, pageSize: KB_PAGE_SIZE })
      list.push(...next.list)
    }
    knowledgeBases.value = list
  } catch (e) {
    // 失败不静默成空列表：给出原因与重试
    kbError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    kbLoading.value = false
  }
}

onMounted(() => {
  void loadKnowledgeBases()
  void loadToolMaps()
})

function toggleKnowledgeBase(kbId: string, target: HTMLInputElement) {
  const on = target.checked
  if (on) {
    // 契约上限 20：达到上限后前端直接拦下；DOM 回写未勾选，
    // 否则浏览器已把复选框翻成勾选态而计数仍是 20，界面自相矛盾
    if (form.knowledgeBaseIds.length >= MAX_KNOWLEDGE_BASES) {
      target.checked = false
      toast.error(t('agents.kbLimitReached', { count: MAX_KNOWLEDGE_BASES }))
      return
    }
    form.knowledgeBaseIds = [...form.knowledgeBaseIds, kbId]
  } else {
    form.knowledgeBaseIds = form.knowledgeBaseIds.filter((id) => id !== kbId)
  }
}

function removeKnowledgeBase(kbId: string) {
  form.knowledgeBaseIds = form.knowledgeBaseIds.filter((id) => id !== kbId)
}

/**
 * 已挂载但取回列表里没有的知识库：典型是失去访问权限（列表不再返回）。
 * 修改请求是整体替换语义、带全量 knowledge_base_ids，这些 ID 看不见就移除不了，
 * 保存会被后端 422 拒掉。只提示 + 手动移除，不自动剔除：列表被分页截断时
 * 自动剔除会误删用户的合法选择。
 */
const unavailableKnowledgeBases = computed(() =>
  form.knowledgeBaseIds.filter((id) => !knowledgeBases.value.some((kb) => kb.id === id)),
)

const kbLimitReached = computed(
  () => form.knowledgeBaseIds.length >= MAX_KNOWLEDGE_BASES,
)

/** 挂载了知识库但没启用「知识库检索」工具：智能体只能用每轮自动检索的少量资料 */
const knowledgeSearchMissing = computed(
  () => form.knowledgeBaseIds.length > 0 && !form.enabledTools.includes('knowledge_search'),
)

// ---- 语气：跟随用户偏好 / 固定语气 / 自定义 ----

/** 下拉的当前值：null（跟随用户偏好）映射成哨兵值 */
const toneSelectValue = computed(() => form.tone ?? TONE_SELECT_FOLLOW)

function onToneSelect(value: string) {
  form.tone = value === TONE_SELECT_FOLLOW ? null : (value as AgentReplyTone)
}

/** 下拉下方随取值变化的提示；内置智能体恒为跟随用户偏好 */
const toneHint = computed(() => {
  if (props.agent?.isBuiltin) return t('agents.toneBuiltinHint')
  switch (form.tone) {
    case null:
      return t('agents.toneFollowHint')
    case 'custom':
      return t('agents.toneCustomHint')
    case 'auto':
      return t('agents.toneAutoHint')
    case 'warm':
      return t('agents.toneWarmHint')
    case 'professional':
      return t('agents.toneProfessionalHint')
    case 'concise':
      return t('agents.toneConciseHint')
    case 'playful':
      return t('agents.tonePlayfulHint')
    default:
      return t('agents.toneGentleHint')
  }
})

function addQuestion() {
  form.suggestedQuestions.push('')
}

function removeQuestion(index: number) {
  form.suggestedQuestions.splice(index, 1)
}

function validate(): boolean {
  errors.name = form.name.trim() ? undefined : t('agents.errorNameRequired')
  if (props.chatProviders.length > 0) {
    errors.provider = form.providerId ? undefined : t('agents.errorProviderRequired')
    errors.model = form.modelId ? undefined : t('agents.errorModelRequired')
  } else {
    errors.provider = undefined
    errors.model = undefined
  }
  errors.maxTokens =
    Number.isInteger(form.maxOutputTokens) && form.maxOutputTokens >= 1
      ? undefined
      : t('agents.errorMaxTokens')
  if (form.knowledgeBaseIds.length > MAX_KNOWLEDGE_BASES) {
    errors.kbLimit = t('agents.kbLimitReached', { count: MAX_KNOWLEDGE_BASES })
  } else {
    errors.kbLimit = undefined
  }
  // 语气选了「自定义」就必须给描述（≤100 字由输入框 maxlength 保证）
  errors.toneCustom =
    form.tone === 'custom' && !form.toneCustom.trim()
      ? t('agents.errorToneCustomRequired')
      : undefined
  return (
    !errors.name && !errors.provider && !errors.model && !errors.maxTokens && !errors.toneCustom && !errors.kbLimit
  )
}

async function save() {
  errors.form = undefined
  if (!validate()) return
  saving.value = true
  try {
    // 新建路径的「智能体已创建、挂载还没存上」：本次重试只补挂载请求，
    // 不再重复创建（避免造出重复智能体）。编辑路径不短路——挂载失败后
    // 用户可能又改了别的字段，重试要照常先更新智能体再发挂载
    if (createdPendingMounts.value && props.agent === null) {
      if (await persistSkillMounts(createdPendingMounts.value, mountIdsForSave())) {
        const done = createdPendingMounts.value
        createdPendingMounts.value = null
        emit('saved', done)
      }
      return
    }
    const modelConfig =
      props.chatProviders.length > 0
        ? {
            providerId: form.providerId,
            modelId: form.modelId,
            temperature: form.temperature,
            topP: form.topP,
            maxOutputTokens: form.maxOutputTokens,
          }
        : undefined
    const base = {
      name: form.name.trim(),
      description: form.description.trim(),
      systemPrompt: form.systemPrompt,
      ...(modelConfig ? { modelConfig } : {}),
      greeting: form.greeting,
      suggestedQuestions: form.suggestedQuestions.map((q) => q.trim()).filter((q) => q),
      enabledTools: form.enabledTools,
      // 能力字段在新建与修改时都带上当前值：修改请求整体替换语义下，
      // 「没传」会被当成保持原值，无法表达「清空/关闭」
      knowledgeBaseIds: form.knowledgeBaseIds,
      memoryEnabled: form.memoryEnabled,
      memoryScope: form.memoryScope,
      // 「跟随」传 null；自定义传 trim 后的描述，其余语气传空串（服务端也会归一为空串）
      tone: form.tone,
      toneCustom: form.tone === 'custom' ? form.toneCustom.trim() : '',
      allowSubagent: form.allowSubagent,
    }
    const saved = props.agent
      ? await apiUpdateAgent(props.agent.id, {
          ...base,
          // 编辑：显式区分「未改（undefined）」与「清除（null）」
          ...(form.avatarFileId !== undefined ? { avatarFileId: form.avatarFileId } : {}),
        })
      : await apiCreateAgent({
          ...base,
          // 新建：选了头像才带
          ...(form.avatarFileId ? { avatarFileId: form.avatarFileId } : {}),
        })
    // 技能包挂载经独立接口整体替换（顺序即挂载顺序）：新建的智能体此刻才
    // 拿到 ID；编辑时只在「实际要 PUT 的清单」（剔除停用项后）与回显快照
    // 不同才发请求。挂载保存失败时留在表单里（显示原因），重试只补挂载
    // 请求——照常跳详情会让用户以为挂载已保存
    const idsForSave = mountIdsForSave()
    // 新建只在真的勾了技能包时才发挂载请求（空清单的 PUT 没有意义）；
    // 编辑按「剔除停用后的清单」与回显快照比较
    const mountedChanged =
      props.agent === null
        ? idsForSave.length > 0
        : idsForSave.join(',') !== loadMountedSnapshot.value
    if (!mountedChanged) {
      emit('saved', saved)
      return
    }
    if (await persistSkillMounts(saved, idsForSave)) {
      emit('saved', saved)
    }
  } catch (e) {
    errors.form = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <form class="space-y-6" novalidate @submit.prevent="save">
    <!-- 无对话渠道时的醒目引导 -->
    <Alert v-if="chatProviders.length === 0" variant="warning" :title="t('agents.noProviderTitle')">
      {{ t('agents.noProviderBody') }}
      <button
        type="button"
        class="font-medium text-link hover:underline"
        @click="emit('need-provider')"
      >
        {{ t('agents.noProviderAction') }}
      </button>
    </Alert>

    <div class="space-y-1.5">
      <Label for="agent-name">{{ t('agents.fieldName') }}</Label>
      <Input
        id="agent-name"
        v-model="form.name"
        :maxlength="64"
        :placeholder="t('agents.fieldNamePlaceholder')"
        :invalid="Boolean(errors.name)"
      />
      <p v-if="errors.name" class="text-12 text-danger">{{ errors.name }}</p>
    </div>

    <div class="space-y-1.5">
      <Label for="agent-description">{{ t('agents.fieldDescription') }}</Label>
      <Textarea
        id="agent-description"
        v-model="form.description"
        :rows="2"
        :maxlength="200"
        :placeholder="t('agents.fieldDescriptionPlaceholder')"
      />
    </div>

    <!-- 头像（C1）：选图或拖入，居中裁方、压到 2 MB，以 avatar 用途上传 -->
    <fieldset class="space-y-2" :aria-label="t('agents.fieldAvatar')">
      <legend class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldAvatar') }}</legend>
      <div
        class="flex items-center gap-4 rounded-card border border-dashed border-line p-3 transition-colors duration-150 hover:border-primary/40"
        @dragover.prevent
        @drop.prevent="onAvatarDrop($event)"
      >
        <AgentAvatar
          :name="form.name || t('agents.fieldNamePlaceholder')"
          :avatar-url="hasAvatarPreview ? previewUrl : (props.agent?.avatarUrl ?? null)"
          :theme-color="formThemeColor"
          :size="64"
        />
        <div class="min-w-0 flex-1 space-y-1">
          <div class="flex flex-wrap gap-2">
            <Button
              variant="secondary"
              size="sm"
              type="button"
              :loading="uploadingAvatar"
              @click="onPickAvatar"
            >
              <Icon name="image" :size="14" />
              {{ t('agents.avatarPick') }}
            </Button>
            <!-- 用 AI 生成：只有已保存的自建智能体可用（新建还没有 ID、内置不可改） -->
            <Button
              v-if="editing"
              variant="secondary"
              size="sm"
              type="button"
              data-testid="agent-generate-avatar"
              @click="generateOpen = true"
            >
              <Icon name="sparkles" :size="14" />
              {{ t('agents.avatarGenerate') }}
            </Button>
            <Button
              v-if="hasAvatarPreview || form.avatarFileId !== undefined"
              variant="ghost"
              size="sm"
              type="button"
              @click="clearAvatar"
            >
              {{ t('agents.avatarClear') }}
            </Button>
          </div>
          <p class="text-12 text-fg-placeholder">{{ t('agents.avatarHint') }}</p>
        </div>
        <input
          ref="avatarInput"
          type="file"
          accept="image/*"
          class="hidden"
          :aria-hidden="true"
          @change="
            (event) => {
              const target = event.target as HTMLInputElement
              void onAvatarFile(target.files?.[0])
              target.value = ''
            }
          "
        />
      </div>
    </fieldset>

    <div class="space-y-1.5">
      <Label for="agent-prompt">{{ t('agents.fieldSystemPrompt') }}</Label>
      <Textarea
        id="agent-prompt"
        v-model="form.systemPrompt"
        :rows="6"
        show-count
        :maxlength="8000"
        :placeholder="t('agents.fieldSystemPromptPlaceholder')"
      />
    </div>

    <!-- 提示词变量（C2）：实时解析回显 -->
    <div
      v-if="promptVariables.length > 0 || invalidPlaceholders.length > 0"
      class="space-y-1.5"
      data-testid="agent-variables"
    >
      <p class="text-12 font-medium text-fg-secondary">{{ t('agents.variablesTitle') }}</p>
      <div class="flex flex-wrap gap-1.5">
        <Badge v-for="variable in promptVariables" :key="variable" variant="primary">
          {{ variable }}
        </Badge>
      </div>
      <p v-if="promptVariables.length > 0" class="text-12 text-fg-placeholder">
        {{ t('agents.variablesHint') }}
      </p>
      <p v-if="invalidPlaceholders.length > 0" class="text-12 text-danger">
        {{ t('agents.variablesInvalid') }}{{ invalidPlaceholders.join('、') }}
      </p>
    </div>

    <!-- 模型配置 -->
    <fieldset
      class="space-y-4 rounded-card border border-line p-4"
      :aria-label="t('agents.modelConfig')"
    >
      <legend class="px-1 text-14 font-medium text-fg">{{ t('agents.modelConfig') }}</legend>

      <div class="grid gap-4 sm:grid-cols-2">
        <div class="space-y-1.5">
          <Label for="agent-provider">{{ t('agents.fieldProvider') }}</Label>
          <Select
            id="agent-provider"
            :model-value="form.providerId"
            :items="providerOptions"
            :placeholder="t('agents.providerPlaceholder')"
            :invalid="Boolean(errors.provider)"
            :aria-label="t('agents.fieldProvider')"
            :disabled="chatProviders.length === 0"
            @update:model-value="onProviderChange"
          />
          <p v-if="errors.provider" class="text-12 text-danger">{{ errors.provider }}</p>
          <p
            v-if="selectedProviderUnavailable"
            class="text-12 text-warning"
            data-testid="agent-provider-disabled"
          >
            {{ t('providers.disabledSelected') }}
          </p>
        </div>
        <div class="space-y-1.5">
          <Label for="agent-model">{{ t('agents.fieldModel') }}</Label>
          <Select
            id="agent-model"
            v-model="form.modelId"
            :items="chatModels.map((m) => ({ value: m.modelId, label: m.displayName }))"
            :placeholder="t('agents.modelPlaceholder')"
            :invalid="Boolean(errors.model)"
            :aria-label="t('agents.fieldModel')"
            :disabled="!form.providerId"
          />
          <p v-if="errors.model" class="text-12 text-danger">{{ errors.model }}</p>
        </div>
      </div>

      <div class="grid gap-4 sm:grid-cols-2">
        <div class="space-y-2">
          <div class="flex items-center justify-between">
            <Label>{{ t('agents.fieldTemperature') }}</Label>
            <span class="text-13 text-fg-secondary">{{ form.temperature.toFixed(1) }}</span>
          </div>
          <Slider
            v-model="form.temperature"
            :min="0"
            :max="2"
            :step="0.1"
            :aria-label="t('agents.fieldTemperature')"
          />
        </div>
        <div class="space-y-2">
          <div class="flex items-center justify-between">
            <Label>{{ t('agents.fieldTopP') }}</Label>
            <span class="text-13 text-fg-secondary">{{ form.topP.toFixed(2) }}</span>
          </div>
          <Slider
            v-model="form.topP"
            :min="0"
            :max="1"
            :step="0.05"
            :aria-label="t('agents.fieldTopP')"
          />
        </div>
      </div>

      <div class="max-w-48 space-y-1.5">
        <Label for="agent-max-tokens">{{ t('agents.fieldMaxTokens') }}</Label>
        <Input
          id="agent-max-tokens"
          :model-value="String(form.maxOutputTokens)"
          type="number"
          :min="1"
          :step="1"
          :invalid="Boolean(errors.maxTokens)"
          @update:model-value="(v) => (form.maxOutputTokens = Math.floor(Number(v) || 0))"
        />
        <p v-if="errors.maxTokens" class="text-12 text-danger">{{ errors.maxTokens }}</p>
      </div>
    </fieldset>

    <div class="space-y-1.5">
      <Label for="agent-greeting">{{ t('agents.fieldGreeting') }}</Label>
      <Textarea
        id="agent-greeting"
        v-model="form.greeting"
        :rows="2"
        :placeholder="t('agents.fieldGreetingPlaceholder')"
      />
    </div>

    <fieldset class="space-y-2" :aria-label="t('agents.fieldSuggestedQuestions')">
      <legend class="text-13 font-medium text-fg-secondary">
        {{ t('agents.fieldSuggestedQuestions') }}
      </legend>
      <div class="space-y-2">
        <div
          v-for="(_, index) in form.suggestedQuestions"
          :key="index"
          class="flex items-center gap-2"
        >
          <Input
            v-model="form.suggestedQuestions[index]"
            :maxlength="100"
            :placeholder="t('agents.questionPlaceholder')"
            :aria-label="`${t('agents.fieldSuggestedQuestions')} ${index + 1}`"
          />
          <Button
            variant="ghost"
            size="sm"
            type="button"
            :aria-label="t('agents.removeQuestion')"
            @click="removeQuestion(index)"
          >
            ×
          </Button>
        </div>
      </div>
      <Button variant="secondary" size="sm" type="button" @click="addQuestion">
        {{ t('agents.addQuestion') }}
      </Button>
    </fieldset>

    <fieldset class="space-y-3">
      <legend class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldTools') }}</legend>

      <!-- 内置工具 -->
      <div class="space-y-2" data-testid="agent-tools-builtin">
        <p class="text-12 font-medium text-fg-placeholder">{{ t('agents.toolsBuiltinGroup') }}</p>
        <div class="grid gap-2 sm:grid-cols-2">
          <Checkbox
            v-for="tool in BUILTIN_TOOLS"
            :key="tool"
            :model-value="form.enabledTools.includes(tool)"
            :label="t(`agents.tool.${tool}`)"
            :data-testid="`agent-tool-builtin-${tool}`"
            @update:model-value="toggleTool(tool, $event)"
          />
        </div>
      </div>

      <!-- 清单加载态：自定义与 MCP 两组共用一个加载/失败状态与重试入口 -->
      <div
        v-if="toolMapsLoading"
        class="flex items-center gap-2 py-1 text-13 text-fg-secondary"
        data-testid="agent-tools-loading"
      >
        <Spinner :size="14" />
        <span>{{ t('common.loading') }}</span>
      </div>
      <div v-else-if="toolMapsError" class="space-y-1 py-1 text-13 text-fg-secondary">
        <p>{{ toolMapsError }}</p>
        <Button variant="secondary" size="sm" type="button" data-testid="agent-tools-reload" @click="loadToolMaps">
          {{ t('common.retry') }}
        </Button>
      </div>
      <template v-else>
        <!-- 我的自定义工具 -->
        <div class="space-y-2" data-testid="agent-tools-custom">
          <p class="text-12 font-medium text-fg-placeholder">{{ t('agents.toolsCustomGroup') }}</p>
          <p v-if="customTools.length === 0" class="py-1 text-13 text-fg-placeholder">
            {{ t('agents.toolsCustomEmpty') }}
          </p>
          <div v-else class="grid gap-2 sm:grid-cols-2">
            <Checkbox
              v-for="tool in customTools"
              :key="tool.id"
              :model-value="form.enabledTools.includes(customRef(tool.id))"
              :label="tool.displayName"
              :data-testid="`agent-tool-custom-${tool.id}`"
              @update:model-value="toggleTool(customRef(tool.id), $event)"
            />
          </div>
        </div>

        <!-- MCP 工具：按服务器分组，值 mcp:<服务器ID>:<工具名> -->
        <div class="space-y-2" data-testid="agent-tools-mcp">
          <p class="text-12 font-medium text-fg-placeholder">{{ t('agents.toolsMcpGroup') }}</p>
          <p v-if="mcpServers.length === 0" class="py-1 text-13 text-fg-placeholder">
            {{ t('agents.toolsMcpEmpty') }}
          </p>
          <div v-for="server in mcpServers" :key="server.id" class="space-y-1.5" :data-testid="`agent-tools-mcp-${server.id}`">
            <p class="text-13 text-fg-secondary">{{ server.name }}</p>
            <p v-if="server.tools.length === 0" class="text-12 text-fg-placeholder">
              {{ t('agents.toolsMcpServerEmpty') }}
            </p>
            <div class="grid gap-2 sm:grid-cols-2">
              <Checkbox
                v-for="tool in server.tools"
                :key="tool.name"
                :model-value="form.enabledTools.includes(mcpRef(server.id, tool.name))"
                :label="`${server.name} / ${tool.name}`"
                :data-testid="`agent-tool-mcp-${server.id}-${tool.name}`"
                @update:model-value="toggleTool(mcpRef(server.id, tool.name), $event)"
              />
            </div>
          </div>
        </div>
      </template>

      <!-- 已失效 / 未知的引用：可见、可手动移除，不自动剔除 -->
      <ul
        v-if="!toolMapsLoading && problemToolRefs.length > 0"
        class="space-y-1"
        data-testid="agent-tools-stale"
      >
        <li
          v-for="{ value, issue } in problemToolRefs"
          :key="value"
          class="flex items-center justify-between gap-2 rounded-control border border-dashed border-line px-2 py-2.5"
          :data-testid="`agent-tool-stale-${value}`"
        >
          <span class="flex min-w-0 items-center gap-1.5">
            <span class="min-w-0 truncate text-13 text-fg-secondary">{{ value }}</span>
            <Badge variant="neutral">
              {{ issue === 'unknown' ? t('agents.toolUnknownBadge') : t('agents.toolStaleBadge') }}
            </Badge>
          </span>
          <Button
            variant="ghost"
            size="sm"
            type="button"
            :aria-label="t('agents.toolRemoveStale')"
            :data-testid="`agent-tool-remove-${value}`"
            @click="removeStaleRef(value)"
          >
            <Icon name="trash" :size="14" />
          </Button>
        </li>
      </ul>
    </fieldset>

    <!-- 能力（C5）：挂载知识库、记忆、子 agent -->
    <fieldset class="space-y-4 rounded-card border border-line p-4" :aria-label="t('agents.fieldCapabilities')">
      <legend class="px-1 text-14 font-medium text-fg">{{ t('agents.fieldCapabilities') }}</legend>

      <!-- 挂载的知识库 -->
      <div class="space-y-2" data-testid="agent-knowledge-bases">
        <div class="flex items-center justify-between gap-2">
          <p class="text-13 font-medium text-fg-secondary">{{ t('agents.fieldKnowledgeBases') }}</p>
          <span class="text-12 tabular-nums text-fg-placeholder">
            {{ t('agents.kbSelectedCount', { count: form.knowledgeBaseIds.length, max: 20 }) }}
          </span>
        </div>

        <div v-if="kbLoading" class="flex items-center gap-2 py-2 text-13 text-fg-secondary">
          <Spinner :size="14" />
          <span>{{ t('common.loading') }}</span>
        </div>

        <!-- 加载失败不静默成空：给出原因与重试 -->
        <div v-else-if="kbError" class="space-y-2 py-1 text-13 text-fg-secondary">
          <p>{{ kbError }}</p>
          <Button variant="secondary" size="sm" type="button" data-testid="kb-reload" @click="loadKnowledgeBases">
            {{ t('common.retry') }}
          </Button>
        </div>

        <p v-else-if="knowledgeBases.length === 0" class="py-1 text-13 text-fg-placeholder">
          {{ t('agents.kbEmpty') }}
        </p>

        <template v-else>
          <ul class="space-y-1">
            <!-- 整行 label 可点：点击文字同勾选（与原生 checkbox 同路径） -->
            <li v-for="kb in knowledgeBases" :key="kb.id">
              <label
                class="flex cursor-pointer items-start gap-2.5 rounded-control px-2 py-2.5 outline-none transition-colors duration-150 hover:bg-panel-secondary focus-within:ring-2 focus-within:ring-primary/40"
                :class="kbLimitReached && !form.knowledgeBaseIds.includes(kb.id) ? 'opacity-55' : ''"
                :data-testid="`agent-kb-option-${kb.id}`"
              >
                <input
                  type="checkbox"
                  class="mt-0.5 size-4 shrink-0 accent-[var(--am-color-primary)]"
                  :checked="form.knowledgeBaseIds.includes(kb.id)"
                  :aria-label="kb.name"
                  @change="toggleKnowledgeBase(kb.id, $event.target as HTMLInputElement)"
                />
                <span class="min-w-0 flex-1">
                  <span class="flex items-center gap-1.5">
                    <span class="min-w-0 truncate text-14 text-fg">{{ kb.name }}</span>
                    <Badge v-if="!kb.isOwner" variant="neutral">
                      {{ t('agents.kbSharedBadge') }}
                    </Badge>
                  </span>
                  <span
                    v-if="kb.description"
                    class="mt-0.5 line-clamp-2 block text-12 leading-4 text-fg-secondary"
                  >
                    {{ kb.description }}
                  </span>
                </span>
              </label>
            </li>
          </ul>
          <p class="text-12 text-fg-placeholder">{{ t('agents.kbHint', { count: 20 }) }}</p>
        </template>

        <!-- 已挂载但列表里没有的知识库（如失去访问权限）：可见、可手动移除，不自动剔除 -->
        <ul
          v-if="!kbLoading && unavailableKnowledgeBases.length > 0"
          class="space-y-1"
          data-testid="agent-kb-unavailable"
        >
          <li
            v-for="id in unavailableKnowledgeBases"
            :key="id"
            class="flex items-center justify-between gap-2 rounded-control border border-dashed border-line px-2 py-2.5"
            :data-testid="`agent-kb-unavailable-${id}`"
          >
            <span class="min-w-0 flex-1">
              <span class="flex items-center gap-1.5">
                <span class="min-w-0 truncate text-14 text-fg-secondary">{{ id }}</span>
                <Badge variant="neutral">{{ t('agents.kbUnavailableBadge') }}</Badge>
              </span>
              <span class="mt-0.5 block text-12 leading-4 text-fg-placeholder">
                {{ t('agents.kbUnavailableHint') }}
              </span>
            </span>
            <Button
              variant="ghost"
              size="sm"
              type="button"
              :aria-label="t('agents.kbRemoveUnavailable')"
              :data-testid="`agent-kb-remove-${id}`"
              @click="removeKnowledgeBase(id)"
            >
              <Icon name="trash" :size="14" />
            </Button>
          </li>
        </ul>
        <p v-if="errors.kbLimit" class="text-12 text-danger">{{ errors.kbLimit }}</p>
        <!-- 挂载了知识库但没启用知识库检索工具时的提醒 -->
        <p
          v-if="knowledgeSearchMissing"
          class="text-12 text-warning"
          data-testid="kb-search-tool-hint"
        >
          {{ t('agents.kbSearchToolHint') }}
        </p>
      </div>

      <!-- 技能包：勾选挂载 + 新建 / 编辑 / 删除（面板自管清单与表单） -->
      <AgentSkillsPanel v-model:skill-ids="form.skillIds" @update:skills="onSkillsLoaded" />

      <!-- 启用记忆 -->
      <div class="flex items-start justify-between gap-4">
        <span class="min-w-0">
          <Label for="agent-memory">{{ t('agents.fieldMemoryEnabled') }}</Label>
          <p class="mt-0.5 text-12 leading-4 text-fg-secondary">{{ t('agents.memoryEnabledHint') }}</p>
        </span>
        <Switch
          id="agent-memory"
          :model-value="form.memoryEnabled"
          data-testid="agent-memory-switch"
          @update:checked="form.memoryEnabled = $event"
        />
      </div>

      <!-- 记忆范围：全局池共享 / 独立池私有；内置智能体恒为 global，只读展示 -->
      <div class="space-y-1.5" data-testid="agent-memory-scope">
        <Label for="agent-memory-scope">{{ t('agents.fieldMemoryScope') }}</Label>
        <Select
          id="agent-memory-scope"
          :model-value="form.memoryScope"
          :items="[
            { value: 'global', label: t('agents.memoryScopeGlobal') },
            { value: 'isolated', label: t('agents.memoryScopeIsolated') },
          ]"
          :disabled="Boolean(props.agent?.isBuiltin)"
          :aria-label="t('agents.fieldMemoryScope')"
          data-testid="agent-memory-scope-select"
          @update:model-value="(v) => (form.memoryScope = v as MemoryScope)"
        />
        <p class="text-12 leading-4 text-fg-secondary">
          {{
            props.agent?.isBuiltin
              ? t('agents.memoryScopeBuiltinHint')
              : form.memoryScope === 'isolated'
                ? t('agents.memoryScopeIsolatedHint')
                : t('agents.memoryScopeGlobalHint')
          }}
        </p>
      </div>

      <!-- 语气：跟随用户偏好 / 固定语气 / 自定义；内置智能体恒为跟随，只读展示 -->
      <div class="space-y-1.5" data-testid="agent-tone">
        <Label for="agent-tone">{{ t('agents.fieldTone') }}</Label>
        <Select
          id="agent-tone"
          :model-value="toneSelectValue"
          :items="[
            { value: 'follow', label: t('agents.toneFollow') },
            { value: 'auto', label: t('agents.toneAuto') },
            { value: 'warm', label: t('agents.toneWarm') },
            { value: 'professional', label: t('agents.toneProfessional') },
            { value: 'concise', label: t('agents.toneConcise') },
            { value: 'playful', label: t('agents.tonePlayful') },
            { value: 'gentle', label: t('agents.toneGentle') },
            { value: 'custom', label: t('agents.toneCustom') },
          ]"
          :disabled="Boolean(props.agent?.isBuiltin)"
          :aria-label="t('agents.fieldTone')"
          data-testid="agent-tone-select"
          @update:model-value="onToneSelect"
        />
        <p class="text-12 leading-4 text-fg-secondary">{{ toneHint }}</p>
      </div>

      <!-- 自定义语气描述：只在选中「自定义」时出现（≤100 字，必填） -->
      <div
        v-if="form.tone === 'custom'"
        class="space-y-1.5"
        data-testid="agent-tone-custom"
      >
        <Label for="agent-tone-custom">{{ t('agents.toneCustomLabel') }}</Label>
        <Input
          id="agent-tone-custom"
          v-model="form.toneCustom"
          :maxlength="100"
          :placeholder="t('agents.toneCustomPlaceholder')"
          :invalid="Boolean(errors.toneCustom)"
        />
        <p v-if="errors.toneCustom" class="text-12 text-danger">{{ errors.toneCustom }}</p>
      </div>

      <!-- 允许派发子 agent -->
      <div class="flex items-start justify-between gap-4">
        <span class="min-w-0">
          <Label for="agent-subagent">{{ t('agents.fieldAllowSubagent') }}</Label>
          <p class="mt-0.5 text-12 leading-4 text-fg-secondary">{{ t('agents.allowSubagentHint') }}</p>
        </span>
        <Switch
          id="agent-subagent"
          :model-value="form.allowSubagent"
          data-testid="agent-subagent-switch"
          @update:checked="form.allowSubagent = $event"
        />
      </div>
    </fieldset>

    <Alert v-if="errors.form" variant="danger" :title="errors.form" />

    <div class="flex justify-end gap-2">
      <Button type="submit" :loading="saving">
        {{ t(editing ? 'common.save' : 'agents.create') }}
      </Button>
    </div>

    <!-- 用 AI 生成头像：对话框内完成描述输入与结果处理（200 就地更新 / 202 等事件） -->
    <AgentAvatarGenerateDialog
      :open="generateOpen"
      :agent-id="props.agent?.id ?? null"
      @update:open="generateOpen = $event"
      @ready="onAvatarGenerated"
      @pending="onAvatarGenerationPending"
    />
  </form>
</template>
