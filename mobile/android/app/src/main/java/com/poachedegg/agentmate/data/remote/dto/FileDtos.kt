package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.Serializable

/** 上传文件用途：image 图片、document 文档、avatar 头像、audio 音频 */
@Serializable
enum class FilePurposeDto {
    @kotlinx.serialization.SerialName("image") IMAGE,
    @kotlinx.serialization.SerialName("document") DOCUMENT,
    @kotlinx.serialization.SerialName("avatar") AVATAR,
    @kotlinx.serialization.SerialName("audio") AUDIO,
}

/** 文件元数据（对象本体存于 MinIO） */
@Serializable
data class FileDto(
    val id: String,
    @kotlinx.serialization.SerialName("file_name") val fileName: String,
    @kotlinx.serialization.SerialName("mime_type") val mimeType: String,
    @kotlinx.serialization.SerialName("size_bytes") val sizeBytes: Long,
    val purpose: FilePurposeDto,
    @kotlinx.serialization.SerialName("created_at") val createdAt: String,
)

/** 预签名临时访问地址 */
@Serializable
data class FileAccessUrlDto(
    val url: String,
    @kotlinx.serialization.SerialName("expires_at") val expiresAt: String,
)
