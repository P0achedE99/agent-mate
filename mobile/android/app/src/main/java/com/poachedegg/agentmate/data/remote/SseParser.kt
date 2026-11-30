package com.poachedegg.agentmate.data.remote

/**
 * 增量式 SSE（text/event-stream）解析器，纯 Kotlin、不依赖 Android。
 *
 * 按行喂入（也接受含换行的任意文本块），每凑齐一个完整事件输出一帧。
 * 处理规则遵循 SSE 规范：
 * - 字段 `id` / `event` / `data`，冒号后跟一个可选空格；
 * - 多个 `data` 行按换行拼接成完整 data；
 * - 以冒号开头的行是注释，忽略；
 * - 空行分发事件；行结束符支持 `\n`、`\r\n`、`\r`；
 * - 半包：凑不齐完整行时留在缓冲里，下一段喂入后继续；
 * - `id` 行更新 lastEventId，供断线重连作为 `Last-Event-ID` 回传。
 */
class SseParser {

    /** 一帧 SSE 事件 */
    data class Frame(
        val id: String?,
        val event: String,
        val data: String,
    )

    private val buffer = StringBuilder()
    private val dataLines = StringBuilder()
    private var eventName: String? = null
    private var pendingId: String? = null

    /** 最近一次收到的事件 ID（Last-Event-ID 续传用） */
    @get:Synchronized
    var lastEventId: String? = null
        private set

    /** 喂入一段文本（可含换行、可为半包），返回本次凑齐的完整事件帧 */
    @Synchronized
    fun feed(text: String): List<Frame> {
        buffer.append(text)
        val frames = mutableListOf<Frame>()
        for (line in extractLines()) {
            processLine(line)?.let(frames::add)
        }
        return frames
    }

    /**
     * 流结束时冲刷缓冲：把残留的半行与未分发的事件吐出来。
     * 正常的服务端不会半行断流，这里只为容错（如连接被截断）。
     */
    @Synchronized
    fun drain(): List<Frame> {
        val frames = mutableListOf<Frame>()
        if (buffer.isNotEmpty()) {
            val tail = buffer.toString()
            buffer.setLength(0)
            processLine(tail)
        }
        if (dataLines.isNotEmpty()) {
            dispatch()?.let(frames::add)
        }
        return frames
    }

    /** 从缓冲里取走所有完整行（含行结束符），返回行内容 */
    private fun extractLines(): List<String> {
        val lines = mutableListOf<String>()
        var i = 0
        while (i < buffer.length) {
            val c = buffer[i]
            if (c == '\n' || c == '\r') {
                lines += buffer.substring(0, i)
                buffer.delete(0, i + 1)
                // 吃掉紧跟的配对换行（\r\n 或 \n\r）
                if (buffer.isNotEmpty() && buffer[0] != c && (buffer[0] == '\n' || buffer[0] == '\r')) {
                    buffer.deleteCharAt(0)
                }
                i = 0
            } else {
                i++
            }
        }
        return lines
    }

    /** 处理一行；返回非 null 表示该行触发了事件分发 */
    private fun processLine(line: String): Frame? {
        if (line.isEmpty()) return dispatch()
        if (line.startsWith(":")) return null // 注释行（心跳注释帧等）
        val colon = line.indexOf(':')
        val field = if (colon < 0) line else line.substring(0, colon)
        var value = if (colon < 0) "" else line.substring(colon + 1)
        if (value.startsWith(" ")) value = value.substring(1)
        when (field) {
            "data" -> {
                if (dataLines.isNotEmpty()) dataLines.append('\n')
                dataLines.append(value)
            }
            "event" -> eventName = value
            "id" -> if (!value.contains('\u0000')) {
                pendingId = value
                lastEventId = value
            }
        }
        return null
    }

    /** 空行触发：把攒下的字段分发成一帧；无 data 且无事件名时（纯注释）直接重置 */
    private fun dispatch(): Frame? {
        val data = dataLines.toString()
        val name = eventName
        dataLines.setLength(0)
        eventName = null
        val id = pendingId
        pendingId = null
        if (name == null && data.isEmpty()) return null
        return Frame(id = id, event = name.orEmpty(), data = data)
    }
}
