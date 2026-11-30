package com.poachedegg.agentmate.ui.login

import com.poachedegg.agentmate.ui.login.AuthFormValidator.ConfirmError
import com.poachedegg.agentmate.ui.login.AuthFormValidator.EmailError
import com.poachedegg.agentmate.ui.login.AuthFormValidator.InviteCodeError
import com.poachedegg.agentmate.ui.login.AuthFormValidator.NicknameError
import com.poachedegg.agentmate.ui.login.AuthFormValidator.PasswordError
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** 认证表单校验规则：邮箱格式、密码长度、确认密码、昵称与邀请码 */
class AuthFormValidatorTest {

    @Test
    fun `邮箱为空提示必填`() {
        assertEquals(EmailError.REQUIRED, AuthFormValidator.validateEmail(""))
        assertEquals(EmailError.REQUIRED, AuthFormValidator.validateEmail("   "))
    }

    @Test
    fun `邮箱格式错误提示格式错误`() {
        assertEquals(EmailError.FORMAT, AuthFormValidator.validateEmail("plain"))
        assertEquals(EmailError.FORMAT, AuthFormValidator.validateEmail("a@b"))
        assertEquals(EmailError.FORMAT, AuthFormValidator.validateEmail("a@b."))
        assertEquals(EmailError.FORMAT, AuthFormValidator.validateEmail("@example.com"))
    }

    @Test
    fun `合法邮箱通过`() {
        assertNull(AuthFormValidator.validateEmail("uitest@agentmate.local"))
        assertNull(AuthFormValidator.validateEmail("  user@example.com  "))
    }

    @Test
    fun `密码为空提示必填`() {
        assertEquals(PasswordError.REQUIRED, AuthFormValidator.validatePassword(""))
    }

    @Test
    fun `密码长度越界提示长度错误`() {
        assertEquals(PasswordError.LENGTH, AuthFormValidator.validatePassword("1234567"))
        assertEquals(PasswordError.LENGTH, AuthFormValidator.validatePassword("x".repeat(65)))
    }

    @Test
    fun `合法密码通过`() {
        assertNull(AuthFormValidator.validatePassword("12345678"))
        assertNull(AuthFormValidator.validatePassword("a-long-passphrase"))
    }

    @Test
    fun `确认密码为空提示必填`() {
        assertEquals(ConfirmError.REQUIRED, AuthFormValidator.validateConfirmPassword("12345678", ""))
    }

    @Test
    fun `两次密码不一致提示不一致`() {
        assertEquals(ConfirmError.MISMATCH, AuthFormValidator.validateConfirmPassword("12345678", "12345679"))
    }

    @Test
    fun `确认密码一致通过`() {
        assertNull(AuthFormValidator.validateConfirmPassword("12345678", "12345678"))
    }

    @Test
    fun `昵称为空合法（可选字段）超长报错`() {
        assertNull(AuthFormValidator.validateNickname(""))
        assertNull(AuthFormValidator.validateNickname("小A"))
        assertEquals(NicknameError.LENGTH, AuthFormValidator.validateNickname("n".repeat(33)))
    }

    @Test
    fun `邀请码为空提示必填`() {
        assertEquals(InviteCodeError.REQUIRED, AuthFormValidator.validateInviteCode(""))
        assertEquals(InviteCodeError.REQUIRED, AuthFormValidator.validateInviteCode("   "))
        assertNull(AuthFormValidator.validateInviteCode("9f2c-4b7a-invite"))
    }
}
