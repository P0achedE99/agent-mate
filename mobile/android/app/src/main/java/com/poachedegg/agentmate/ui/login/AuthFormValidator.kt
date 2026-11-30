package com.poachedegg.agentmate.ui.login

/**
 * 认证相关表单的校验规则（纯 Kotlin，便于单元测试）。
 * 错误用枚举表示，字符串映射放在 UI 层。
 */
object AuthFormValidator {

    const val PASSWORD_MIN = 8
    const val PASSWORD_MAX = 64
    const val NICKNAME_MAX = 32
    const val NAME_MAX = 64
    const val DESCRIPTION_MAX = 200

    // 实用型邮箱格式：本地部分 + @ + 域名，够拦截绝大多数输错，不追求 RFC 完备
    private val EMAIL_REGEX = Regex("^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}$")

    fun validateEmail(raw: String): EmailError? {
        val value = raw.trim()
        if (value.isEmpty()) return EmailError.REQUIRED
        if (!EMAIL_REGEX.matches(value)) return EmailError.FORMAT
        return null
    }

    fun validatePassword(raw: String): PasswordError? {
        if (raw.isEmpty()) return PasswordError.REQUIRED
        if (raw.length < PASSWORD_MIN || raw.length > PASSWORD_MAX) return PasswordError.LENGTH
        return null
    }

    fun validateConfirmPassword(password: String, confirm: String): ConfirmError? {
        if (confirm.isEmpty()) return ConfirmError.REQUIRED
        if (confirm != password) return ConfirmError.MISMATCH
        return null
    }

    /** 可选字段：空值合法，非空时校验长度 */
    fun validateNickname(raw: String): NicknameError? {
        if (raw.trim().length > NICKNAME_MAX) return NicknameError.LENGTH
        return null
    }

    fun validateInviteCode(raw: String): InviteCodeError? {
        if (raw.isBlank()) return InviteCodeError.REQUIRED
        return null
    }

    enum class EmailError { REQUIRED, FORMAT }

    enum class PasswordError { REQUIRED, LENGTH }

    enum class ConfirmError { REQUIRED, MISMATCH }

    enum class NicknameError { LENGTH }

    enum class InviteCodeError { REQUIRED }
}
