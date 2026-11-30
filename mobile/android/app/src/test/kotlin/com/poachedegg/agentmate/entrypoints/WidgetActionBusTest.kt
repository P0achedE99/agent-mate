package com.poachedegg.agentmate.entrypoints

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 小组件带动作落点的一次性信号总线（待办「新建」/ 速记「自动录音」）：
 * 取走即清空、序号区分连续触发、clearAll 整体丢弃（录音守卫 / 登出）。
 */
class WidgetActionBusTest {

    @Test
    fun `请求后取走并清空`() {
        val bus = WidgetActionBus()
        assertNull(bus.pendingCreateTodo.value)
        bus.requestCreateTodo()
        assertEquals(1L, bus.pendingCreateTodo.value)
        assertEquals(1L, bus.takeCreateTodo())
        assertNull(bus.pendingCreateTodo.value)
        assertNull(bus.takeCreateTodo())
    }

    @Test
    fun `自动录音与新建互不干扰`() {
        val bus = WidgetActionBus()
        bus.requestCreateTodo()
        bus.requestAutoRecord()
        assertEquals(2L, bus.pendingAutoRecord.value)
        // 只清自动录音不影响待办新建
        assertEquals(2L, bus.takeAutoRecord())
        assertNull(bus.pendingAutoRecord.value)
        assertEquals(1L, bus.pendingCreateTodo.value)
        assertEquals(1L, bus.takeCreateTodo())
    }

    @Test
    fun `同一动作连续触发两次靠序号区分`() {
        val bus = WidgetActionBus()
        bus.requestAutoRecord()
        bus.requestAutoRecord()
        assertEquals(2L, bus.pendingAutoRecord.value)
        assertEquals(2L, bus.takeAutoRecord())
        assertNull(bus.takeAutoRecord())
    }

    @Test
    fun `clearAll整体丢弃两类信号`() {
        val bus = WidgetActionBus()
        bus.requestCreateTodo()
        bus.requestAutoRecord()
        bus.clearAll()
        assertNull(bus.pendingCreateTodo.value)
        assertNull(bus.pendingAutoRecord.value)
        assertNull(bus.takeCreateTodo())
        assertNull(bus.takeAutoRecord())
    }
}
