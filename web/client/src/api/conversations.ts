/**
 * 会话与消息接口（conversations 组，含 E1–E6：删除消息、批量删除、
 * 文件夹、会话内切换智能体、edit_of 编辑重发、消息 rating）。
 *
 * 传输对象一律转成驼峰的客户端模型；分页遵循统一信封
 * { code, message, data }，本层直接返回 data。
 */
import { apiDelete, apiGet, apiPatch, apiPost, apiPut, apiRequest } from './client'
import { downloadBlob, parseDownloadFilename } from '@/lib/download'
import type { components } from './schema'

type ConversationDto = components['schemas']['Conversation']
type MessageDto = components['schemas']['Message']
type FolderDto = components['schemas']['Folder']

/** 文件夹（E3，snake_case 原样透传给列表 UI） */
export type Folder = FolderDto
type CitationDto = components['schemas']['Citation']
type AttachmentDto = components['schemas']['Attachment']
type ToolCallRecordDto = components['schemas']['ToolCallRecord']

export type MessageRole = 'user' | 'assistant'
export type MessageStatus = 'generating' | 'completed' | 'stopped' | 'failed'
export type FeedbackRating = 'like' | 'dislike' | 'none'

/** 消息来源（T1 主动消息）：chat 普通对话，其余为系统侧主动投递 */
export type MessageOrigin = MessageDto['origin']
/** 提醒卡片建议动作（契约 ReminderCard.actions） */
export type ReminderAction = 'complete' | 'snooze_1h' | 'snooze_tomorrow'

/**
 * 到期提醒卡片（message.card.type == "reminder"）：按钮动作走待办接口。
 * 契约的 card 按 type 开放，客户端目前结构化 reminder、automation_run、
 * task 与 task_confirm；其余（含未知 type）在映射层降级为 null，消息按
 * 纯文本展示。
 */
export interface ReminderCardData {
  type: 'reminder'
  /** 关联的待办任务 ID（完成 / 推迟动作的目标） */
  taskId: string
  title: string
  /** 原定时间；未设置为 null */
  dueAt: string | null
  /** 是否重复提醒 */
  repeat: boolean
  /** 是否为错过的提醒（超过 10 分钟才补发） */
  missed: boolean
  /** 后端建议显示的动作清单 */
  actions: ReminderAction[]
}

/** 自动化运行卡片建议展示的运行状态（与 automations.status.* 文案一一对应） */
export type AutomationRunCardStatus = 'success' | 'failed' | 'timeout'

/**
 * 自动化运行结果卡片（message.card.type == "automation_run"，origin=automation）：
 * 随 message.appended 的自动化结果消息出现，气泡下方展示名称、状态与
 * 「查看运行记录」入口。status 是开放字符串：未知取值原样透传展示。
 */
export interface AutomationRunCardData {
  type: 'automation_run'
  automationId: string
  runId: string
  status: string
  automationName: string
}

/** 任务汇报卡片（message.card.type == "task"，origin=task）：点击进入任务详情 */
export interface AgentTaskCardData {
  type: 'task'
  taskId: string
  /** 任务终态（契约 AgentTaskCard.status）；实时状态可被 agent_task.progress 覆盖 */
  status: 'completed' | 'failed' | 'timeout'
  /** 任务目标的前 20 字 */
  title: string
}

/** 子 agent 确认卡片建议按钮（契约 AgentTaskConfirmCard.actions） */
export type AgentTaskConfirmAction = 'approve' | 'reject'

/** 确认结果回写（契约 AgentTaskConfirmCard.resolution）：approved / rejected / expired */
export type AgentTaskConfirmResolution = NonNullable<
  components['schemas']['AgentTaskConfirmCard']['resolution']
>

function isAgentTaskConfirmResolution(value: unknown): value is AgentTaskConfirmResolution {
  return (
    value === 'approved' || value === 'rejected' || value === 'expired'
  )
}

/**
 * 子 agent 敏感操作确认卡片（message.card.type == "task_confirm"，origin=task）：
 * 任务因等待敏感操作确认而暂停时出现在发起对话里。批准 / 拒绝走对话模块
 * 既有的确认接口，**用的是卡片里的 conversation_id**（待确认调用所在的
 * 无头会话，不是消息所在的发起对话）；批准后任务自动续跑。回答成功与
 * 超时兜底后，后端会把 resolution 回写到消息（actions 置空）并广播
 * message.updated——卡片状态以此为准，整卡只读。
 */
