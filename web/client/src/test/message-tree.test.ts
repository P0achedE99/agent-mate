import { describe, expect, it } from 'vitest'
import type { ChatMessage } from '@/api/conversations'
import {
  branchInfoOf,
  buildMessageTree,
  defaultLeafId,
  insertMessage,
  latestLeafId,
  parentForNewMessage,
  pathToLeaf,
  removeSubtree,
  replaceMessageId,
  switchBranch,
} from '@/lib/chat/message-tree'

/** 造一条消息；createdAt 递增保证顺序稳定 */
function msg(
  id: string,
  role: 'user' | 'assistant',
  parentMessageId: string | null,
  createdAt: string,
): ChatMessage {
  return {
    id,
    conversationId: 'c-1',
    parentMessageId,
    role,
    content: `内容-${id}`,
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: role === 'assistant' ? 'deepseek-chat' : null,
    errorMessage: null,
    rating: 'none',
    createdAt,
  }
}

/** u1 → a1 → u2 → a2 的直线，外加 a1 的另一条分支 u2b → a2b */
function sampleTree() {
  const messages = [
    msg('u1', 'user', null, '2026-01-01T00:00:01Z'),
    msg('a1', 'assistant', 'u1', '2026-01-01T00:00:02Z'),
    msg('u2', 'user', 'a1', '2026-01-01T00:00:03Z'),
    msg('a2', 'assistant', 'u2', '2026-01-01T00:00:04Z'),
    msg('u2b', 'user', 'a1', '2026-01-01T00:00:05Z'),
    msg('a2b', 'assistant', 'u2b', '2026-01-01T00:00:06Z'),
  ]
  return { messages, tree: buildMessageTree(messages) }
}

describe('消息树：建树', () => {
  it('按 parent_message_id 建树，子节点按创建顺序排列', () => {
    const { tree } = sampleTree()
    expect(tree.rootIds).toEqual(['u1'])
    expect(tree.nodes.get('u1')!.childIds).toEqual(['a1'])
    expect(tree.nodes.get('a1')!.childIds).toEqual(['u2', 'u2b'])
    expect(tree.nodes.get('u2b')!.childIds).toEqual(['a2b'])
  })

  it('父节点缺失的消息按根处理，不丢消息', () => {
    const orphan = msg('x1', 'user', 'gone', '2026-01-01T00:00:07Z')
    const tree = buildMessageTree([msg('u1', 'user', null, '2026-01-01T00:00:01Z'), orphan])
    expect(tree.rootIds).toEqual(['u1', 'x1'])
  })
})

describe('消息树：默认路径与下钻', () => {
  it('默认叶子：最新根沿最新子节点走到叶子（整个树最新的叶子）', () => {
    const { tree } = sampleTree()
    // u2b（00:00:05）比 u2（00:00:03）新，默认路径沿最新分支走
    expect(defaultLeafId(tree)).toBe('a2b')
    expect(pathToLeaf(tree, 'a2')).toEqual(['u1', 'a1', 'u2', 'a2'])
  })

  it('latestLeafId 从任意节点下钻到叶子', () => {
    const { tree } = sampleTree()
    expect(latestLeafId(tree, 'u2b')).toBe('a2b')
    expect(latestLeafId(tree, 'u2')).toBe('a2')
  })

  it('空树没有默认叶子', () => {
    expect(defaultLeafId(buildMessageTree([]))).toBeNull()
  })
})

describe('消息树：分支切换', () => {
  it('切到兄弟后沿它的最新后代继续', () => {
    const { tree } = sampleTree()
    const next = switchBranch(tree, 'u2b')
    expect(next).toEqual(['u1', 'a1', 'u2b', 'a2b'])
  })

  it('切换到首条消息所在根分支', () => {
    const rootA = msg('r1', 'user', null, '2026-01-01T00:00:01Z')
    const rootB = msg('r2', 'user', null, '2026-01-01T00:00:02Z')
    const tree = buildMessageTree([rootA, rootB])
    expect(switchBranch(tree, 'r1')).toEqual(['r1'])
  })

  it('目标不存在返回 null', () => {
    const { tree } = sampleTree()
    expect(switchBranch(tree, 'nope')).toBeNull()
  })
})

