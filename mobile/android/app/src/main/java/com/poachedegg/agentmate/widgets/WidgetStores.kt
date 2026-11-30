package com.poachedegg.agentmate.widgets

import android.content.Context
import android.content.SharedPreferences
import androidx.core.content.edit
import dagger.hilt.android.qualifiers.ApplicationContext
import java.security.MessageDigest
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 小组件的本地缓存（SharedPreferences，普通明文即可：里面只有推荐问题与
 * 待办标题快照，没有密钥——会话失效提示只存刷新令牌的 SHA-256 摘要，
 * 不存令牌原文，且已从系统备份中排除）。小组件 Provider 在主线程同步读取
 * （数据量很小），应用侧异步写入；推荐问题写入 / 清空后立即重绘对应小组件，
 * 不依赖系统更新周期。
 */
/** 小组件缓存的 SharedPreferences 文件名（入口防伪 nonce 也存这里） */
internal const val WIDGET_PREFS_NAME = "widget_cache"
private const val WIDGET_PREFS = WIDGET_PREFS_NAME
private const val KEY_SUGGESTIONS = "ask_suggestions"
private const val KEY_VOICE_NOTE_LAST = "voice_note_last"
private const val KEY_TODO_SNAPSHOT = "todo_snapshot"
private const val KEY_TODO_LOGGED_OUT_DIGEST = "todo_logged_out_digest"

/**
 * 「问智能体」小组件的推荐问题缓存：应用前台时写；写入 / 清空后都重绘桌面
 * 小组件（「先加小组件后打开应用」「登出清缓存」两种时序都靠它即时收敛）。
 */
interface WidgetSuggestionCache {
    suspend fun write(questions: List<String>)

    /** 登出换账号时清空（不跨账号复用） */
    suspend fun clear()

    companion object {
        /** 测试与无需真实缓存的场合用的空实现 */
        val NONE: WidgetSuggestionCache = object : WidgetSuggestionCache {
            override suspend fun write(questions: List<String>) = Unit
            override suspend fun clear() = Unit
        }
    }
}

@Singleton
class WidgetSuggestionStore @Inject constructor(
    @ApplicationContext private val context: Context,
) : WidgetSuggestionCache {

    private val prefs: SharedPreferences
        get() = context.getSharedPreferences(WIDGET_PREFS, Context.MODE_PRIVATE)

    override suspend fun write(questions: List<String>) {
        val selected = selectWidgetSuggestions(questions)
        prefs.edit {
            if (selected.isEmpty()) {
                remove(KEY_SUGGESTIONS)
            } else {
                putString(KEY_SUGGESTIONS, WidgetSuggestionCodec.encode(selected))
            }
        }
        updateAskAgentWidgets(context)
    }

    override suspend fun clear() {
        prefs.edit { remove(KEY_SUGGESTIONS) }
        updateAskAgentWidgets(context)
    }

    /** 小组件 Provider 同步读取；无缓存返回空列表（只显示「提问」按钮） */
    fun readSync(): List<String> = WidgetSuggestionCodec.decode(prefs.getString(KEY_SUGGESTIONS, null))
}

/**
 * 待办小组件的快照缓存抽象：刷新协调器写，Provider 与 RemoteViewsService 同步读。
 * 抽出接口是为了协调器的编排（会话守卫 / 乐观回写）可以在 JVM 上单测。
 */
interface WidgetTodoSnapshotStore {
    fun write(snapshot: WidgetTodoSnapshot)

    /** 无缓存或损坏数据按空快照处理（显示空态而不是残留旧数据） */
    fun readSync(): WidgetTodoSnapshot

    /**
     * 「会话实际已失效」的持久提示：小组件刷新路径遇刷新令牌失效时**不清本地
     * 令牌**（登出仍由应用自身路径处理），但没有这个标记小组件会一直拿旧快照
     * 显示成列表态。只存刷新令牌的 SHA-256 摘要（不落令牌原文）；比对时对
     * 当前令牌取同样的摘要。
     */
    fun markLoggedOutHint(refreshToken: String)

    fun clearLoggedOutHint()

    /** 当前刷新令牌是否就是失效发生时的那一枚（令牌为 null 恒为 false） */
    fun loggedOutHintMatches(refreshToken: String?): Boolean
}

/** 刷新令牌的摘要（纯函数，JVM 单测覆盖）：只存摘要不存原文 */
internal fun loggedOutTokenDigest(refreshToken: String): String =
    MessageDigest.getInstance("SHA-256")
        .digest(refreshToken.toByteArray(Charsets.UTF_8))
        .joinToString("") { "%02x".format(it) }

@Singleton
class WidgetTodoSnapshotStoreImpl @Inject constructor(
    @ApplicationContext private val context: Context,
) : WidgetTodoSnapshotStore {

    private val prefs: SharedPreferences
        get() = context.getSharedPreferences(WIDGET_PREFS, Context.MODE_PRIVATE)

    override fun write(snapshot: WidgetTodoSnapshot) {
        prefs.edit { putString(KEY_TODO_SNAPSHOT, WidgetTodoSnapshotCodec.encode(snapshot)) }
    }

    override fun readSync(): WidgetTodoSnapshot =
        WidgetTodoSnapshotCodec.decode(prefs.getString(KEY_TODO_SNAPSHOT, null)) ?: WidgetTodoSnapshot()

    override fun markLoggedOutHint(refreshToken: String) {
        prefs.edit { putString(KEY_TODO_LOGGED_OUT_DIGEST, loggedOutTokenDigest(refreshToken)) }
    }

    override fun clearLoggedOutHint() {
        prefs.edit { remove(KEY_TODO_LOGGED_OUT_DIGEST) }
    }

    override fun loggedOutHintMatches(refreshToken: String?): Boolean {
        if (refreshToken == null) return false
        val stored = prefs.getString(KEY_TODO_LOGGED_OUT_DIGEST, null) ?: return false
        // 常数时间比较（P3）：不因逐字符提前返回而泄漏摘要前缀
        return MessageDigest.isEqual(
            stored.toByteArray(Charsets.UTF_8),
            loggedOutTokenDigest(refreshToken).toByteArray(Charsets.UTF_8),
        )
    }
}

