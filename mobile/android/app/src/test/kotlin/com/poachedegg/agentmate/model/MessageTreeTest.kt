package com.poachedegg.agentmate.model

import org.junit.Assert.assertEquals
import org.junit.Test

/** 消息树纯函数单测：建树、默认路径、兄弟切换、子树收集、时间序兜底 */
class MessageTreeTest {

    private fun msg(id: String, parent: String?, createdAt: String? = null, content: String = id) = ChatMessage(
        id = id,
        conversationId = "c-1",
        role = if (id.startsWith("u")) MessageRole.USER else MessageRole.ASSISTANT,
        content = content,
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = emptyList(),
        status = MessageStatus.COMPLETED,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = parent,
        createdAt = createdAt,
    )

    @Test
    fun `默认路径沿最新孩子下钻`() {
        // u1 → a1, a2（重新生成的兄弟）；默认路径应走最新的 a2
        val tree = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("a1", "u1", "2026-01-01T00:01:00Z"),
                msg("a2", "u1", "2026-01-01T00:02:00Z"),
            ),
        )
        val path = MessageTree.defaultPath(tree)
        assertEquals(listOf("u1", "a2"), path.map { it.id })
    }

    @Test
    fun `多轮分支路径取根到叶子`() {
        val tree = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("a1", "u1", "2026-01-01T00:01:00Z"),
                msg("u2", "a1", "2026-01-01T00:02:00Z"),
                msg("a2", "u2", "2026-01-01T00:03:00Z"),
            ),
        )
        val path = MessageTree.defaultPath(tree)
        assertEquals(listOf("u1", "a1", "u2", "a2"), path.map { it.id })
        assertEquals(MessageTree.pathToLeaf(tree, "a2").map { it.id }, path.map { it.id })
    }

    @Test
    fun `兄弟序号与切换`() {
        val tree = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("a1", "u1", "2026-01-01T00:01:00Z"),
                msg("a2", "u1", "2026-01-01T00:02:00Z"),
                msg("a3", "u1", "2026-01-01T00:03:00Z"),
            ),
        )
        val siblings = MessageTree.siblingsOf(tree, tree.byId.getValue("a2"))
        assertEquals(listOf("a1", "a2", "a3"), siblings.map { it.id })
        assertEquals(2, MessageTree.siblingIndex(tree, tree.byId.getValue("a2")))
        // 切到 a1 后沿它的最新后代
        val path = MessageTree.pathSwitchingToSibling(tree, "a1")
        assertEquals(listOf("u1", "a1"), path.map { it.id })
        // a1 有孩子后切换会下钻
        val tree2 = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("a1", "u1", "2026-01-01T00:01:00Z"),
                msg("u2", "a1", "2026-01-01T00:05:00Z"),
                msg("a2", "u1", "2026-01-01T00:02:00Z"),
            ),
        )
        val path2 = MessageTree.pathSwitchingToSibling(tree2, "a1")
        assertEquals(listOf("u1", "a1", "u2"), path2.map { it.id })
    }

    @Test
    fun `子树收集包含全部后代`() {
        val tree = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("a1", "u1", "2026-01-01T00:01:00Z"),
                msg("u2", "a1", "2026-01-01T00:02:00Z"),
                msg("a2", "u2", "2026-01-01T00:03:00Z"),
                msg("u3", "a2", "2026-01-01T00:04:00Z"),
            ),
        )
        val removed = MessageTree.collectSubtree(tree, "a1")
        assertEquals(setOf("a1", "u2", "a2", "u3"), removed)
    }

    @Test
    fun `createdAt 缺失时按列表顺序兜底`() {
        // 乐观插入的本地消息没有 createdAt：应排在已知时间之后
        val tree = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("local-1", "u1"),
            ),
        )
        val path = MessageTree.defaultPath(tree)
        assertEquals(listOf("u1", "local-1"), path.map { it.id })
    }

    @Test
    fun `cycle guard descend and subtree`() {
        // a1 的孩子指回自己：下钻与子树收集都应终止
        val tree = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("a1", "u1", "2026-01-01T00:01:00Z").copy(parentMessageId = "a1"),
            ),
        )
        val leaf = MessageTree.descendToLatestLeaf(tree, tree.byId.getValue("a1"))
        assertEquals("a1", leaf.id)
        assertEquals(setOf("a1"), MessageTree.collectSubtree(tree, "a1"))
    }

    @Test
    fun `null createdAt descend to latest descendant`() {
        val tree = MessageTree.build(
            listOf(
                msg("u1", null, "2026-01-01T00:00:00Z"),
                msg("a1", "u1", "2026-01-01T00:01:00Z"),
                msg("local-1", "a1"),
            ),
        )
        val leaf = MessageTree.latestDescendantLeaf(tree, "a1")
        assertEquals("local-1", leaf?.id)
    }

    @Test
    fun `空树返回空路径`() {
        val tree = MessageTree.build(emptyList())
        assertEquals(emptyList<ChatMessage>(), MessageTree.defaultPath(tree))
    }
}
