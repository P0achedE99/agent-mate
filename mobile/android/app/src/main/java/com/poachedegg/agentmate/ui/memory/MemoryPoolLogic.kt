package com.poachedegg.agentmate.ui.memory

import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.MemoryScope

/**
 * 记忆池切换的纯逻辑（T1 记忆池）：全局池固定第一，后面挂当前用户
 * memory_scope = isolated 的自建智能体（内置智能体固定全局池，不出现）。
 */

/** 一个记忆池：agentId 为 null 表示全局池，非空是该智能体的独立池 */
data class MemoryPool(
    val agentId: String?,
    /** 独立池的智能体名；全局池为 null（界面用「全局记忆」文案渲染） */
    val agentName: String?,
) {
    /** 列表接口的 agent_id 参数：全局池不带，独立池带 */
    val queryAgentId: String? get() = agentId
}

/** 由智能体列表算出可选的记忆池；顺序即界面 chips 顺序 */
fun memoryPools(agents: List<Agent>): List<MemoryPool> =
    listOf(MemoryPool(agentId = null, agentName = null)) +
        agents
            .filter { !it.isBuiltin && it.memoryScope == MemoryScope.ISOLATED }
            .map { MemoryPool(agentId = it.id, agentName = it.name) }