export interface AgentTaskConfirmCardData {
  type: 'task_confirm'
  taskId: string
  /** 待确认调用所在的无头会话 ID（确认接口的路径参数） */
  conversationId: string
  /** 待确认的工具调用 ID（确认接口的路径参数） */
  callId: string
  toolName: string
  /** 待确认操作的摘要（截断到 200 字）；没有为 null */
  summary: string | null
  /**
   * 后端建议显示的动作清单；已回答 / 超时兜底后为空数组（卡片只读）。
   * 契约未带该字段（旧快照）时按 ['approve', 'reject'] 兜底
   */
  actions: AgentTaskConfirmAction[]
  /** 确认结果回写；未回答为 null。非空时卡片只读，展示以此为准 */
  resolution: AgentTaskConfirmResolution | null
}

/** 消息卡片的客户端形态（契约按 type 开放） */
export type MessageCardData =
  | ReminderCardData
  | AutomationRunCardData
  | AgentTaskCardData
  | AgentTaskConfirmCardData

export interface AgentBrief {
  id: string
  name: string
  avatarFileId: string | null
  /** 预签名临时展示地址（约 10 分钟有效），重新拉取列表即刷新 */
  avatarUrl: string | null
  /**
   * 主题色（#rrggbb 小写，跟随头像、服务端提取；内置智能体为预设固定色），
   * 未设置头像或提取失败时为 null。前端不校验生成，只消费（脏值按无色处理）
   */
  themeColor: string | null
}

/** 滚动摘要状态：超出 token 预算的早期历史被压缩为摘要后记录覆盖范围 */
export interface RollingSummaryState {
  hasSummary: boolean
  /** 已被摘要覆盖的消息条数（从会话最早的消息起算） */
  summarizedMessageCount: number
}

export interface Conversation {
  id: string
  agentId: string
  agent: AgentBrief
  title: string
  pinned: boolean
  archived: boolean
  /**
   * 是否主对话：长期存在的默认会话，每人至多一个，列表恒排第一，受删除/
   * 归档/改名/移动保护。旧快照可能缺该字段，消费方按 falsy 处理
   */
  isMain?: boolean
  /** E3：所属文件夹 ID，未归类为 null */
  folderId: string | null
  /** 提示词变量的取值（变量名 → 值；没填的变量生成时按空串替换） */
  variables: Record<string, string>
  /** 会话级记忆开关（false 时本会话不抽取也不注入记忆） */
  memoryEnabled: boolean
  lastMessageAt: string | null
  /** 上下文自动摘要的状态（旧响应缺该字段时按「无摘要」处理） */
  rollingSummaryState: RollingSummaryState
  createdAt: string
  updatedAt: string
}

/**
 * 敏感操作确认的客户端内存态：只存在于流式草稿的工具调用记录上，
 * 落库的 tool_calls 没有该字段（tool.result 到达即清除，卡片收起为普通过程行）。
 * answered / invalid 由确认卡提交后回写（与草稿共用对象引用）。
 */
export interface ToolCallConfirmState {
  /** pending 待回答；answered 已提交等待结果；invalid 已失效（409/404）；stopped 已随停止生成按拒绝 */
  status: 'pending' | 'answered' | 'invalid' | 'stopped'
  /** 已提交给后端的决定；尚未提交为 null */
  approved: boolean | null
  /** confirm.required 到达时刻（毫秒），客户端 5 分钟倒计时起点 */
  requestedAt: number
  /** 提交失败且可重试时的后端中文说明；未失败为 null */
  error: string | null
  /** 旁观接入（另一台设备可能正在回答）：只读展示，不出现按钮 */
  readonly: boolean
}

export interface ToolCallRecord {
  callId: string
  toolName: string
  arguments: Record<string, unknown>
  /** 是否成功；尚未返回时为 null */
  success: boolean | null
  resultSummary: string | null
  /** 敏感操作确认态；非敏感调用、落库消息均为空（可选字段，映射层不产出） */
  confirm?: ToolCallConfirmState | null
}

