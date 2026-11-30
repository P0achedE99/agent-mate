package com.poachedegg.agentmate.model

/**
 * 消息树：按 parent_message_id 把会话的扁平消息数组组织成分支树。
 *
 * 后端事实（generation.go）：历史接口返回所有分支的扁平数组；重新生成会
 * 新建同父的兄弟节点；续写沿「最新消息 → 根」父链取上下文。因此客户端
 * 按「根 → 当前叶子」的单路径渲染，兄弟节点用 ‹ 2/3 › 切换器本地切换。
 *
 * 本文件全部是纯函数，配 MessageTreeTest 单测。
 */
object MessageTree {

    /** 消息树索引：parentId → 子节点（按时间升序），id → 消息 */
    data class Tree(
        val childrenOf: Map<String?, List<ChatMessage>>,
        val byId: Map<String, ChatMessage>,
    )

    /**
     * 由扁平消息数组建树。兄弟排序键：createdAt（ISO-8601 字符串同格式可直接比较），
     * 缺失时按入参顺序（乐观插入的本地消息 createdAt 为 null，通常出现在末尾）。
     */
    fun build(messages: List<ChatMessage>): Tree {
        // 空创建时间（乐观插入的本地消息）显式排最后：false(0) 在前、true(1) 在后
        val sorted = messages.sortedWith(
            compareBy({ it.createdAt == null }, { it.createdAt.orEmpty() }),
        )
        val byId = sorted.associateBy { it.id }
        val children = sorted.groupBy(
            keySelector = { it.parentMessageId },
            valueTransform = { it },
        )
        return Tree(childrenOf = children, byId = byId)
    }

    /** 会话的根消息（parent 为空）；多个根时取最新（防御脏数据） */
    fun roots(tree: Tree): List<ChatMessage> =
        tree.childrenOf[null].orEmpty()

    /** 从某节点沿「最新孩子」下钻到叶子（带环保护，父链成环时停在已访问节点） */
    fun descendToLatestLeaf(tree: Tree, start: ChatMessage): ChatMessage {
        var node = start
        val visited = mutableSetOf<String>()
        while (visited.add(node.id)) {
            val next = tree.childrenOf[node.id]?.maxByOrNull { it.createdAt.orEmpty() } ?: return node
            node = next
        }
        return node
    }

    /**
     * 默认展示路径：最新根 → 沿途每个节点取最新孩子 → 叶子。
     * 即「根 → 最新消息」那条路径。
     */
    fun defaultPath(tree: Tree): List<ChatMessage> {
        val root = roots(tree).maxByOrNull { it.createdAt.orEmpty() } ?: return emptyList()
        return pathToLeaf(tree, descendToLatestLeaf(tree, root).id)
    }

    /** 根 → 指定叶子的路径；id 不存在返回空表 */
    fun pathToLeaf(tree: Tree, leafId: String): List<ChatMessage> {
        val path = ArrayList<ChatMessage>()
        var cursor = tree.byId[leafId] ?: return emptyList()
        var guard = 0
        while (true) {
            path += cursor
            val parent = cursor.parentMessageId?.let { tree.byId[it] } ?: break
            cursor = parent
            if (++guard > tree.byId.size) break // 防环
        }
        path.reverse()
        return path
    }

    /** 某节点的全部兄弟（含自身，按时间升序） */
    fun siblingsOf(tree: Tree, message: ChatMessage): List<ChatMessage> =
        tree.childrenOf[message.parentMessageId].orEmpty()

    /** 某节点在兄弟中的序号（从 1 开始） */
    fun siblingIndex(tree: Tree, message: ChatMessage): Int =
        siblingsOf(tree, message).indexOfFirst { it.id == message.id } + 1

    /**
     * 切到指定兄弟后继续展示的路径：根 → 该兄弟 → 沿最新孩子下钻到叶子。
     */
    fun pathSwitchingToSibling(tree: Tree, siblingId: String): List<ChatMessage> {
        val node = tree.byId[siblingId] ?: return emptyList()
        val leaf = descendToLatestLeaf(tree, node)
        return pathToLeaf(tree, leaf.id)
    }

    /**
     * 某节点的最新后代叶子：用于「路径尾部追加新消息」后延续当前分支。
     */
    fun latestDescendantLeaf(tree: Tree, messageId: String): ChatMessage? {
        val start = tree.byId[messageId] ?: return null
        return descendToLatestLeaf(tree, start)
    }

    /**
     * 收集一棵以 rootId 为祖先的后代消息 ID（含自身），删除消息及其后代用。
     */
    fun collectSubtree(tree: Tree, messageId: String): Set<String> {
        val result = LinkedHashSet<String>()
        val queue = ArrayDeque<ChatMessage>()
        tree.byId[messageId]?.let(queue::addLast)
        while (queue.isNotEmpty()) {
            val node = queue.removeFirst()
            if (!result.add(node.id)) continue // 环保护：已收集过就不再展开
            tree.childrenOf[node.id]?.forEach(queue::addLast)
        }
        return result
    }
}
