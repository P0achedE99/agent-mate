package com.poachedegg.agentmate.di

import com.poachedegg.agentmate.data.local.EncryptedTokenStore
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.repository.AgentCapabilityRepository
import com.poachedegg.agentmate.data.repository.AgentCapabilityRepositoryImpl
import com.poachedegg.agentmate.data.repository.AgentFamiliarityRepository
import com.poachedegg.agentmate.data.repository.AgentFamiliarityRepositoryImpl
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.AgentRepositoryImpl
import com.poachedegg.agentmate.data.repository.AppearanceRepository
import com.poachedegg.agentmate.data.repository.AppearanceRepositoryImpl
import com.poachedegg.agentmate.data.repository.AuthRepository
import com.poachedegg.agentmate.data.repository.AuthRepositoryImpl
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.repository.ConversationRepositoryImpl
import com.poachedegg.agentmate.data.repository.FinanceRepository
import com.poachedegg.agentmate.data.repository.FinanceRepositoryImpl
import com.poachedegg.agentmate.data.repository.MemoryRepository
import com.poachedegg.agentmate.data.repository.MemoryRepositoryImpl
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.data.repository.ProviderRepositoryImpl
import com.poachedegg.agentmate.data.repository.TodoRepository
import com.poachedegg.agentmate.data.repository.TodoRepositoryImpl
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.data.repository.UserRepositoryImpl
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.data.sync.SyncEventSource
import dagger.Binds
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import java.time.ZoneId
import javax.inject.Singleton

/** 仓库与令牌存储的接口绑定 */
@Module
@InstallIn(SingletonComponent::class)
abstract class DataModule {

    /** 刷新令牌走加密存储 */
    @Binds
    abstract fun bindTokenStore(impl: EncryptedTokenStore): TokenStore

    @Binds
    abstract fun bindAuthRepository(impl: AuthRepositoryImpl): AuthRepository

    @Binds
    abstract fun bindUserRepository(impl: UserRepositoryImpl): UserRepository

