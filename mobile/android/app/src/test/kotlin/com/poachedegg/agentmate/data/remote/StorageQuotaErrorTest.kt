package com.poachedegg.agentmate.data.remote

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 上传超存储总额（413/11310）的判定：确定性失败不重试。各上传入口（对话
 * 附件、知识库、用户与智能体头像、速记录音）都经 [ApiException
 * .isStorageQuotaExceeded] 识别，但引导策略不同——速记录音跳「去清理」、
 * 对话附件移除待发项、智能体头像只补指引文案（跳走会丢编辑草稿）。
 */
class StorageQuotaErrorTest {

    @Test
    fun `业务码11310与退化后的413都判定为超限`() {
        // 标准形态：413 + 业务码 11310
        assertTrue(
            ApiException(businessCode = STORAGE_QUOTA_CODE, message = "存储空间不足（已用 499.9 / 500 MB），请清理后再试", httpStatus = 413)
                .isStorageQuotaExceeded(),
        )
        // 错误体解析失败时 businessCode 退化为 HTTP 状态码，仍是 413 超限
        assertTrue(
            ApiException(businessCode = 413, message = "存储空间不足", httpStatus = 413).isStorageQuotaExceeded(),
        )
    }

    @Test
    fun `其它413与普通业务错误不误判`() {
        // JSON 接口的请求体过大（10008）与存储额度无关
        assertFalse(
            ApiException(businessCode = BODY_TOO_LARGE_CODE, message = "请求体过大（超过 1 MB）", httpStatus = 413)
                .isStorageQuotaExceeded(),
        )
        // 非 413 的普通失败
        assertFalse(
            ApiException(businessCode = 13300, message = "网络开小差了", httpStatus = null).isStorageQuotaExceeded(),
        )
        assertFalse(
            ApiException(businessCode = 500, message = "服务器开小差了", httpStatus = 500).isStorageQuotaExceeded(),
        )
    }
}
