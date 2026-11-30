package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement

/**
 * 统一响应包：`{code, message, data}`，`code` 为 0 表示成功，
 * 非 0 时 `message` 是可直接展示给用户的中文说明。
 * 成功且无数据的接口 `data` 为 null 或缺省，因此用可空泛型。
 */
@Serializable
data class ApiEnvelope<T>(
    val code: Int,
    val message: String,
    val data: T? = null,
)

/** 错误响应体解析用：`data` 结构随业务变化，这里只关心 code 与 message */
typealias ErrorEnvelope = ApiEnvelope<JsonElement?>

/** 分页数据：`{list, total, page, page_size}` */
@Serializable
data class PageData<T>(
    val list: List<T>,
    val total: Int,
    val page: Int,
    val page_size: Int,
)
