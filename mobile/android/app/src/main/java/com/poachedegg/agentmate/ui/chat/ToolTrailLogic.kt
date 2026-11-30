package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.ToolCallRecord

/**
 * 工具过程行与联网引用的分组纯逻辑（不依赖 Compose，JVM 单测直接覆盖）。
 * 背景：一次回答会连做五六次联网搜索/网页抓取，逐条平铺堆满一屏，因此
 * 相邻的联网调用折叠成一行、回答下方的联网来源默认只露第一条，点击才展开。
 */

/** 工具过程行的一段：单个普通调用，或相邻联网调用合并成的组 */
internal sealed interface ToolTrailSegment {
    /** 单个调用照旧一行（单独一次联网调用也走这里，不套分组头） */
    data class Single(val call: ToolCallRecord) : ToolTrailSegment

    /** 相邻联网调用合并成的组（恒至少两个成员） */
    data class WebGroup(val calls: List<ToolCallRecord>) : ToolTrailSegment
}

/** 联网这一族的工具：搜索与抓取网页（knowledge_search 不并入） */
internal fun isWebToolCall(call: ToolCallRecord): Boolean =
    call.toolName == "web_search" || call.toolName == "fetch_url"

/**
 * 把调用列表切成若干段：只把**相邻**的联网调用合并成组，中间夹着别的工具
 * 就断开；落单的联网调用按普通一行输出（组头只在第二个同类调用到达后才出现，
 * 这样流式过程中第一条联网调用先以老样子展示，不会闪一下单条组头）。
 */
internal fun splitToolTrail(calls: List<ToolCallRecord>): List<ToolTrailSegment> {
    val segments = mutableListOf<ToolTrailSegment>()
    var webRun = mutableListOf<ToolCallRecord>()

    fun flushWebRun() {
        when (webRun.size) {
            0 -> Unit
            1 -> segments += ToolTrailSegment.Single(webRun.first())
            else -> segments += ToolTrailSegment.WebGroup(webRun.toList())
        }
        webRun = mutableListOf()
    }

    calls.forEach { call ->
        if (isWebToolCall(call)) {
            webRun += call
        } else {
            flushWebRun()
            segments += ToolTrailSegment.Single(call)
        }
    }
    flushWebRun()
    return segments
}

/**
 * 联网组的整体状态：组内还有进行中的就整组算进行中；全部失败才算失败；
 * 否则算成功（部分失败也算跑完了一轮，逐条展开后仍能看到每步的失败详情）。
 */
internal fun webGroupSuccess(calls: List<ToolCallRecord>): Boolean? = when {
    calls.any { it.success == null } -> null
    calls.all { it.success == false } -> false
    else -> true
}

/** 联网来源引用：url 非空且不属于知识库与文档附件（与后端约定的定位字段区分一致） */
internal fun isWebCitation(citation: Citation): Boolean =
    citation.url != null && citation.knowledgeBaseId == null && citation.fileId == null

/**
 * 引用区联网来源的收起规则：返回默认（收起）状态下应隐藏的下标——
 * 第一条联网引用照常显示，其余全部收进「展开其余 N 个来源」。
 * 知识库与文档附件引用不进这个集合，显示不受影响。
 */
internal fun hiddenWebCitationIndexes(citations: List<Citation>): Set<Int> {
    var seenFirstWeb = false
    val hidden = mutableSetOf<Int>()
    citations.forEachIndexed { index, citation ->
        if (isWebCitation(citation)) {
            if (seenFirstWeb) hidden += index
            seenFirstWeb = true
        }
    }
    return hidden
}
