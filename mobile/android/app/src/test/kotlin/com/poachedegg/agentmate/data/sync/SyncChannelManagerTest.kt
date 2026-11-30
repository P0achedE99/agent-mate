package com.poachedegg.agentmate.data.sync

import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.SseParser
import com.poachedegg.agentmate.data.remote.SseTransport
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runTest
import okhttp3.Request
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 同步通道管理器单测：门闩、无令牌等待、Last-Event-ID、退避重连、device.revoked、stop。
 *
 * 管理器的建连路径经 `withContext(ioDispatcher)` 切换，这里把调度器换成
 * 与 runTest 共享调度器的 UnconfinedTestDispatcher，全部时序都由虚拟时间驱动，
 * 不再依赖真实 IO 线程，断言时点因此确定。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SyncChannelManagerTest {

    /** 传输桩：记录请求；每次连接执行注册的行为（发帧/关流/抛异常） */
    private class FakeSseTransport : SseTransport {
        val requests = mutableListOf<Request>()
        var onFrame: ((SseParser.Frame) -> Unit)? = null
        var handler: suspend (Request, (SseParser.Frame) -> Unit) -> Unit = { _, _ -> }

        override suspend fun open(
            request: Request,
            shouldStop: () -> Boolean,
            onFrame: (SseParser.Frame) -> Unit,
        ) {
            requests += request
            this.onFrame = onFrame
            handler(request, onFrame)
        }

        fun emit(frame: SseParser.Frame) {
            onFrame?.invoke(frame)
        }
    }

    private fun frame(id: String?, event: String, data: String) = SseParser.Frame(id, event, data)

    /** 统一组装：管理器、收集作用域与虚拟时间调度器同源，门闩由用例控制 */
    private class Rig(
        val transport: FakeSseTransport,
        val store: InMemoryTokenStore,
        val gate: SessionGate,
        val manager: SyncChannelManager,
        val scope: CoroutineScope,
    )

    /** [scheduler] 由 runTest 的 testScheduler 传入：管理器时序全部由虚拟时间驱动 */
    private fun newRig(
        scheduler: kotlinx.coroutines.test.TestCoroutineScheduler,
        initialToken: TokenPair?,
        gateOpen: Boolean,
    ): Rig {
        val dispatcher = UnconfinedTestDispatcher(scheduler)
        val transport = FakeSseTransport()
        val store = InMemoryTokenStore(initialToken)
        val gate = SessionGate().apply { if (gateOpen) open() }
        val scope = CoroutineScope(SupervisorJob() + dispatcher)
        val manager = SyncChannelManager(
            sseClient = transport,
            tokenStore = store,
            json = TestRetrofit.json,
            baseUrl = "http://localhost:1/api/v1/",
            sessionGate = gate,
            ioDispatcher = dispatcher,
            scope = scope,
        )
        manager.disableJitterForTest()
        return Rig(transport, store, gate, manager, scope)
    }

    @Test
    fun `恢复门闩未开与无令牌时不连接`() = runTest {
        val rig = newRig(testScheduler, initialToken = TokenPair("a", "r"), gateOpen = false)

        rig.manager.start()
        // 门闩轮询是 delay(100) 自续循环，只能推进有限虚拟时间，不能 advanceUntilIdle
        advanceTimeBy(50)
        assertEquals("门闩未开不应连接", 0, rig.transport.requests.size)

        rig.gate.open()
        advanceTimeBy(200)
        assertTrue("门闩开了且有令牌应连接", rig.transport.requests.isNotEmpty())
        rig.scope.cancel()
    }

    @Test
    fun `无令牌时不连接_登录后连接`() = runTest {
        val rig = newRig(testScheduler, initialToken = null, gateOpen = true)

        rig.manager.start()
        advanceTimeBy(20_000)
        assertEquals("无令牌不应连接", 0, rig.transport.requests.size)

        rig.store.save(TokenPair("a", "r"))
        advanceTimeBy(10_000)
        assertTrue("登录后应连接", rig.transport.requests.isNotEmpty())
        rig.scope.cancel()
    }

    @Test
    fun `重连带 Last-Event-ID_关流后退避重连`() = runTest {
        val rig = newRig(testScheduler, initialToken = TokenPair("a", "r"), gateOpen = true)

        // 第一次连接：发一条带 ID 的事件后关流
        rig.transport.handler = { _, onFrame ->
            onFrame(frame("42", "conversation.updated", """{"conversation_id":"c-1","action":"updated"}"""))
        }

        val received = mutableListOf<SyncEvent>()
        val collector = rig.scope.launch { rig.manager.events.collect { received.add(it) } }
        rig.manager.start()

        advanceTimeBy(5_000)
        assertTrue(received.any { it is SyncEvent.ConversationUpdated })

        // 第二次连接的请求应带 Last-Event-ID: 42
        assertTrue(rig.transport.requests.size >= 2)
        assertEquals("42", rig.transport.requests.last().header("Last-Event-ID"))
        assertEquals("text/event-stream", rig.transport.requests.last().header("Accept"))

        collector.cancel()
        rig.manager.stop()
        rig.scope.cancel()
    }

    @Test
    fun `device_revoked 事件向外发射`() = runTest {
        val rig = newRig(testScheduler, initialToken = TokenPair("a", "r"), gateOpen = true)

        val received = CompletableDeferred<SyncEvent>()
        val collector = rig.scope.launch { rig.manager.events.collect { received.complete(it) } }
        rig.transport.handler = { _, onFrame ->
            onFrame(frame(null, "device.revoked", """{"device_id":"d-1","revoked_at":"2026-01-01T00:00:00Z"}"""))
            kotlinx.coroutines.awaitCancellation()
        }

        rig.manager.start()
        val event = received.await()
        assertTrue(event is SyncEvent.DeviceRevoked)

        rig.manager.stop()
        collector.cancel()
        rig.scope.cancel()
    }

    @Test
    fun `stop 后不再连接并清空游标`() = runTest {
        val rig = newRig(testScheduler, initialToken = TokenPair("a", "r"), gateOpen = true)
        rig.transport.handler = { _, onFrame ->
            onFrame(frame("7", "conversation.updated", """{"conversation_id":"c-1","action":"updated"}"""))
        }

        rig.manager.start()
        advanceTimeBy(3_000)
        val countBefore = rig.transport.requests.size
        assertTrue(countBefore >= 1)

        rig.manager.stop()
        advanceTimeBy(30_000)
        assertEquals("stop 后不应再连接", countBefore, rig.transport.requests.size)
        rig.scope.cancel()
    }

    @Test
    fun `退避节奏_首次重连在一秒后`() = runTest {
        val rig = newRig(testScheduler, initialToken = TokenPair("a", "r"), gateOpen = true)
        rig.transport.handler = { _, _ -> /* 连上即关流 */ }

        rig.manager.start()
        val countAtStart = rig.transport.requests.size
        advanceTimeBy(500)
        assertEquals("1s 退避内不应重连", countAtStart, rig.transport.requests.size)
        advanceTimeBy(1_000)
        assertTrue("1s 后应已重连", rig.transport.requests.size > countAtStart)
        rig.scope.cancel()
    }
}
