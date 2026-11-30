package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ProviderApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.unwrapUnit
import com.poachedegg.agentmate.data.remote.dto.ProviderCapabilityDto
import com.poachedegg.agentmate.data.remote.dto.ProviderCreateRequest
import com.poachedegg.agentmate.data.remote.dto.ProviderDto
import com.poachedegg.agentmate.data.remote.dto.ProviderModelDto
import com.poachedegg.agentmate.data.remote.dto.ProviderTestRequest
import com.poachedegg.agentmate.data.remote.dto.ProviderTypeDto
import com.poachedegg.agentmate.data.remote.dto.ProviderUpdateRequest
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderForm
import com.poachedegg.agentmate.model.ProviderTestResult
import com.poachedegg.agentmate.model.ProviderType
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 服务渠道仓库：列表、新增、修改、删除、连通性测试。
 * 领域枚举与 DTO 枚举的入口名刻意保持一致，映射统一按名字转换。
 */
interface ProviderRepository {

    suspend fun listProviders(): Result<List<Provider>>

    suspend fun createProvider(form: ProviderForm): Result<Provider>

    /** apiKey 为空时保持原密钥 */
    suspend fun updateProvider(providerId: String, form: ProviderForm): Result<Provider>

    suspend fun deleteProvider(providerId: String): Result<Unit>

    /** 连通性测试；success 为 false 表示上游调用失败，详情在 errorMessage */
    suspend fun testProvider(
        providerId: String,
        capability: ProviderCapability,
        modelId: String?,
    ): Result<ProviderTestResult>
}

@Singleton
class ProviderRepositoryImpl @Inject constructor(
    private val providerApi: ProviderApi,
    private val json: Json,
) : ProviderRepository {

    override suspend fun listProviders(): Result<List<Provider>> = runCatching {
        val page = unwrap(json) { providerApi.listProviders(page = FIRST_PAGE, pageSize = PAGE_SIZE_MAX) }
        page.list.map { it.toDomain() }
    }

    override suspend fun createProvider(form: ProviderForm): Result<Provider> = runCatching {
        unwrap(json) {
            providerApi.createProvider(
                ProviderCreateRequest(
                    name = form.name,
                    type = ProviderTypeDto.valueOf(form.type.name),
                    baseUrl = form.baseUrl,
                    apiKey = form.apiKey,
                    capabilities = form.capabilities.map { ProviderCapabilityDto.valueOf(it.name) },
                    models = form.parsedModels(),
                    // null 时字段整个省略（契约：创建请求的 speech_voice 可省略，缺省 null；不传空串）
                    speechVoice = form.speechVoice?.takeIf { it.isNotBlank() },
                ),
            )
        }.toDomain()
    }

    override suspend fun updateProvider(providerId: String, form: ProviderForm): Result<Provider> =
        runCatching {
            unwrap(json) {
                providerApi.updateProvider(
                    providerId,
                    ProviderUpdateRequest(
                        name = form.name,
                        type = ProviderTypeDto.valueOf(form.type.name),
                        baseUrl = form.baseUrl,
                        // 留空表示不替换密钥；契约上修改请求的密钥字段出现即替换
                        apiKey = form.apiKey.ifBlank { null },
                        capabilities = form.capabilities.map { ProviderCapabilityDto.valueOf(it.name) },
                        models = form.parsedModels(),
                        // 表单音色未设置时显式携带 null 清除（表单在取消语音合成时已自动清空；
                        // explicitNulls=false 不会自己输出显式 null，需用 JsonNull 注入；不传空串）
                        speechVoice = form.speechVoice?.takeIf { it.isNotBlank() }
                            ?.let { JsonPrimitive(it) } ?: JsonNull,
                    ),
                )
            }.toDomain()
        }

    override suspend fun deleteProvider(providerId: String): Result<Unit> = runCatching {
        unwrapUnit(json) { providerApi.deleteProvider(providerId) }
    }

    override suspend fun testProvider(
        providerId: String,
        capability: ProviderCapability,
        modelId: String?,
    ): Result<ProviderTestResult> = runCatching {
        val dto = unwrap(json) {
            providerApi.testProvider(
                providerId,
                ProviderTestRequest(
                    capability = ProviderCapabilityDto.valueOf(capability.name),
                    modelId = modelId,
                ),
            )
        }
        ProviderTestResult(
            success = dto.success,
            capability = capability,
            modelId = dto.modelId,
            durationMs = dto.durationMs,
            errorMessage = dto.errorMessage,
            testedAt = dto.testedAt,
        )
    }

    /** 每行「model_id|显示名」，显示名缺省取 model_id；模型能力沿用渠道能力 */
    private fun ProviderForm.parsedModels(): List<ProviderModelDto> =
        modelLines.mapNotNull { line ->
            val trimmed = line.trim()
            if (trimmed.isEmpty()) return@mapNotNull null
            val parts = trimmed.split(MODEL_LINE_SEPARATOR, limit = 2)
            val modelId = parts[0].trim()
            if (modelId.isEmpty()) return@mapNotNull null
            val displayName = parts.getOrNull(1)?.trim().takeUnless { it.isNullOrEmpty() } ?: modelId
            ProviderModelDto(
                modelId = modelId,
                displayName = displayName,
                capabilities = capabilities.map { ProviderCapabilityDto.valueOf(it.name) },
            )
        }

    private fun ProviderDto.toDomain() = Provider(
        id = id,
        name = name,
        type = ProviderType.valueOf(type.name),
        baseUrl = baseUrl,
        apiKeyMasked = apiKeyMasked,
        capabilities = capabilities.map { ProviderCapability.valueOf(it.name) },
        models = models.map {
            com.poachedegg.agentmate.model.ProviderModel(
                modelId = it.modelId,
                displayName = it.displayName,
                capabilities = it.capabilities.map { c -> ProviderCapability.valueOf(c.name) },
            )
        },
        speechVoice = speechVoice,
        createdAt = createdAt,
        updatedAt = updatedAt,
    )

    private companion object {
        const val FIRST_PAGE = 1
        const val PAGE_SIZE_MAX = 100
        const val MODEL_LINE_SEPARATOR = "|"
    }
}