export interface Citation {
  title: string
  url: string | null
  snippet: string | null
  pageNumber: number | null
  documentId: string | null
  chunkId: string | null
  /** 命中分块所属知识库 ID；联网引用没有知识库归属，为 null（打开分块详情用） */
  knowledgeBaseId: string | null
  /** 附件引用的文件 ID；非附件引用为 null（打开原文件用） */
  fileId: string | null
}

export interface Attachment {
  fileId: string
  fileName: string
  mimeType: string | null
  sizeBytes: number | null
  /** 文档附件的文本提取状态：ready / failed；图片附件恒为 null（无该字段） */
  textStatus: 'ready' | 'failed' | null
  /** 文档附件的页数（分页单元数）；图片附件为 null，提取失败时为 0 */
  pageCount: number | null
  /** 文档附件提取到的总字符数；图片附件为 null，提取失败时为 0 */
  charCount: number | null
  /**
   * 预计过期时刻（上传/生成 + 7 天，ISO date-time）；文档附件恒为 null。
   * 旧快照缺该字段时按 null（无有效期）处理
   */
  expiresAt: string | null
  /** 是否已过期并被清理（服务器文件已删除，不能再访问）；旧快照缺该字段按 false */
  expired: boolean
}

export interface MessageUsage {
  inputTokens: number
  outputTokens: number
  cost: string | null
}

/** 一条消息（含推理、工具、引用、附件，见规划书的消息模型） */
export interface ChatMessage {
  id: string
  conversationId: string
  parentMessageId: string | null
  role: MessageRole
  content: string
  reasoningContent: string | null
  toolCalls: ToolCallRecord[]
  citations: Citation[]
  attachments: Attachment[]
  status: MessageStatus
  usage: MessageUsage | null
  model: string | null
  errorMessage: string | null
  /** E6：当前用户的反馈；用户消息恒为 none */
  rating: FeedbackRating
  /**
   * 消息来源（主动消息 T1）；旧快照可能缺该字段，消费方一律经
   * messageOriginOf 取值（缺省按 chat 处理）
   */
  origin?: MessageOrigin
  /** 操作卡片（到期提醒 / 自动化运行结果等）；未知 type 或旧快照缺省为 null，按纯文本展示 */
  card?: MessageCardData | null
  createdAt: string
}

export interface MessagePage {
  list: ChatMessage[]
  hasMore: boolean
}

export interface ConversationListQuery {
  /** 标题模糊搜索 */
  search?: string
  pinned?: boolean
  archived?: boolean
  /** E3：按文件夹过滤；不传不过滤 */
  folderId?: string
  page?: number
  pageSize?: number
}

export interface Paged<T> {
  list: T[]
  total: number
  page: number
  pageSize: number
}

// ---- DTO 映射 ----