/**
 * 「口述速记」小组件的「最近一条速记」缓存：速记列表刷新、新建/保存/修改/
 * 删除速记成功后由仓库写入，写入即重绘桌面小组件；登出时清空，不跨账号复用。
 */
interface WidgetVoiceNoteCache {
    fun write(note: WidgetLastVoiceNote)

    /** 仅当缓存里正是该条速记时更新（详情页改标题等场景，避免把旧速记顶成最新） */
    fun updateIfMatches(note: WidgetLastVoiceNote)

    /**
     * 仅当缓存里正是该条速记时清空（删除了最近一条速记）。**清空后不回落到
     * 上一条**：缓存里只有一条记录，删除的是「最近一条」时组件先显示空态，
     * 等速记列表下次刷新成功再写回新的最近一条；删除非缓存条目时缓存原样保留。
     */
    fun clearIfMatches(noteId: String)

    fun clear()

    companion object {
        /** 测试与无需真实缓存的场合用的空实现 */
        val NONE: WidgetVoiceNoteCache = object : WidgetVoiceNoteCache {
            override fun write(note: WidgetLastVoiceNote) = Unit
            override fun updateIfMatches(note: WidgetLastVoiceNote) = Unit
            override fun clearIfMatches(noteId: String) = Unit
            override fun clear() = Unit
        }
    }
}

/**
 * 「最近一条速记」缓存的真实读写实现（[WidgetVoiceNoteStore] 与 JVM 单测共用）：
 * 偏好落盘经 [readFromPrefs]/[writeToPrefs] 注入——JVM 单测用内存实现即可覆盖
 * 匹配 / 跳过重绘的完整路径，不需要 Robolectric 或 Context。所有方法串行化，
 * 读-改-写不被并发交错；内容未变时不落盘、不触发 [onChanged]（避免每次首页
 * 刷新都白白重绘桌面小组件）。
 */
internal class WidgetVoiceNoteCacheCore(
    private val readFromPrefs: () -> String?,
    private val writeToPrefs: (String?) -> Unit,
    private val onChanged: () -> Unit = {},
) : WidgetVoiceNoteCache {

    private val lock = Any()

    override fun write(note: WidgetLastVoiceNote) {
        synchronized(lock) {
            val encoded = WidgetLastVoiceNoteCodec.encode(note)
            if (encoded == readFromPrefs()) return
            writeToPrefs(encoded)
            onChanged()
        }
    }

    override fun updateIfMatches(note: WidgetLastVoiceNote) {
        synchronized(lock) {
            val current = WidgetLastVoiceNoteCodec.decode(readFromPrefs()) ?: return
            if (current.id != note.id) return
            val encoded = WidgetLastVoiceNoteCodec.encode(note)
            if (encoded == readFromPrefs()) return
            writeToPrefs(encoded)
            onChanged()
        }
    }

    override fun clearIfMatches(noteId: String) {
        synchronized(lock) {
            val current = WidgetLastVoiceNoteCodec.decode(readFromPrefs()) ?: return
            if (current.id != noteId) return
            writeToPrefs(null)
            onChanged()
        }
    }

    override fun clear() {
        synchronized(lock) {
            if (readFromPrefs() == null) return
            writeToPrefs(null)
            onChanged()
        }
    }

    /** 同步读取当前缓存（Provider 渲染用）；无缓存或损坏返回 null */
    fun readSync(): WidgetLastVoiceNote? = WidgetLastVoiceNoteCodec.decode(readFromPrefs())
}

@Singleton
class WidgetVoiceNoteStore @Inject constructor(
    @ApplicationContext private val context: Context,
) : WidgetVoiceNoteCache by WidgetVoiceNoteCacheCore(
    readFromPrefs = {
        context.getSharedPreferences(WIDGET_PREFS, Context.MODE_PRIVATE)
            .getString(KEY_VOICE_NOTE_LAST, null)
    },
    writeToPrefs = { value ->
        context.getSharedPreferences(WIDGET_PREFS, Context.MODE_PRIVATE).edit {
            if (value == null) remove(KEY_VOICE_NOTE_LAST) else putString(KEY_VOICE_NOTE_LAST, value)
        }
    },
    // 落盘且内容有变化才重绘桌面小组件；JVM 单测里换成计数桩验证「未变不重绘」
    onChanged = { updateVoiceNoteWidgets(context) },
) {
    /** 小组件 Provider 主线程同步读取；无缓存或损坏返回 null */
    fun readSync(): WidgetLastVoiceNote? = WidgetLastVoiceNoteCodec.decode(
        context.getSharedPreferences(WIDGET_PREFS, Context.MODE_PRIVATE)
            .getString(KEY_VOICE_NOTE_LAST, null),
    )
}

