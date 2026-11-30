package com.poachedegg.agentmate.data.network

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 会话代数（P1-1）的单测：只在登录（从无令牌到有令牌）时递增，
 * 刷新令牌轮换（有令牌 → 有令牌）不变，登出后再次登录再递增。
 * 进程冷启动时已登录 = 第 1 代（播种）。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SessionGenerationTest {

    private fun TestScope.newSession(store: InMemoryTokenStore): SessionGeneration =
        SessionGeneration(store, UnconfinedTestDispatcher(testScheduler))

    private fun run(block: suspend TestScope.() -> Unit): TestResult = runTest { block() }

    @Test
    fun `登录递增_轮换不变`() = run {
        val store = InMemoryTokenStore(initial = null)
        val session = newSession(store)
        assertEquals(0L, session.current())

        // 登录（null → pair）：代数 +1
        store.save(TokenPair("a1", "r1"))
        assertEquals(1L, session.current())

        // 续期轮换（pair → pair）：代数不变——网关 / 恢复会话 / Authenticator
        // 三处轮换都不是换会话
        store.save(TokenPair("a2", "r2"))
        assertEquals(1L, session.current())
    }

    @Test
    fun `登出再登录代数再递增`() = run {
        val store = InMemoryTokenStore(initial = TokenPair("a1", "r1"))
        val session = newSession(store)
        assertEquals(1L, session.current())

        // 登出（清令牌）：代数不变，但记住「无令牌」
        store.clear()
        assertEquals(1L, session.current())

        // 再登录（null → pair）：新会话，代数 +1
        store.save(TokenPair("b1", "s1"))
        assertEquals(2L, session.current())
    }

    @Test
    fun `冷启动播种_已登录会话是第1代`() = run {
        // 进程带着登录态启动（磁盘上已有令牌）：第一次 current() 播种为第 1 代
        val store = InMemoryTokenStore(initial = TokenPair("a1", "r1"))
        val session = newSession(store)
        assertEquals(1L, session.current())
    }

    @Test
    fun `播种后再登录仍然递增`() = run {
        val store = InMemoryTokenStore(initial = null)
        val session = newSession(store)
        assertEquals(0L, session.current())
        store.save(TokenPair("a1", "r1"))
        store.clear()
        store.save(TokenPair("a2", "r2"))
        assertEquals(2L, session.current())
    }
}
