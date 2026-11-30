package com.poachedegg.agentmate.data.network

import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runCurrent
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import retrofit2.HttpException
import retrofit2.Response
import java.io.IOException

/** 续期单飞与真实异常归类：并发只刷一次、401 才失效、500/429/IO 均为瞬时 */
class TokenRefresherTest {

    private fun httpException(code: Int): HttpException =
        HttpException(Response.error<Any>(code, "".toResponseBody(null)))

    @Test
    fun `并发续期只刷一次_后到者复用新令牌`() = runBlocking {
        val store = InMemoryTokenStore(TokenPair("a0", "r0"))
        val refresher = TokenRefresher(store)
        var calls = 0

        val outcomes = listOf(async {
            refresher.refresh("r0") {
                calls++
                RefreshOutcome.Success(TokenPair("a1", "r1"))
            }
        }, async {
            refresher.refresh("r0") {
                calls++
                RefreshOutcome.Success(TokenPair("other", "other"))
            }
        }).awaitAll()

        assertEquals("两个路径都应拿到成功结果", 2, outcomes.count { it is RefreshOutcome.Success })
        assertEquals("刷新调用只应执行一次", 1, calls)
        assertEquals("新令牌应由 refresher 在锁内落库", TokenPair("a1", "r1"), store.read())
    }

    @Test
    fun `A 的落盘未完成前 B 进入刷新不得发第二次网络`() = kotlinx.coroutines.test.runTest {
        // 真机撞过的竞态（P1）：旧实现落盘在锁外，A 刷新成功释放锁之后、保存
        // 之前，B 拿到锁读到的仍是旧刷新令牌，拿同一枚旧令牌再刷一次被按重放
        // 拒绝 → 误判失效 → 清令牌登出。现在落盘在临界区内，B 拿到锁时必然
        // 看到新令牌并直接复用。
        val store = InMemoryTokenStore(TokenPair("a0", "r0"))
        val refresher = TokenRefresher(store)
        var calls = 0
        // 门控模拟「A 的网络已返回、锁内落盘尚未完成」的窗口
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()

        val a = async {
            refresher.refresh("r0") {
                calls++
                gate.await()
                RefreshOutcome.Success(TokenPair("a1", "r1"))
            }
        }
        val b = async {
            refresher.refresh("r0") {
                calls++
                RefreshOutcome.Success(TokenPair("b1", "b1"))
            }
        }
        runCurrent()
        assertEquals("A 落盘前 B 不得触发第二次网络刷新", 1, calls)

        gate.complete(kotlin.Unit)
        val (oa, ob) = awaitAll(a, b)

        assertTrue(oa is RefreshOutcome.Success)
        assertTrue("B 应复用 A 已落盘的新令牌", ob is RefreshOutcome.Success)
        assertEquals("全程只应发一次刷新网络调用", 1, calls)
        assertEquals(TokenPair("a1", "r1"), store.read())
        assertEquals("B 拿到的是 A 的新令牌", TokenPair("a1", "r1"), (ob as RefreshOutcome.Success).tokens)
    }

    @Test
    fun `瞬时失败后冷却窗口内不打网络_窗口过后恢复`() = kotlinx.coroutines.test.runTest {
        val store = InMemoryTokenStore(TokenPair("a0", "r0"))
        var now = 0L
        val refresher = TokenRefresher(store).apply { nowMillis = { now } }
        var calls = 0

        val first = refresher.refresh("r0") { calls++; RefreshOutcome.Transient }
        assertTrue(first is RefreshOutcome.Transient)
        assertEquals(1, calls)

        // 冷却窗口内：同令牌再进刷新直接返回 Transient，不再打网络
        val second = refresher.refresh("r0") { calls++; RefreshOutcome.Success(TokenPair("x", "x")) }
        assertTrue(second is RefreshOutcome.Transient)
        assertEquals("冷却窗口内不应发起网络刷新", 1, calls)
        assertEquals("冷却期内令牌原样保留", TokenPair("a0", "r0"), store.read())

        // 窗口过后：正常发网络并成功落盘
        now += TokenRefresher.TRANSIENT_COOLDOWN_MS + 1
        val third = refresher.refresh("r0") { calls++; RefreshOutcome.Success(TokenPair("a1", "r1")) }
        assertTrue(third is RefreshOutcome.Success)
        assertEquals(2, calls)
        assertEquals(TokenPair("a1", "r1"), store.read())

        // 成功后冷却清零：紧接着的下一轮刷新不被残留窗口拦住
        val fourth = refresher.refresh("r1") { calls++; RefreshOutcome.Success(TokenPair("a2", "r2")) }
        assertTrue(fourth is RefreshOutcome.Success)
        assertEquals(3, calls)
    }

