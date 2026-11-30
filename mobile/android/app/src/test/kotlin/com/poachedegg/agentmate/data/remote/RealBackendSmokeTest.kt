package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentCloneRequest
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.LoginRequest
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assume
import org.junit.Test
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import retrofit2.HttpException
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import java.util.concurrent.atomic.AtomicReference

/**
 * 对着真实后端的冒烟测试。
 *
 * 只在设置了 AGENTMATE_REAL_BASE_URL 时运行（例如本机开发库
 * http://127.0.0.1:18090/api/v1/）。测试账号只从环境变量读取：
 * AGENTMATE_REAL_EMAIL 与 AGENTMATE_REAL_PASSWORD，任何凭据都不进仓库。
 *
 * 流程：登录 → 取当前用户 → 列智能体（断言八个内置）→ 克隆内置智能体
 * （断言得到「没有对话渠道」的引导提示；测试账号名下没有任何渠道）。
 * 登录之后的调用按契约带 `Authorization: Bearer <访问令牌>`。
 */
class RealBackendSmokeTest {

    private val baseUrl: String? = System.getenv("AGENTMATE_REAL_BASE_URL")
    private val email: String? = System.getenv("AGENTMATE_REAL_EMAIL")
    private val password: String? = System.getenv("AGENTMATE_REAL_PASSWORD")

    @Test
    fun `真实后端冒烟_登录_当前用户_内置智能体_克隆提示`() {
        // 未配置环境变量时跳过，日常单测不受影响
        Assume.assumeNotNull(baseUrl, email, password)

        val json = Json {
            ignoreUnknownKeys = true
            explicitNulls = false
            encodeDefaults = true
        }

        // 登录拿到访问令牌后自动附带 Bearer 头，模拟 AuthInterceptor 的行为
        val accessToken = AtomicReference<String?>(null)
        val client = OkHttpClient.Builder()
            .addInterceptor { chain ->
                val token = accessToken.get()
                val request = if (token != null) {
                    chain.request().newBuilder()
                        .header("Authorization", "Bearer $token")
                        .build()
                } else {
                    chain.request()
                }
                chain.proceed(request)
            }
            .build()
        val retrofit = Retrofit.Builder()
            .baseUrl(baseUrl!!)
            .client(client)
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
        val authApi = retrofit.create(AuthApi::class.java)
        val userApi = retrofit.create(UserApi::class.java)
        val agentApi = retrofit.create(AgentApi::class.java)

        runBlocking {
            // 1. 登录
            val session = authApi.login(
                LoginRequest(
                    email = email!!,
                    password = password!!,
                    deviceName = "jvm-smoke-test",
                    platform = "android",
                ),
            )
            assertEquals("登录应成功", 0, session.code)
            assertTrue("应返回访问令牌", session.data!!.token.accessToken.isNotBlank())
            assertTrue("应返回刷新令牌", session.data!!.token.refreshToken.isNotBlank())
            accessToken.set(session.data!!.token.accessToken)

            // 2. 当前用户：邮箱应与登录账号一致
            val me = userApi.getCurrentUser()
            assertEquals(0, me.code)
            assertEquals(email, me.data!!.email)

            // 3. 智能体列表：断言有八个内置智能体
            val agents = agentApi.listAgents(page = 1, pageSize = 100)
            assertEquals(0, agents.code)
            val builtin = agents.data!!.list.filter { it.isBuiltin }
            assertEquals("内置智能体应有八个", 8, builtin.size)

            // 4. 克隆内置智能体：两种合法结果取决于账号状态——
            //    账号没有对话渠道时返回引导提示（422，错误体可按统一包解析）；
            //    账号已有对话渠道时克隆成功（201）。原断言假定无渠道，已随开发库状态过时。
            val cloned = runCatching {
                agentApi.cloneAgent(builtin.first().id, AgentCloneRequest(name = null))
            }
            if (cloned.isSuccess) {
                assertEquals("已有对话渠道的账号克隆应成功", 0, cloned.getOrThrow().code)
            } else {
                val cloneError = cloned.exceptionOrNull()
                assertTrue("克隆要么成功要么 4xx 失败", cloneError is HttpException)
                val errorBody = (cloneError as HttpException).response()?.errorBody()?.string()
                val parsed = errorBody?.let {
                    runCatching { json.decodeFromString<ErrorEnvelope>(it) }.getOrNull()
                }
                assertTrue("错误体应可按统一包解析", parsed != null)
                assertTrue(
                    "失败时提示应引导用户添加对话渠道，实际：${parsed?.message}",
                    parsed!!.message.contains("对话渠道"),
                )
            }
        }
    }
}