    @Binds
    abstract fun bindUserPreferenceRepository(
        impl: com.poachedegg.agentmate.data.repository.UserPreferenceRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.UserPreferenceRepository

    @Binds
    abstract fun bindProviderRepository(impl: ProviderRepositoryImpl): ProviderRepository

    @Binds
    abstract fun bindAgentRepository(impl: AgentRepositoryImpl): AgentRepository

    @Binds
    abstract fun bindAgentFamiliarityRepository(
        impl: AgentFamiliarityRepositoryImpl,
    ): AgentFamiliarityRepository

    @Binds
    abstract fun bindAgentCapabilityRepository(
        impl: AgentCapabilityRepositoryImpl,
    ): AgentCapabilityRepository

    @Binds
    abstract fun bindConversationRepository(impl: ConversationRepositoryImpl): ConversationRepository

    /** 同一实现的双接口绑定：离线感知读取（写穿与缓存读取都在 impl 里） */
    @Binds
    abstract fun bindOfflineConversationRepository(
        impl: ConversationRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.OfflineConversationRepository

    @Binds
    abstract fun bindUsageRepository(
        impl: com.poachedegg.agentmate.data.repository.UsageRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.UsageRepository

    @Binds
    abstract fun bindMemoryRepository(impl: MemoryRepositoryImpl): MemoryRepository

    @Binds
    abstract fun bindAppearanceRepository(impl: AppearanceRepositoryImpl): AppearanceRepository

    /** 界面层只依赖同步事件源抽象 */
    @Binds
    abstract fun bindSyncEventSource(impl: SyncChannelManager): SyncEventSource

    /** 同步通道面向 SSE 传输抽象注入 */
    @Binds
    abstract fun bindSseTransport(impl: com.poachedegg.agentmate.data.remote.SseClient): com.poachedegg.agentmate.data.remote.SseTransport

    @Binds
    abstract fun bindTodoRepository(impl: TodoRepositoryImpl): TodoRepository

    @Binds
    abstract fun bindFinanceRepository(impl: FinanceRepositoryImpl): FinanceRepository

    @Binds
    abstract fun bindAutomationRepository(
        impl: com.poachedegg.agentmate.data.repository.AutomationRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.AutomationRepository

    @Binds
    abstract fun bindAgentTaskRepository(
        impl: com.poachedegg.agentmate.data.repository.AgentTaskRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.AgentTaskRepository

    @Binds
    abstract fun bindKnowledgeRepository(
        impl: com.poachedegg.agentmate.data.repository.KnowledgeRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.KnowledgeRepository

    @Binds
    abstract fun bindSkillRepository(
        impl: com.poachedegg.agentmate.data.repository.SkillRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.SkillRepository

    @Binds
    abstract fun bindAccountRepository(
        impl: com.poachedegg.agentmate.data.repository.AccountRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.AccountRepository

    /** 导出草稿先落应用缓存目录 */
    @Binds
    abstract fun bindExportCache(
        impl: com.poachedegg.agentmate.data.repository.CacheDirExportCache,
    ): com.poachedegg.agentmate.data.repository.ExportCache

    /** 导出交付：草稿写到用户选的目标位置（实现持 Context，VM 只传字符串） */
    @Binds
    abstract fun bindExportDelivery(
        impl: com.poachedegg.agentmate.data.repository.ContentResolverExportDelivery,
    ): com.poachedegg.agentmate.data.repository.ExportDelivery

    /** 注销后的本地清理：注销页与应用级 15201 信号共用 */
    @Binds
    abstract fun bindAccountLocalCleanup(
        impl: com.poachedegg.agentmate.data.repository.AccountLocalCleanupImpl,
    ): com.poachedegg.agentmate.data.repository.AccountLocalCleanup

    @Binds
    abstract fun bindNotificationRepository(
        impl: com.poachedegg.agentmate.data.repository.NotificationRepositoryImpl,
    ): com.poachedegg.agentmate.data.repository.NotificationRepository

    /** 通知：渠道 / 深链映射见 notifications 包，这里只做实现绑定 */
    @Binds
    abstract fun bindSystemNotifier(
        impl: com.poachedegg.agentmate.notifications.AndroidSystemNotifier,
    ): com.poachedegg.agentmate.notifications.SystemNotifier

    /** 主动消息提示（T1）：抽象面向 AppViewModel，实现带 Context 取文案 */
    @Binds
    abstract fun bindAppendedMessages(
        impl: com.poachedegg.agentmate.notifications.AppendedMessageNotifier,
    ): com.poachedegg.agentmate.notifications.AppendedMessages

    @Binds
    abstract fun bindReminderAlarmScheduler(
        impl: com.poachedegg.agentmate.notifications.AndroidReminderAlarmScheduler,
    ): com.poachedegg.agentmate.notifications.ReminderAlarmScheduler

    @Binds
    abstract fun bindExactAlarmCapability(
        impl: com.poachedegg.agentmate.notifications.AndroidExactAlarmCapability,
    ): com.poachedegg.agentmate.notifications.ExactAlarmCapability

    @Binds
    abstract fun bindReminderSnapshotStore(
        impl: com.poachedegg.agentmate.notifications.DataStoreReminderSnapshotStore,
    ): com.poachedegg.agentmate.notifications.ReminderSnapshotStore

    @Binds
    abstract fun bindNotificationSeenStore(
        impl: com.poachedegg.agentmate.notifications.DataStoreNotificationSeenStore,
    ): com.poachedegg.agentmate.notifications.NotificationSeenStore

    @Binds
    abstract fun bindNotificationGateStore(
        impl: com.poachedegg.agentmate.notifications.PreferencesNotificationGateStore,
    ): com.poachedegg.agentmate.notifications.NotificationGateStore

    @Binds
    abstract fun bindBackgroundSyncController(
        impl: com.poachedegg.agentmate.notifications.WorkManagerBackgroundSync,
    ): com.poachedegg.agentmate.notifications.BackgroundSyncController

    companion object {
        /** 待办 / 记账页的时间换算统一用设备时区；注入以便单测固定 */
        @Provides
        @Singleton
        fun provideZoneId(): ZoneId = ZoneId.systemDefault()
    }
}
