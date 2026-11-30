package com.poachedegg.agentmate.data.remote

/**
 * 数据层兜底文案的运行时注入点：数据层没有 Android Context，默认值是中文常量；
 * 应用启动时由 Application 用资源里的文案覆盖（随系统语言切换）。
 */
object FallbackText {
    @Volatile
    var requestFailed: String = "请求失败，请稍后再试"

    /** 网络不可达（连接失败 / 超时 / DNS）：界面可见文案，不露英文异常原文 */
    @Volatile
    var networkUnreachable: String = "连不上服务器，请检查网络或服务地址后重试"
}
