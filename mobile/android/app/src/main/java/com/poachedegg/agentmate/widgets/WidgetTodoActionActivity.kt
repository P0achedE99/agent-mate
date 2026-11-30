package com.poachedegg.agentmate.widgets

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import com.poachedegg.agentmate.MainActivity
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ACTION
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_ID
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_EXTRA_NONCE
import com.poachedegg.agentmate.entrypoints.APP_ENTRY_ID_TODO
import dagger.hilt.android.AndroidEntryPoint
import javax.inject.Inject

/**
 * 待办小组件行点击的中转 Activity（无界面）：集合（ListView）条目视图上不
 * 支持 setOnClickPendingIntent（框架硬规则，应用时被丢弃），「打开」与「勾选
 * 完成」都必须走集合模板 + 条目 fillIn，而模板需要 activity——这里用一个
 * 透明、不进栈、不留历史的中转页承接后立刻 finish（参照 androidx.glance 的
 * ActionTrampoline 做法）。
 *
 * - verb=open：启动 MainActivity（APP_ENTRY 统一口径进待办页）。从 Activity
 *   启动 Activity 不受后台启动限制；
 * - verb=complete：交给刷新器**自己的作用域**执行乐观状态机（不能在 Activity
 *   的 lifecycleScope 里跑，finish() 会把协程取消），随即 finish()——应用不被
 *   拉到前台；未登录由协调器守卫：不发请求也不置灰；
 * - 其它（nonce 不匹配 / 无动词）：直接 finish()。
 *
 * noHistory + 立即 finish：不进最近任务、不保存状态、旋转与进程恢复都无感。
 */
@AndroidEntryPoint
class WidgetTodoActionActivity : ComponentActivity() {

    @Inject
    lateinit var refresher: WidgetTodoRefresher

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        // 防伪：行模板的 base intent 携带 nonce，fillIn 的 extras 合并后仍可读取；
        // 不匹配只当无动作（APP_ENTRY 是公开字符串，任何前台应用都能伪造）
        val nonceValid = WidgetEntryGuard.isValid(this, intent.getStringExtra(APP_ENTRY_EXTRA_NONCE))
        val verb = intent.getStringExtra(WidgetTodoRefresher.EXTRA_ROW_VERB)
        val taskId = intent.getStringExtra(WidgetTodoRefresher.EXTRA_TASK_ID)
        when {
            !nonceValid -> Unit
            verb == WidgetTodoRefresher.VERB_COMPLETE && !taskId.isNullOrBlank() ->
                // 刷新器自己的作用域执行（与本 Activity 生命周期解耦，finish() 不取消）
                refresher.completeInBackground(taskId)
            verb == WidgetTodoRefresher.VERB_OPEN -> openTodoPage()
        }
        finish()
    }

    /** 进待办页（APP_ENTRY 统一口径，顶级页切换；从 Activity 启动无后台限制） */
    private fun openTodoPage() {
        val intent = Intent(this, MainActivity::class.java).apply {
            action = APP_ENTRY_ACTION
            putExtra(APP_ENTRY_EXTRA_ID, APP_ENTRY_ID_TODO)
            putExtra(APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(this@WidgetTodoActionActivity))
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        startActivity(intent)
    }
}
