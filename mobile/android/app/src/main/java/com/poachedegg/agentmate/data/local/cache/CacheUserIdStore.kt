package com.poachedegg.agentmate.data.local.cache

import android.content.Context
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import dagger.hilt.android.qualifiers.ApplicationContext
import javax.inject.Inject
import javax.inject.Singleton
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map

private val Context.cacheUserIdStore by preferencesDataStore(name = "cache_user")

/**
 * 持久化的缓存归属用户 ID 存取：登录 / 启动恢复 / 资料写穿拿到当前用户时落盘，
 * 离线冷启动（/users/me 不可达）也能据此读出自己的缓存——否则冷启动离线
 * 模式会因为没有归属用户而读不到任何内容。只存一个不敏感的 ID（对话内容在
 * Room 库，另行排除备份）；登出/换账号时由 [UserCacheUserIdProvider.invalidate]
 * 一并清除。
 */
interface CacheUserIdPersistedStore {

    /** 读不到（未解析过 / 文件损坏）返回 null，调用方维持未解析态 */
    suspend fun read(): String?

    suspend fun write(userId: String)

    suspend fun clear()
}

@Singleton
class CacheUserIdStore @Inject constructor(
    @ApplicationContext private val context: Context,
) : CacheUserIdPersistedStore {

    override suspend fun read(): String? = runCatching {
        context.cacheUserIdStore.data.map { it[KEY_USER_ID] }.first()
    }.getOrNull()

    override suspend fun write(userId: String) {
        runCatching { context.cacheUserIdStore.edit { it[KEY_USER_ID] = userId } }
    }

    override suspend fun clear() {
        runCatching { context.cacheUserIdStore.edit { it.remove(KEY_USER_ID) } }
    }

    private companion object {
        val KEY_USER_ID = stringPreferencesKey("user_id")
    }
}

/** 内存实现：仅用于单元测试（JVM 单测没有 Android Context，无法起真实 DataStore） */
class InMemoryCacheUserIdPersistedStore(initial: String? = null) : CacheUserIdPersistedStore {

    @Volatile
    private var value: String? = initial

    override suspend fun read(): String? = value

    override suspend fun write(userId: String) {
        value = userId
    }

    override suspend fun clear() {
        value = null
    }
}
