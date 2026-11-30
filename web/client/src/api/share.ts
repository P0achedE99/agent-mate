/**
 * 会话分享接口（B11）。
 *
 * - 分享在创建时固化内容快照：之后会话里的新消息对链接访客不可见；
 * - 一个会话同一时刻最多一个有效分享；再次创建生成新链接并让旧链接立即失效；
 * - `token` 只在创建响应里明文出现一次，之后无法从查看接口取回；
 * - `GET /shares/{token}` 是公开接口：不带登录头、401 不触发续期跳转；
 *   404（不存在）与 410（已过期/已撤销/会话已删除）是预期结果，按状态码区分展示。
 *
 * 传输对象转成驼峰客户端模型，形状以 server/api/openapi.yaml 为准。
 */
import { ApiError, apiDelete, apiGet, apiPost } from './client'
import type { components } from './schema'
import type { Citation } from './conversations'

type ShareInfoDto = components['schemas']['ConversationShareInfo']
type ShareDto = components['schemas']['ConversationShare']
type SharedConversationDto = components['schemas']['SharedConversation']
type SharedMessageDto = components['schemas']['SharedMessage']

export type ShareExpiresDays = 0 | 1 | 7 | 30

/** 分享状态（不含 token：无法从它拼出链接） */
export interface ShareInfo {
  id: string
  /** 分享页路径模板，固定形如 /share/{token} */
  path: string
  createdAt: string
  /** 过期时间；永久有效为 null */
  expiresAt: string | null
  revokedAt: string | null
  isActive: boolean
  /** 内容固化的时刻；尚未被读取过的存量分享为 null */
  snapshotAt: string | null
  /** 快照里固化的消息条数；尚未补固化的存量分享为 0 */
  messageCount: number
}

/** 新创建的分享：token 只此一次 */
export interface Share extends ShareInfo {
  token: string
}

export interface SharedAttachment {
  /** 如 image、document、audio */
  type: string
  name: string
}

/** 分享里的消息（创建分享时固化的只读内容，按父链取出后时间正序；不含思考过程与工具调用） */
export interface SharedMessage {
  id: string
  parentId: string | null
  role: 'user' | 'assistant'
  content: string
  citations: Citation[]
  attachments: SharedAttachment[]
  createdAt: string
}

export interface SharedConversation {
  title: string
  agentName: string
  createdAt: string
  expiresAt: string | null
  /** 内容固化的时刻；存量分享为首次公开读取补固化的时刻 */
  snapshotAt: string | null
  messages: SharedMessage[]
}

function mapShareInfo(dto: ShareInfoDto): ShareInfo {
  return {
    id: dto.id,
    path: dto.path ?? '/share/{token}',
    createdAt: dto.created_at,
    expiresAt: dto.expires_at ?? null,
    revokedAt: dto.revoked_at ?? null,
    isActive: dto.is_active,
    snapshotAt: dto.snapshot_at ?? null,
    messageCount: dto.message_count ?? 0,
  }
}

function mapShare(dto: ShareDto): Share {
  return { ...mapShareInfo(dto), token: dto.token }
}

function mapSharedMessage(dto: SharedMessageDto): SharedMessage {
  return {
    id: dto.id,
    parentId: dto.parent_id ?? null,
    role: dto.role,
    content: dto.content,
    // 分享的引用只含展示字段（契约 SharedCitation）：内部 ID 补 null，
    // 引用卡片因此一律按联网来源渲染（分享页也不提供「查看上下文」）
    citations: (dto.citations ?? []).map(
      (c): Citation => ({
        title: c.title,
        url: c.url ?? null,
        snippet: c.snippet ?? null,
        pageNumber: c.page_number ?? null,
        documentId: null,
        chunkId: null,
        knowledgeBaseId: null,
        fileId: null,
      }),
    ),
    attachments: (dto.attachments ?? []).map((a) => ({ type: a.type, name: a.name })),
    createdAt: dto.created_at,
  }
}

function mapSharedConversation(dto: SharedConversationDto): SharedConversation {
  return {
    title: dto.title,
    agentName: dto.agent_name,
    createdAt: dto.created_at,
    expiresAt: dto.expires_at ?? null,
    snapshotAt: dto.snapshot_at ?? null,
    messages: (dto.messages ?? []).map(mapSharedMessage),
  }
}

/**
 * 查看会话当前有效的分享状态；从未创建、已撤销或已过期一律 404
 * （契约约定不泄露历史链接的存在性），这里转成 null 方便调用方区分「未分享」。
 */
export async function apiGetShare(conversationId: string): Promise<ShareInfo | null> {
  try {
    const data = await apiGet<ShareInfoDto>(`/conversations/${conversationId}/share`)
    return mapShareInfo(data)
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return null
    throw error
  }
}

/** 创建分享链接；expires_in_days 取值 1、7、30，0 表示永久。旧有效链接立即失效 */
export async function apiCreateShare(
  conversationId: string,
  expiresInDays: ShareExpiresDays,
): Promise<Share> {
  const data = await apiPost<ShareDto>(`/conversations/${conversationId}/share`, {
    expires_in_days: expiresInDays,
  })
  return mapShare(data)
}

/** 撤销分享；幂等，本来就没有有效分享时同样成功 */
export async function apiRevokeShare(conversationId: string): Promise<void> {
  await apiDelete(`/conversations/${conversationId}/share`)
}

/** 公开访问分享的会话快照；不需要登录。404 不存在、410 已过期/已撤销/会话已删除 */
export async function apiGetSharedConversation(token: string): Promise<SharedConversation> {
  const data = await apiGet<SharedConversationDto>(`/shares/${encodeURIComponent(token)}`, {
    anonymous: true,
    skipAuthRefresh: true,
  })
  return mapSharedConversation(data)
}
