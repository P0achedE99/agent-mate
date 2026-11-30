package com.poachedegg.agentmate.ui.login

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.repository.AuthRepository
import com.poachedegg.agentmate.data.repository.SessionRestore
import com.poachedegg.agentmate.model.Device
import com.poachedegg.agentmate.model.User
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 登录页 ViewModel 单测：登录成功后的去向分流——普通账号进主界面，
 * 待改密码账号（must_change_password=true，邀请制首登/管理员重置后）进强制改密页。
 * Main 的装卸包住整个 runTest（同 AppViewModelTest 的说明）。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class LoginViewModelTest {

    private fun loginTest(block: suspend TestScope.() -> Unit): TestResult {
        Dispatchers.setMain(UnconfinedTestDispatcher())
        try {
            return runTest(UnconfinedTestDispatcher()) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 按预设结果返回登录成功/失败的仓库桩 */
    private class FakeAuthRepository(private val result: Result<User>?) : AuthRepository {
        override suspend fun login(email: String, password: String): Result<User> = result!!

        override suspend fun restoreSession(): SessionRestore = SessionRestore.Invalid

        override suspend fun logout() {}

        override suspend fun listDevices(): Result<List<Device>> = Result.failure(UnsupportedOperationException())

        override suspend fun revokeDevice(deviceId: String): Result<Unit> = Result.failure(UnsupportedOperationException())
    }

    private val normalUser = User(
        id = "u-1", email = "user@example.com", nickname = "user",
        avatarFileId = null, role = "user", mustChangePassword = false,
    )

    private val mustChangeUser = User(
        id = "u-2", email = "android-test@example.com", nickname = "android-test",
        avatarFileId = null, role = "user", mustChangePassword = true,
    )

    @Test
    fun `普通账号登录后目的地是主界面`() = loginTest {
        val vm = LoginViewModel(FakeAuthRepository(Result.success(normalUser)), SavedStateHandle())
        val destinations = mutableListOf<LoginDestination>()
        // UNDISPATCHED：先进入 collect 挂起，submit 的发射才不会因为无订阅者被丢弃
        val collector = launch(start = CoroutineStart.UNDISPATCHED) {
            vm.destination.collect { destinations.add(it) }
        }

        fillValidForm(vm)
        vm.submit()

        assertEquals(listOf(LoginDestination.Home), destinations)
        assertNull(vm.uiState.value.submitError)
        collector.cancel()
    }

    @Test
    fun `待改密码账号登录后目的地是强制改密页`() = loginTest {
        val vm = LoginViewModel(FakeAuthRepository(Result.success(mustChangeUser)), SavedStateHandle())
        val destinations = mutableListOf<LoginDestination>()
        val collector = launch(start = CoroutineStart.UNDISPATCHED) {
            vm.destination.collect { destinations.add(it) }
        }

        fillValidForm(vm)
        vm.submit()

        assertEquals(listOf(LoginDestination.ForceChangePassword), destinations)
        collector.cancel()
    }

    @Test
    fun `登录失败不发出目的地事件`() = loginTest {
        val vm = LoginViewModel(
            FakeAuthRepository(Result.failure(IllegalStateException("邮箱或密码不正确"))),
            SavedStateHandle(),
        )
        val destinations = mutableListOf<LoginDestination>()
        val collector = launch(start = CoroutineStart.UNDISPATCHED) {
            vm.destination.collect { destinations.add(it) }
        }

        fillValidForm(vm)
        vm.submit()

        assertEquals(0, destinations.size)
        assertEquals("邮箱或密码不正确", vm.uiState.value.submitError)
        collector.cancel()
    }

    /** 表单校验先于提交：填入合法邮箱与密码再 submit */
    private fun fillValidForm(vm: LoginViewModel) {
        vm.onEmailChange("user@example.com")
        vm.onPasswordChange("Password-123")
    }
}