    @Test
    fun `已轮换的令牌复用不受冷却窗口影响`() = kotlinx.coroutines.test.runTest {
        // 冷却只对「存储里仍是同一枚旧令牌」的刷新生效：另一条路径刚成功轮换
        // 过（成功即清冷却），复用新令牌的结果必须照常返回
        val store = InMemoryTokenStore(TokenPair("a0", "r0"))
        var now = 0L
        val refresher = TokenRefresher(store).apply { nowMillis = { now } }
        var calls = 0

        assertTrue(refresher.refresh("r0") { calls++; RefreshOutcome.Transient } is RefreshOutcome.Transient)
        // 另一条路径完成续期并在锁内落盘（直接落库模拟其结果）
        store.save(TokenPair("a1", "r1"))
        // 冷却窗口内拿旧令牌来刷：不落冷却、复用存储里的新令牌、不发网络
        now += 1
        val outcome = refresher.refresh("r0") { calls++; error("不应发起网络") }

        assertTrue(outcome is RefreshOutcome.Success)
        assertEquals("复用分支不发网络", 1, calls)
        assertEquals(TokenPair("a1", "r1"), (outcome as RefreshOutcome.Success).tokens)

        // 复用即成功：冷却已清零，紧接着用新令牌发起的正常刷新不被拦
        assertTrue(
            refresher.refresh("r1") { calls++; RefreshOutcome.Success(TokenPair("a2", "r2")) }
                is RefreshOutcome.Success,
        )
        assertEquals(2, calls)
    }

    @Test
    fun `同一路径第二次刷新用新令牌正常发起`() = runBlocking {
        val store = InMemoryTokenStore(TokenPair("a0", "r0"))
        val refresher = TokenRefresher(store)
        val seen = mutableListOf<String>()
        val outcome = refresher.refresh("r0") { token ->
            seen += token
            store.save(TokenPair("a1", "r1"))
            RefreshOutcome.Success(TokenPair("a1", "r1"))
        }
        assertTrue(outcome is RefreshOutcome.Success)
        val outcome2 = refresher.refresh("r1") { token ->
            seen += token
            RefreshOutcome.Transient
        }
        assertTrue(outcome2 is RefreshOutcome.Transient)
        assertEquals(listOf("r0", "r1"), seen)
    }

    // ---- refreshOutcomeOf 对真实异常的映射（此前用例只注入结果，没走真实映射） ----

    @Test
    fun `真实 HttpException 映射`() {
        assertTrue(refreshOutcomeOf(httpException(401)) is RefreshOutcome.Invalid)
        assertTrue(refreshOutcomeOf(httpException(500)) is RefreshOutcome.Transient)
        assertTrue(refreshOutcomeOf(httpException(429)) is RefreshOutcome.Transient)
        assertTrue(refreshOutcomeOf(httpException(408)) is RefreshOutcome.Transient)
    }

    @Test
    fun `网络异常映射为瞬时失败`() {
        assertTrue(refreshOutcomeOf(IOException("connection refused")) is RefreshOutcome.Transient)
    }

    @Test
    fun `刷新返回403加15201按失效处理_其余403仍瞬时`() {
        // 账号在别处被注销后冷启动恢复：刷新命中 403/15201 要按失效处理，
        // 否则会被当成瞬时故障无限重连
        val deleted = httpExceptionWithBody(
            403,
            """{"code":15201,"message":"账号已注销","data":null}""",
        )
        assertTrue(refreshOutcomeOf(deleted) is RefreshOutcome.Invalid)

        val other403 = httpExceptionWithBody(
            403,
            """{"code":11110,"message":"账号已被停用，请联系管理员","data":null}""",
        )
        assertTrue("普通 403 不应误判失效", refreshOutcomeOf(other403) is RefreshOutcome.Transient)
        assertTrue(
            "403 无错误体不应误判失效",
            refreshOutcomeOf(httpException(403)) is RefreshOutcome.Transient,
        )
    }

    @Test
    fun `业务异常15201按失效处理`() {
        assertTrue(
            refreshOutcomeOf(
                com.poachedegg.agentmate.data.remote.ApiException(15201, "账号已注销", httpStatus = 403),
            ) is RefreshOutcome.Invalid,
        )
    }

    /** 带统一壳错误体的 HttpException（模拟裸客户端刷新接口的非 2xx 响应） */
    private fun httpExceptionWithBody(code: Int, body: String): HttpException =
        HttpException(
            Response.error<Any>(code, body.toResponseBody("application/json".toMediaType())),
        )

    @Test
    fun `业务异常按 httpStatus 映射`() {
        assertTrue(
            refreshOutcomeOf(com.poachedegg.agentmate.data.remote.ApiException(11105, "登录已过期", httpStatus = 401))
                is RefreshOutcome.Invalid,
        )
        assertTrue(
            refreshOutcomeOf(com.poachedegg.agentmate.data.remote.ApiException(500, "服务开小差", httpStatus = 500))
                is RefreshOutcome.Transient,
        )
    }
}
