package com.poachedegg.agentmate.ui.memory

import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.MemoryScope
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 记忆池切换的纯逻辑：全局池固定第一，后接本人 isolated 的自建智能体；
 * 内置智能体固定全局池不出现；独立池的接口参数带 agent_id。
 */
class MemoryPoolLogicTest {

    private fun agent(
        id: String,
        name: String = "智能体 $id",
        scope: MemoryScope = MemoryScope.GLOBAL,
        isBuiltin: Boolean = false,
    ) = Agent(
        id = id,
        name = name,
        description = "",
        variables = emptyList(),
        systemPrompt = "",
        modelConfig = AgentModelConfig("", "model", 0.7, 1.0, 4096),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        memoryEnabled = true,
        memoryScope = scope,
        allowSubagent = false,
        isBuiltin = isBuiltin,
    )

    @Test
    fun `全局池固定第一_后接 isolated 自建智能体`() {
        val pools = memoryPools(
            listOf(
                agent("a-global", scope = MemoryScope.GLOBAL),
                agent("a-iso-1", name = "独立一号", scope = MemoryScope.ISOLATED),
                agent("a-iso-2", name = "独立二号", scope = MemoryScope.ISOLATED),
            ),
        )
        assertEquals(3, pools.size)
        assertNull("第一个池应是全局池", pools[0].agentId)
        assertEquals("a-iso-1", pools[1].agentId)
        assertEquals("独立一号", pools[1].agentName)
        assertEquals("a-iso-2", pools[2].agentId)
    }

    @Test
    fun `内置智能体与 global 自建智能体不进池列表`() {
        val pools = memoryPools(
            listOf(
                agent("builtin", isBuiltin = true, scope = MemoryScope.ISOLATED),
                agent("self-global", scope = MemoryScope.GLOBAL),
            ),
        )
        assertEquals(1, pools.size)
        assertNull(pools.single().agentId)
    }

    @Test
    fun `空列表也至少有全局池`() {
        val pools = memoryPools(emptyList())
        assertEquals(1, pools.size)
        assertNull(pools.single().agentId)
    }

    @Test
    fun `接口参数_全局池不带 agent_id_独立池带`() {
        val pools = memoryPools(listOf(agent("a-iso", scope = MemoryScope.ISOLATED)))
        assertNull(pools[0].queryAgentId)
        assertEquals("a-iso", pools[1].queryAgentId)
    }
}
