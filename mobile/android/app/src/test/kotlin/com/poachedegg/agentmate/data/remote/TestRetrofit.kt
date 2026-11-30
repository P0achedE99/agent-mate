package com.poachedegg.agentmate.data.remote

import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory

/**
 * 测试装配：与 DI 里一致的 Json 配置 + 指向 MockWebServer 的 Retrofit。
 * 供各接口形状测试与仓库测试复用。
 */
object TestRetrofit {

    val json: Json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    fun retrofit(baseUrl: String): Retrofit = Retrofit.Builder()
        .baseUrl(baseUrl)
        .client(OkHttpClient())
        .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
        .build()

    fun authApi(baseUrl: String): AuthApi = retrofit(baseUrl).create(AuthApi::class.java)

    fun userApi(baseUrl: String): UserApi = retrofit(baseUrl).create(UserApi::class.java)

    fun providerApi(baseUrl: String): ProviderApi = retrofit(baseUrl).create(ProviderApi::class.java)

    fun agentApi(baseUrl: String): AgentApi = retrofit(baseUrl).create(AgentApi::class.java)

    fun agentAvatarApi(baseUrl: String): AgentAvatarApi =
        retrofit(baseUrl).create(AgentAvatarApi::class.java)

    fun agentTaskApi(baseUrl: String): AgentTaskApi = retrofit(baseUrl).create(AgentTaskApi::class.java)

    fun chatApi(baseUrl: String): ChatApi = retrofit(baseUrl).create(ChatApi::class.java)

    fun memoryApi(baseUrl: String): MemoryApi = retrofit(baseUrl).create(MemoryApi::class.java)

    fun voiceNoteApi(baseUrl: String): com.poachedegg.agentmate.data.remote.VoiceNoteApi =
        retrofit(baseUrl).create(com.poachedegg.agentmate.data.remote.VoiceNoteApi::class.java)

    fun inboxApi(baseUrl: String): InboxApi = retrofit(baseUrl).create(InboxApi::class.java)

    fun fileApi(baseUrl: String): FileApi = retrofit(baseUrl).create(FileApi::class.java)

    fun skillApi(baseUrl: String): SkillApi = retrofit(baseUrl).create(SkillApi::class.java)

    fun accountApi(baseUrl: String): com.poachedegg.agentmate.data.remote.AccountApi =
        retrofit(baseUrl).create(com.poachedegg.agentmate.data.remote.AccountApi::class.java)
}
