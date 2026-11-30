package com.poachedegg.agentmate.notifications

import android.content.Context
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import com.poachedegg.agentmate.data.remote.dto.AppNotification
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.serialization.builtins.serializer
import javax.inject.Inject
import javax.inject.Singleton

/** 进程级 DataStore 单例（独立文件，避免与其他偏好存储同文件多实例） */
private val Context.reminderSnapshotStore by preferencesDataStore(name = "reminder_snapshot")
private val Context.notificationSeenStore by preferencesDataStore(name = "notification_seen")

/** 提醒闹钟本地快照的存取（开机重排的依据；只存任务 id / 标题 / 备注 / 提醒时间） */
interface ReminderSnapshotStore {
    val snapshot: Flow<List<ReminderSnapshotItem>>

    suspend fun replace(items: List<ReminderSnapshotItem>)
}

@Singleton
class DataStoreReminderSnapshotStore @Inject constructor(
    @ApplicationContext private val context: Context,
) : ReminderSnapshotStore {
    private object Keys {
        val items = stringPreferencesKey("reminder_snapshot_items")
    }

    override val snapshot: Flow<List<ReminderSnapshotItem>> =
        context.reminderSnapshotStore.data.map { prefs ->
            deserializeReminderSnapshot(prefs[Keys.items].orEmpty())
        }

    override suspend fun replace(items: List<ReminderSnapshotItem>) {
        context.reminderSnapshotStore.edit { it[Keys.items] = serializeReminderSnapshot(items) }
    }
}

/** 后台补拉记录的「上次见到的通知」：见过 id 列表 + 最近一次的创建时间原文 */
data class SeenNotifications(
    val ids: List<String> = emptyList(),
    val lastCreatedAt: String? = null,
)

interface NotificationSeenStore {
    suspend fun load(): SeenNotifications

    suspend fun record(ids: List<String>, lastCreatedAt: String?)
}

@Singleton
class DataStoreNotificationSeenStore @Inject constructor(
    @ApplicationContext private val context: Context,
) : NotificationSeenStore {
    private object Keys {
        val ids = stringPreferencesKey("seen_notification_ids")
        val lastCreatedAt = stringPreferencesKey("seen_last_created_at")
    }

    override suspend fun load(): SeenNotifications {
        val prefs = context.notificationSeenStore.data.first()
        return SeenNotifications(
            ids = deserializeSeenIds(prefs[Keys.ids].orEmpty()),
            lastCreatedAt = prefs[Keys.lastCreatedAt],
        )
    }

    override suspend fun record(ids: List<String>, lastCreatedAt: String?) {
        context.notificationSeenStore.edit { prefs ->
            prefs[Keys.ids] = serializeSeenIds(ids)
            if (lastCreatedAt != null) prefs[Keys.lastCreatedAt] = lastCreatedAt
        }
    }
}

// ---- seen ids 的 JSON 序列化（字符串数组；解析失败回空集，绝不让坏数据卡死补拉） ----

private val seenJson = kotlinx.serialization.json.Json {
    ignoreUnknownKeys = true
}

private val stringListSerializer = kotlinx.serialization.builtins.ListSerializer(String.serializer())

fun serializeSeenIds(ids: List<String>): String =
    seenJson.encodeToString(stringListSerializer, ids)

fun deserializeSeenIds(text: String): List<String> = runCatching {
    seenJson.decodeFromString(stringListSerializer, text)
}.getOrDefault(emptyList())

/** 补拉用的「新通知」过滤 + 见过集合更新（纯逻辑见 NotificationSeenLogic） */
suspend fun loadUnseenNotifications(
    store: NotificationSeenStore,
    fetched: List<AppNotification>,
): Pair<List<AppNotification>, SeenNotifications> {
    val seen = store.load()
    val unseen = filterNewNotifications(fetched, seen.ids.toSet())
    val latestCreatedAt = fetched.maxOfOrNull { it.createdAt } ?: seen.lastCreatedAt
    val updatedIds = mergeSeenIds(seen.ids, fetched.map { it.id })
    return unseen to SeenNotifications(updatedIds, latestCreatedAt)
}
