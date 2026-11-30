/**
 * 消息树：把会话的扁平消息数组（含全部分支）按 parent_message_id 建树，
 * 并提供路径选择、分支切换、父节点计算等纯函数。
 *
 * 后端约定（契约）：
 * - 历史消息接口返回扁平数组，包含所有分支，不只是当前路径；
 * - 助手消息的父节点是它回复的用户消息，用户消息的父节点是上一条助手消息；
 * - 重新生成会新建同父的兄弟消息；
 * - 编辑后重发（E5）的新消息挂在被编辑消息的父节点下（同级分支）。
 *
 * 客户端规则：
 * - 默认展示「根 → 最新叶子」这条路径；
 * - 发送新消息时 parent_message_id 取当前路径最后一条消息的 ID；
 * - 分支切换只改本地视图，切到某个兄弟后沿它最新的后代继续。
 */
import type { ChatMessage } from '@/api/conversations'

export interface TreeNode {
  message: ChatMessage
  /** 子消息 ID 列表，按创建顺序（createdAt，其次 id） */
  childIds: string[]
}

export interface MessageTree {
  nodes: Map<string, TreeNode>
  /** 根消息 ID（parent 为 null 或父节点不在集合里） */
  rootIds: string[]
}

function before(a: ChatMessage, b: ChatMessage): number {
  if (a.createdAt !== b.createdAt) return a.createdAt < b.createdAt ? -1 : 1
  return a.id < b.id ? -1 : 1
}

/** 按父关系建树；父节点缺失的消息按根处理，保证不丢消息 */
export function buildMessageTree(messages: ChatMessage[]): MessageTree {
  const nodes = new Map<string, TreeNode>()
  for (const message of messages) nodes.set(message.id, { message, childIds: [] })
  const rootIds: string[] = []
  for (const message of messages) {
    const parent = message.parentMessageId
    if (parent && nodes.has(parent)) nodes.get(parent)!.childIds.push(message.id)
    else rootIds.push(message.id)
  }
  for (const node of nodes.values()) {
    node.childIds.sort((x, y) => {
      const a = nodes.get(x)!.message
      const b = nodes.get(y)!.message
      return before(a, b)
    })
  }
  rootIds.sort((x, y) => before(nodes.get(x)!.message, nodes.get(y)!.message))
  return { nodes, rootIds }
}

export function nodeOf(tree: MessageTree, id: string): TreeNode | undefined {
  return tree.nodes.get(id)
}

/** 某节点的子消息列表（按创建顺序） */
export function childrenOf(tree: MessageTree, id: string): ChatMessage[] {
  const node = tree.nodes.get(id)
  if (!node) return []
  return node.childIds.map((childId) => tree.nodes.get(childId)!.message)
}

/** 沿「最新子节点」一直走到叶子，返回叶子 ID */
export function latestLeafId(tree: MessageTree, startId: string): string {
  let current = startId
  for (;;) {
    const node = tree.nodes.get(current)
    if (!node || node.childIds.length === 0) return current
    current = node.childIds[node.childIds.length - 1]!
  }
}

/**
 * 默认展示的叶子：创建时间最新的消息所在的链（与后端缺省父节点的行为一致，P2-4）。
 * 空树返回 null。
 */
export function defaultLeafId(tree: MessageTree): string | null {
  let newest: string | null = null
  let newestMessage: ChatMessage | null = null
  for (const node of tree.nodes.values()) {
    if (!newestMessage || before(node.message, newestMessage)) {
      newest = node.message.id
      newestMessage = node.message
    }
  }
  return newest ? latestLeafId(tree, newest) : null
}

/** 从根到叶子的完整路径（含两端）；叶子不在树里时返回 null */
export function pathToLeaf(tree: MessageTree, leafId: string): string[] | null {
  if (!tree.nodes.has(leafId)) return null
  const path: string[] = []
  let current: string | null = leafId
  while (current) {
    path.unshift(current)
    current = tree.nodes.get(current)!.message.parentMessageId
    // 父节点不在树里（被并发删除等）时停在当前节点，按根处理
    if (current && !tree.nodes.has(current)) current = null
  }
  return path
}

export interface BranchInfo {
  parentId: string | null
  /** 当前兄弟在同级里的序号（从 1 开始） */
  index: number
  /** 同级兄弟总数 */
  count: number
  /** 兄弟 ID 列表（按创建顺序） */
  siblingIds: string[]
}

/**
 * 某消息的分支信息（同级兄弟）。同级只有它自己时返回 null（无需切换器）。
 */
export function branchInfoOf(tree: MessageTree, messageId: string): BranchInfo | null {
  const node = tree.nodes.get(messageId)
  if (!node) return null
  const parentId = node.message.parentMessageId
  let siblingIds: string[]
  if (parentId && tree.nodes.has(parentId)) {
    siblingIds = [...tree.nodes.get(parentId)!.childIds]
  } else {
    siblingIds = [...tree.rootIds]
  }
  if (siblingIds.length <= 1) return null
  return {
    parentId: parentId && tree.nodes.has(parentId) ? parentId : null,
    index: siblingIds.indexOf(messageId) + 1,
    count: siblingIds.length,
    siblingIds,
  }
}

/**
 * 切换分支：切到目标兄弟后沿它最新的后代下钻。
 * 叶子的祖先链必经目标兄弟，直接返回「根 → 该叶子」的完整路径。
 */
export function switchBranch(tree: MessageTree, siblingId: string): string[] | null {
  if (!tree.nodes.has(siblingId)) return null
  const leaf = latestLeafId(tree, siblingId)
  return pathToLeaf(tree, leaf)
}

/** 发送新消息的父节点：当前展示路径的最后一条消息；空会话（无路径）为 null */
export function parentForNewMessage(path: string[] | null): string | null {
  if (!path || path.length === 0) return null
  return path[path.length - 1]!
}

/** 把消息插入本地集合（流式新消息 / 同步事件补消息），返回新集合 */
export function insertMessage(
  messages: Map<string, ChatMessage>,
  message: ChatMessage,
): Map<string, ChatMessage> {
  const next = new Map(messages)
  next.set(message.id, message)
  return next
}

/**
 * 用服务端版本替换本地临时消息（如乐观插入的用户消息被同步事件的正式
 * 消息替换），并把其他消息里指向旧 ID 的父引用改指到新 ID。
 */
export function replaceMessageId(
  messages: Map<string, ChatMessage>,
  oldId: string,
  replacement: ChatMessage,
): Map<string, ChatMessage> {
  const next = new Map<string, ChatMessage>()
  for (const [id, message] of messages) {
    if (id === oldId) {
      next.set(replacement.id, replacement)
      continue
    }
    if (message.parentMessageId === oldId) {
      next.set(id, { ...message, parentMessageId: replacement.id })
      continue
    }
    next.set(id, message)
  }
  return next
}

/** 删除一条消息及其全部后代，返回剩余集合（E1 的本地视图更新） */
export function removeSubtree(
  messages: Map<string, ChatMessage>,
  rootId: string,
): Map<string, ChatMessage> {
  const doomed = new Set<string>([rootId])
  let grew = true
  while (grew) {
    grew = false
    for (const message of messages.values()) {
      if (
        message.parentMessageId &&
        doomed.has(message.parentMessageId) &&
        !doomed.has(message.id)
      ) {
        doomed.add(message.id)
        grew = true
      }
    }
  }
  const next = new Map<string, ChatMessage>()
  for (const [id, message] of messages) {
    if (!doomed.has(id)) next.set(id, message)
  }
  return next
}