describe('消息树：父节点计算', () => {
  it('发送新消息的父节点 = 当前路径最后一条消息（空会话为 null）', () => {
    const { tree } = sampleTree()
    const path = pathToLeaf(tree, 'a2')!
    expect(parentForNewMessage(path)).toBe('a2')
    expect(parentForNewMessage([])).toBeNull()
    expect(parentForNewMessage(null)).toBeNull()
  })
})

describe('消息树：分支信息', () => {
  it('有兄弟的节点返回序号与总数；独苗返回 null', () => {
    const { tree } = sampleTree()
    expect(branchInfoOf(tree, 'u2')).toEqual({
      parentId: 'a1',
      index: 1,
      count: 2,
      siblingIds: ['u2', 'u2b'],
    })
    expect(branchInfoOf(tree, 'u2b')?.index).toBe(2)
    expect(branchInfoOf(tree, 'u1')).toBeNull()
  })
})

describe('消息树：重新生成的兄弟插入', () => {
  it('新助手消息与被重新生成的那条同父，自动成为最新分支', () => {
    const { messages, tree } = sampleTree()
    // 契约：重新生成新建同父助手消息（兄弟节点）
    const regenerated = msg('a1r', 'assistant', 'u1', '2026-01-01T00:00:10Z')
    const nextMessages = insertMessage(new Map(messages.map((m) => [m.id, m])), regenerated)
    const nextTree = buildMessageTree([...nextMessages.values()])
    expect(nextTree.nodes.get('u1')!.childIds).toEqual(['a1', 'a1r'])
    expect(branchInfoOf(nextTree, 'a1r')).toMatchObject({ parentId: 'u1', index: 2, count: 2 })
    // 视图切到新分支后沿它下钻
    expect(switchBranch(nextTree, 'a1r')).toEqual(['u1', 'a1r'])
    void tree
  })
})

describe('消息树：编辑后重发（E5）的插入', () => {
  it('新消息按服务端返回的 parent_message_id 插入为被编辑消息的兄弟', () => {
    const { messages } = sampleTree()
    // 请求带 edit_of=u2；服务端把新消息挂到 u2 的父节点（a1）下
    const resent = msg('u2c', 'user', 'a1', '2026-01-01T00:00:11Z')
    const nextMessages = insertMessage(new Map(messages.map((m) => [m.id, m])), resent)
    const nextTree = buildMessageTree([...nextMessages.values()])
    expect(branchInfoOf(nextTree, 'u2c')).toMatchObject({ parentId: 'a1', index: 3, count: 3 })
    expect(switchBranch(nextTree, 'u2c')).toEqual(['u1', 'a1', 'u2c'])
  })
})

describe('消息树：ID 替换与子树删除', () => {
  it('乐观临时消息被正式消息替换时，子引用改指新 ID', () => {
    const temp = msg('temp-1', 'user', 'a1', '2026-01-01T00:00:20Z')
    const child = msg('a9', 'assistant', 'temp-1', '2026-01-01T00:00:21Z')
    const real = msg('real-1', 'user', 'a1', '2026-01-01T00:00:20Z')
    const map = new Map([
      [temp.id, temp],
      [child.id, child],
    ])
    const next = replaceMessageId(map, 'temp-1', real)
    expect(next.get('real-1')).toBe(real)
    expect(next.get('a9')?.parentMessageId).toBe('real-1')
  })

  it('删除消息连同全部后代一起移除', () => {
    const { messages } = sampleTree()
    const map = new Map(messages.map((m) => [m.id, m]))
    const next = removeSubtree(map, 'u2')
    expect(next.has('u2')).toBe(false)
    expect(next.has('a2')).toBe(false) // u2 的后代
    expect(next.has('u2b')).toBe(true) // 兄弟分支不受影响
    expect(next.has('a2b')).toBe(true)
    expect(next.size).toBe(4) // u1、a1、u2b、a2b
  })
})
