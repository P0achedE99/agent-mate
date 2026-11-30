package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.FileAccessUrlDto
import com.poachedegg.agentmate.data.remote.dto.FileDto
import okhttp3.MultipartBody
import okhttp3.RequestBody
import okhttp3.ResponseBody
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.GET
import retrofit2.http.Multipart
import retrofit2.http.POST
import retrofit2.http.Part
import retrofit2.http.Path
import retrofit2.http.Query
import retrofit2.http.Streaming

/** 文件接口：multipart 上传、预签名临时地址、带鉴权的文件内容流 */
interface FileApi {

    @Multipart
    @POST("files")
    suspend fun uploadFile(
        @Part file: MultipartBody.Part,
        @Part("purpose") purpose: RequestBody,
    ): ApiEnvelope<FileDto>

    @POST("files/{fileId}/url")
    suspend fun createPresignedUrl(
        @Path("fileId") fileId: String,
        @Body body: PresignedUrlRequest,
    ): ApiEnvelope<FileAccessUrlDto>

    /**
     * 取文件内容（流式）：本地保存媒体一律走这里——预签名地址只有 1 小时
     * 有效，不适合做落盘。disposition=attachment 时响应头带文件名。
     * 200 流式返回文件内容；404/10004 不存在或无权；410/11309 文件已过期。
     */
    @Streaming
    @GET("files/{fileId}/content")
    suspend fun downloadContent(
        @Path("fileId") fileId: String,
        @Query("disposition") disposition: String? = null,
    ): Response<ResponseBody>
}

/** 取临时地址请求：expires_in 缺省 1 小时 */
@kotlinx.serialization.Serializable
data class PresignedUrlRequest(
    @kotlinx.serialization.SerialName("expires_in") val expiresIn: Int? = null,
)
