package com.poachedegg.agentmate.di

import android.content.Context
import androidx.room.Room
import com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore
import com.poachedegg.agentmate.data.local.cache.AgentMateCacheDatabase
import com.poachedegg.agentmate.data.local.cache.CacheUserIdPersistedStore
import com.poachedegg.agentmate.data.local.cache.CacheUserIdProvider
import com.poachedegg.agentmate.data.local.cache.CacheUserIdStore
import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.local.cache.RoomAccountProfileCacheStore
import com.poachedegg.agentmate.data.local.cache.RoomConversationCacheStore
import com.poachedegg.agentmate.data.local.cache.UserCacheUserIdProvider
import com.poachedegg.agentmate.data.network.ConnectivityNetworkStatus
import com.poachedegg.agentmate.data.network.NetworkStatus
import dagger.Binds
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import javax.inject.Singleton

/** 离线缓存（Room）与网络状态监听的装配 */
@Module
@InstallIn(SingletonComponent::class)
abstract class CacheModule {

    @Binds
    abstract fun bindConversationCacheStore(impl: RoomConversationCacheStore): ConversationCacheStore

    @Binds
    abstract fun bindAccountProfileCacheStore(impl: RoomAccountProfileCacheStore): AccountProfileCacheStore

    @Binds
    abstract fun bindMediaCacheStore(
        impl: com.poachedegg.agentmate.data.local.cache.RoomMediaCacheStore,
    ): com.poachedegg.agentmate.data.local.cache.MediaCacheStore

    @Binds
    abstract fun bindCacheUserIdProvider(impl: UserCacheUserIdProvider): CacheUserIdProvider

    @Binds
    abstract fun bindCacheUserIdPersistedStore(impl: CacheUserIdStore): CacheUserIdPersistedStore

    /** 界面 / ViewModel 只依赖网络状态抽象，系统回调细节留在实现类 */
    @Binds
    abstract fun bindNetworkStatus(impl: ConnectivityNetworkStatus): NetworkStatus

    /** 离线模式的单一事实来源：网络断开 或 冷启动恢复失败（各页面离线表现从这里出发） */
    @Binds
    abstract fun bindOfflineMode(
        impl: com.poachedegg.agentmate.data.network.ConversationOfflineMode,
    ): com.poachedegg.agentmate.data.network.OfflineMode

    companion object {
        /**
         * 缓存库单例。不做迁移降级兜底：正式迁移逐版补齐（缓存库可以毁重建，
         * 但不悄悄毁——迁移缺口应当在开发期暴露）。
         */
        @Provides
        @Singleton
        fun provideAgentMateCacheDatabase(@ApplicationContext context: Context): AgentMateCacheDatabase =
            Room.databaseBuilder(context, AgentMateCacheDatabase::class.java, AgentMateCacheDatabase.NAME)
                .addMigrations(AgentMateCacheDatabase.MIGRATION_1_2, AgentMateCacheDatabase.MIGRATION_2_3)
                .build()

        @Provides
        @Singleton
        fun provideAgentmateCacheDao(db: AgentMateCacheDatabase): com.poachedegg.agentmate.data.local.cache.AgentmateCacheDao =
            db.cacheDao()

        @Provides
        @Singleton
        fun provideMediaCacheDao(db: AgentMateCacheDatabase): com.poachedegg.agentmate.data.local.cache.MediaCacheDao =
            db.mediaCacheDao()
    }
}
