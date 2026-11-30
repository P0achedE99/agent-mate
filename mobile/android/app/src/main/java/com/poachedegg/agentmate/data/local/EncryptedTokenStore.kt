package com.poachedegg.agentmate.data.local

import android.content.Context
import android.content.SharedPreferences
import androidx.security.crypto.EncryptedSharedPreferences
import androidx.security.crypto.MasterKey
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.network.TokenStore
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.withContext
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 令牌加密存储：基于 androidx security-crypto 的 EncryptedSharedPreferences。
 * 刷新令牌按要求只存加密文件，不落明文。
 *
 * 主密钥在 Keystore 里不随备份迁移：换机恢复后密文解不开会抛异常。这里首次
 * 打不开就删掉该文件重开（令牌视为已清空，用户重新登录），不让应用崩溃；
 * 正常路径下备份规则已排除该文件，不会走到这里。
 */
@Singleton
class EncryptedTokenStore @Inject constructor(
    @ApplicationContext private val context: Context,
) : TokenStore {

    private val _state = MutableStateFlow<TokenPair?>(null)
    override val state: StateFlow<TokenPair?> = _state

    @Volatile
    private var cached: SharedPreferences? = null

    private fun openPrefs(): SharedPreferences {
        cached?.let { return it }
        return synchronized(this) {
            cached?.let { return it }
            val created = try {
                createPrefs()
            } catch (e: Exception) {
                // 密钥丢失/密文损坏：删文件重开，令牌视为已清空（用户重新登录）
                context.deleteSharedPreferences(PREFS_NAME)
                createPrefs()
            }
            cached = created
            created
        }
    }

    private fun createPrefs(): SharedPreferences {
        val masterKey = MasterKey.Builder(context)
            .setKeyScheme(MasterKey.KeyScheme.AES256_GCM)
            .build()
        return EncryptedSharedPreferences.create(
            context,
            PREFS_NAME,
            masterKey,
            EncryptedSharedPreferences.PrefKeyEncryptionScheme.AES256_SIV,
            EncryptedSharedPreferences.PrefValueEncryptionScheme.AES256_GCM,
        )
    }

    override suspend fun read(): TokenPair? = withContext(Dispatchers.IO) {
        val access = openPrefs().getString(KEY_ACCESS, null)
        val refresh = openPrefs().getString(KEY_REFRESH, null)
        val pair = if (access != null && refresh != null) TokenPair(access, refresh) else null
        _state.value = pair
        pair
    }

    override suspend fun save(pair: TokenPair) = withContext(Dispatchers.IO) {
        openPrefs().edit()
            .putString(KEY_ACCESS, pair.accessToken)
            .putString(KEY_REFRESH, pair.refreshToken)
            .apply()
        _state.value = pair
        Unit
    }

    override suspend fun clear() = withContext(Dispatchers.IO) {
        openPrefs().edit().clear().apply()
        _state.value = null
        Unit
    }

    private companion object {
        const val PREFS_NAME = "agentmate_secure_prefs"
        const val KEY_ACCESS = "access_token"
        const val KEY_REFRESH = "refresh_token"
    }
}