export function mapConversation(dto: ConversationDto): Conversation {
  return {
    id: dto.id,
    agentId: dto.agent_id,
    agent: {
      id: dto.agent.id,
      name: dto.agent.name,
      avatarFileId: dto.agent.avatar_file_id ?? null,
      avatarUrl: dto.agent.avatar_url ?? null,
      // 旧快照缺该字段时按无主题色处理（契约为必带键、值可 null）
      themeColor: dto.agent.theme_color ?? null,
    },
    title: dto.title,
    pinned: dto.pinned,
    archived: dto.archived,
    // 字段缺失（旧响应）按「不是主对话」处理
    isMain: dto.is_main ?? false,
    folderId: dto.folder_id ?? null,
    variables: { ...(dto.variables ?? {}) },
    memoryEnabled: dto.memory_enabled ?? true,
    lastMessageAt: dto.last_message_at ?? null,
    // 字段缺失（旧响应）按「无摘要」处理
    rollingSummaryState: dto.rolling_summary_state?.has_summary
      ? {
          hasSummary: true,
          summarizedMessageCount: dto.rolling_summary_state.summarized_message_count ?? 0,
        }
      : { hasSummary: false, summarizedMessageCount: 0 },
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

/** 消息来源：旧快照缺字段时按普通对话处理 */
export function messageOriginOf(message: Pick<ChatMessage, 'origin'>): MessageOrigin {
  return message.origin ?? 'chat'
}

function mapMessageOrigin(dto: MessageDto): MessageOrigin {
  return dto.origin ?? 'chat'
}

/** 操作卡片映射：结构化 reminder / automation_run / task / task_confirm，形状不对或未知 type 降级为 null（纯文本展示） */
function mapMessageCard(dto: MessageDto['card']): MessageCardData | null {
  const card = dto ?? null
  if (!card || typeof card !== 'object') return null
  if (card.type === 'automation_run') {
    const run = card as Record<string, unknown>
    const automationId = run.automation_id
    const runId = run.run_id
    // 主键缺失时丢弃卡片：没有跳转目标就不如按纯文本展示
    if (typeof automationId !== 'string' || typeof runId !== 'string') return null
    return {
      type: 'automation_run',
      automationId,
      runId,
      status: typeof run.status === 'string' ? run.status : '',
      automationName: typeof run.automation_name === 'string' ? run.automation_name : '',
    }
  }
  if (card.type === 'task') {
    const task = card as components['schemas']['AgentTaskCard']
    if (typeof task.task_id !== 'string' || typeof task.title !== 'string') return null
    // 终态缺省按 failed 兜底不可取——枚举外的值原样透传会让状态徽标拿不到文案，
    // 契约只有 completed / failed / timeout 三种，形状不对丢弃整卡
    if (task.status !== 'completed' && task.status !== 'failed' && task.status !== 'timeout') {
      return null
    }
    return {
      type: 'task',
      taskId: task.task_id,
      status: task.status,
      title: task.title,
    }
  }
  if (card.type === 'task_confirm') {
    const confirm = card as components['schemas']['AgentTaskConfirmCard']
    // 四个主键（task_id / conversation_id / call_id / tool_name）缺一不可：
    // 没有确认接口的路径参数就答不了，丢弃整卡按纯文本展示
    if (
      typeof confirm.task_id !== 'string' ||
      typeof confirm.conversation_id !== 'string' ||
      typeof confirm.call_id !== 'string' ||
      typeof confirm.tool_name !== 'string'
    ) {
      return null
    }
    return {
      type: 'task_confirm',
      taskId: confirm.task_id,
      conversationId: confirm.conversation_id,
      callId: confirm.call_id,
      toolName: confirm.tool_name,
      summary: typeof confirm.summary === 'string' ? confirm.summary : null,
      // actions 保留空数组（已回答 / 超时兜底后置空，卡片只读的信号）；
      // 仅在字段缺失（旧快照）时按两个建议动作兜底
      actions: Array.isArray(confirm.actions)
        ? confirm.actions.filter((action): action is AgentTaskConfirmAction =>
            (['approve', 'reject'] as const).includes(action as AgentTaskConfirmAction),
          )
        : ['approve', 'reject'],
      resolution: isAgentTaskConfirmResolution(confirm.resolution) ? confirm.resolution : null,
    }
  }
  if (card.type !== 'reminder') return null
  const reminder = card as components['schemas']['ReminderCard']
  if (typeof reminder.task_id !== 'string' || typeof reminder.title !== 'string') return null
  return {
    type: 'reminder',
    taskId: reminder.task_id,
    title: reminder.title,
    dueAt: reminder.due_at ?? null,
    repeat: reminder.repeat ?? false,
    missed: reminder.missed ?? false,
    actions: Array.isArray(reminder.actions)
      ? reminder.actions.filter((action): action is ReminderAction =>
          (['complete', 'snooze_1h', 'snooze_tomorrow'] as const).includes(action),
        )
      : ['complete', 'snooze_1h', 'snooze_tomorrow'],
  }
}

export function mapMessage(dto: MessageDto): ChatMessage {
  return {
    origin: mapMessageOrigin(dto),
    card: mapMessageCard(dto.card ?? null),
    id: dto.id,
    conversationId: dto.conversation_id,
    parentMessageId: dto.parent_message_id ?? null,
    role: dto.role,
    content: dto.content,
    reasoningContent: dto.reasoning_content ?? null,
    toolCalls: (dto.tool_calls ?? []).map((t: ToolCallRecordDto) => ({
      callId: t.call_id,
      toolName: t.tool_name,
      arguments: (t.arguments ?? {}) as Record<string, unknown>,
      success: t.success ?? null,
      resultSummary: t.result_summary ?? null,
    })),
    citations: (dto.citations ?? []).map(mapCitation),
    attachments: (dto.attachments ?? []).map((a: AttachmentDto) => ({
      fileId: a.file_id,
      fileName: a.file_name,
      mimeType: a.mime_type ?? null,
      sizeBytes: a.size_bytes ?? null,
      // 三个字段只有文档附件带，旧快照 / 图片缺省按 null 处理
      textStatus: a.text_status ?? null,
      pageCount: a.page_count ?? null,
      charCount: a.char_count ?? null,
      // 有效期（对话里的图片 / 视频只保留 7 天）：文档附件 expires_at 恒为 null；
      // 旧快照缺字段按「无有效期、未过期」处理
      expiresAt: a.expires_at ?? null,
      expired: a.expired ?? false,
    })),
    status: dto.status,
    usage: dto.usage
      ? {
          inputTokens: dto.usage.input_tokens,
          outputTokens: dto.usage.output_tokens,
          cost: dto.usage.cost ?? null,
        }
      : null,
    model: dto.model ?? null,
    errorMessage: dto.error_message ?? null,
    rating: dto.rating ?? 'none',
    createdAt: dto.created_at,
  }
}

export function mapCitation(dto: CitationDto): Citation {
  return {
    title: dto.title,
    url: dto.url ?? null,
    snippet: dto.snippet ?? null,
    pageNumber: dto.page_number ?? null,
    documentId: dto.document_id ?? null,
    chunkId: dto.chunk_id ?? null,
    knowledgeBaseId: dto.knowledge_base_id ?? null,
    fileId: dto.file_id ?? null,
  }
}

// ---- 会话 ----

export async function apiListConversations(
  query: ConversationListQuery = {},
): Promise<Paged<Conversation>> {
  const params = new URLSearchParams()
  if (query.search) params.set('search', query.search)
  if (query.pinned !== undefined) params.set('pinned', String(query.pinned))
  if (query.archived !== undefined) params.set('archived', String(query.archived))
  if (query.folderId) params.set('folder_id', query.folderId)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{
    list: ConversationDto[]
    total: number
    page: number
    page_size: number
  }>(`/conversations${qs ? `?${qs}` : ''}`)
  return {
    list: data.list.map(mapConversation),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiCreateConversation(input: {
  agentId: string
  title?: string
  /** 提示词变量初值（只提交智能体声明的变量名，由调用方过滤） */
  variables?: Record<string, string>
}): Promise<Conversation> {
  const data = await apiPost<ConversationDto>('/conversations', {
    agent_id: input.agentId,
    ...(input.title !== undefined ? { title: input.title } : {}),
    ...(input.variables !== undefined ? { variables: input.variables } : {}),
  })
  return mapConversation(data)
}

export async function apiGetConversation(id: string): Promise<Conversation> {
  const data = await apiGet<ConversationDto>(`/conversations/${encodeURIComponent(id)}`)
  return mapConversation(data)
}

/**
 * 取或建主对话（T1）：尚不存在时后端自动创建，始终 200。主对话是长期存在的
 * 默认会话，侧栏固定入口与首页卡片都经这里进入。
 */
export async function apiGetMainConversation(): Promise<Conversation> {
  const data = await apiGet<ConversationDto>('/conversations/main')
  return mapConversation(data)
}

export interface ConversationUpdate {
  title?: string
  pinned?: boolean
  archived?: boolean
  /** E3：null 表示移出文件夹 */
  folderId?: string | null
  /** E4：切换智能体 */
  agentId?: string
  /** 提示词变量整体替换（传对象即整体替换，含空对象；不传不修改） */
  variables?: Record<string, string>
  /** 会话级记忆开关（没传不修改） */
  memoryEnabled?: boolean
}

export async function apiUpdateConversation(
  id: string,
  patch: ConversationUpdate,
): Promise<Conversation> {
  const body: Record<string, unknown> = {}
  if (patch.title !== undefined) body.title = patch.title
  if (patch.pinned !== undefined) body.pinned = patch.pinned
  if (patch.archived !== undefined) body.archived = patch.archived
  if (patch.folderId !== undefined) body.folder_id = patch.folderId
  if (patch.agentId !== undefined) body.agent_id = patch.agentId
  if (patch.variables !== undefined) body.variables = patch.variables
  if (patch.memoryEnabled !== undefined) body.memory_enabled = patch.memoryEnabled
  const data = await apiPatch<ConversationDto>(`/conversations/${encodeURIComponent(id)}`, body)
  return mapConversation(data)
}

export async function apiDeleteConversation(id: string): Promise<void> {
  await apiDelete(`/conversations/${encodeURIComponent(id)}`)
}

/** E2：批量删除会话（1 到 50 个）；正在生成的会话跳过计入 skipped */
export async function apiBatchDeleteConversations(
  ids: string[],
): Promise<{ deleted: number; skipped: number }> {
  const data = await apiPost<{ deleted: number; skipped: number }>('/conversations/batch-delete', {
    ids,
  })
  return data
}

// ---- 消息 ----

export interface MessageListQuery {
  /** 取该 ID 之前（更早）的一页 */
  beforeId?: string
  limit?: number
}

export async function apiListMessages(
  conversationId: string,
  query: MessageListQuery = {},
): Promise<MessagePage> {
  const params = new URLSearchParams()
  if (query.beforeId) params.set('before_id', query.beforeId)
  if (query.limit !== undefined) params.set('limit', String(query.limit))
  const qs = params.toString()
  const data = await apiGet<{ list: MessageDto[]; has_more: boolean }>(
    `/conversations/${encodeURIComponent(conversationId)}/messages${qs ? `?${qs}` : ''}`,
  )
  // 接口按时间倒序返回（最新在前），这里转成时间正序便于建树
  return { list: data.list.map(mapMessage).reverse(), hasMore: data.has_more }
}

export async function apiStopGeneration(conversationId: string, messageId?: string): Promise<void> {
  await apiPost(
    `/conversations/${encodeURIComponent(conversationId)}/stop`,
    messageId ? { message_id: messageId } : undefined,
  )
}

/**
 * 回答敏感操作确认（流式事件 confirm.required）：成功 204 无响应体，生成是否
 * 继续看事件流的后续事件。重复回答 409/11520；callId 不存在、不属于该会话、
 * 已结束或已超时统一 404/11521「该确认已失效」——两种错误信封的 message 都
 * 可直接展示，由调用方按 ApiError 的 status 区分展示口径。
 */
export async function apiConfirmToolCall(
  conversationId: string,
  callId: string,
  approve: boolean,
): Promise<void> {
  await apiPost(
    `/conversations/${encodeURIComponent(conversationId)}/tool-calls/${encodeURIComponent(callId)}/confirm`,
    { approve },
  )
}

/** E1：删除一条消息及其全部后代；会话生成中时 409 */
export async function apiDeleteMessage(messageId: string): Promise<void> {
  await apiDelete(`/messages/${encodeURIComponent(messageId)}`)
}

export async function apiRateMessage(messageId: string, rating: FeedbackRating): Promise<void> {
  await apiPut(`/messages/${encodeURIComponent(messageId)}/feedback`, { rating })
}

// ---- E3：文件夹 ----

export async function apiListFolders(): Promise<Folder[]> {
  const data = await apiGet<{ list: FolderDto[] }>('/folders')
  return data.list
}

export async function apiCreateFolder(name: string): Promise<Folder> {
  return apiPost<FolderDto>('/folders', { name })
}

export async function apiRenameFolder(folderId: string, name: string): Promise<Folder> {
  return apiPatch<FolderDto>(`/folders/${encodeURIComponent(folderId)}`, { name })
}

export async function apiDeleteFolder(folderId: string): Promise<void> {
  await apiDelete(`/folders/${encodeURIComponent(folderId)}`)
}

// ---- 导出 Word ----

/**
 * 导出对话为 Word（.docx）：走统一请求封装的 rawResponse 模式（复用 401
 * 续期与 X-Request-ID），响应体是文件本身。触发浏览器下载（objectURL
 * 生命周期走全站统一的 downloadBlob），返回保存用的文件名（供成功提示）。
 * 文件名解析用 lib/download 的 parseDownloadFilename（与文件内容下载共用）。
 */
export async function apiExportConversationWord(
  conversation: Pick<Conversation, 'id' | 'title'>,
): Promise<string> {
  const { data: response } = await apiRequest<Response>(
    `/conversations/${encodeURIComponent(conversation.id)}/export?format=docx`,
    { rawResponse: true },
  )
  const blob = await response.blob()
  const filename = parseDownloadFilename(
    response.headers.get('Content-Disposition') ?? '',
    `${conversation.title}.docx`,
  )
  downloadBlob(blob, filename)
  return filename
}
