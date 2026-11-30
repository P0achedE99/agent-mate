package com.poachedegg.agentmate.di

import android.content.Context
import com.poachedegg.agentmate.widgets.DirectTodoWidgetChangeSignal
import com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal
import com.poachedegg.agentmate.widgets.WidgetSuggestionCache
import com.poachedegg.agentmate.widgets.WidgetSuggestionStore
import com.poachedegg.agentmate.widgets.WidgetTodoPresence
import com.poachedegg.agentmate.widgets.WidgetTodoSnapshotStore
import com.poachedegg.agentmate.widgets.WidgetTodoSnapshotStoreImpl
import com.poachedegg.agentmate.widgets.WidgetVoiceNoteCache
import com.poachedegg.agentmate.widgets.WidgetVoiceNoteStore
import com.poachedegg.agentmate.widgets.todoWidgetIds
import dagger.Binds
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import javax.inject.Singleton

/** 小组件的接口绑定：推荐问题缓存、待办快照缓存、待办变化信号与桌面在场判定 */
@Module
@InstallIn(SingletonComponent::class)
abstract class WidgetModule {

    @Binds
    abstract fun bindWidgetSuggestionCache(impl: WidgetSuggestionStore): WidgetSuggestionCache

    @Binds
    abstract fun bindWidgetVoiceNoteCache(impl: WidgetVoiceNoteStore): WidgetVoiceNoteCache

    @Binds
    abstract fun bindWidgetTodoSnapshotStore(impl: WidgetTodoSnapshotStoreImpl): WidgetTodoSnapshotStore

    @Binds
    abstract fun bindTodoWidgetChangeSignal(impl: DirectTodoWidgetChangeSignal): TodoWidgetChangeSignal

    companion object {
        /** 桌面上是否还有待办小组件（编排器用它早退，避免移除后周期任务白跑） */
        @Provides
        @Singleton
        fun provideWidgetTodoPresence(@ApplicationContext context: Context): WidgetTodoPresence =
            WidgetTodoPresence { todoWidgetIds(context).isNotEmpty() }
    }
}
