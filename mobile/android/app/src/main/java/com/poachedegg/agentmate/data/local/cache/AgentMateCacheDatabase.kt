package com.poachedegg.agentmate.data.local.cache

import androidx.room.Database
import androidx.room.RoomDatabase

/**
 * 离线缓存库（只做会话与消息的最近数据缓存，不做离线写入队列——离线期间
 * 不能发消息，没有需要补发的东西）。文件名固定为 agentmate_cache，
 * 备份与设备迁移规则（backup_rules / data_extraction_rules）按同名排除。
 */
@Database(
    entities = [
        CachedConversationEntity::class,
        CachedMessageEntity::class,
        CachedProfileEntity::class,
        CachedMediaEntity::class,
    ],
    version = 3,
    exportSchema = false,
)
abstract class AgentMateCacheDatabase : RoomDatabase() {

    abstract fun cacheDao(): AgentmateCacheDao

    abstract fun mediaCacheDao(): MediaCacheDao

    companion object {
        /** 库文件名：备份排除规则里按 db / -wal / -shm 三件套引用，改名要同步 */
        const val NAME = "agentmate_cache"

        /**
         * v1 → v2：新增账号资料表（cached_profile）。只建新表、不动会话与消息，
         * 已缓存的对话内容原样保留。
         */
        val MIGRATION_1_2 = object : androidx.room.migration.Migration(1, 2) {
            override fun migrate(db: androidx.sqlite.db.SupportSQLiteDatabase) {
                db.execSQL(
                    "CREATE TABLE IF NOT EXISTS `cached_profile` (" +
                        "`user_id` TEXT NOT NULL, " +
                        "`email` TEXT NOT NULL, " +
                        "`nickname` TEXT NOT NULL, " +
                        "`avatar_file_id` TEXT, " +
                        "`avatar_url` TEXT, " +
                        "PRIMARY KEY(`user_id`)" +
                        ")",
                )
            }
        }

        /**
         * v2 → v3：新增本地媒体登记表（cached_media）。只建新表、不动既有表，
         * 已缓存的对话与消息原样保留。
         */
        val MIGRATION_2_3 = object : androidx.room.migration.Migration(2, 3) {
            override fun migrate(db: androidx.sqlite.db.SupportSQLiteDatabase) {
                db.execSQL(
                    "CREATE TABLE IF NOT EXISTS `cached_media` (" +
                        "`file_id` TEXT NOT NULL, " +
                        "`kind` TEXT NOT NULL, " +
                        "`path` TEXT, " +
                        "`mime` TEXT, " +
                        "`size_bytes` INTEGER NOT NULL, " +
                        "`status` TEXT NOT NULL, " +
                        "`error_message` TEXT, " +
                        "`attempt_count` INTEGER NOT NULL, " +
                        "`last_access_at_ms` INTEGER NOT NULL, " +
                        "`created_at_ms` INTEGER NOT NULL, " +
                        "`updated_at_ms` INTEGER NOT NULL, " +
                        "PRIMARY KEY(`file_id`)" +
                        ")",
                )
                db.execSQL("CREATE INDEX IF NOT EXISTS `index_cached_media_status` ON `cached_media` (`status`)")
                db.execSQL(
                    "CREATE INDEX IF NOT EXISTS `index_cached_media_last_access_at_ms` " +
                        "ON `cached_media` (`last_access_at_ms`)",
                )
            }
        }
    }
}
