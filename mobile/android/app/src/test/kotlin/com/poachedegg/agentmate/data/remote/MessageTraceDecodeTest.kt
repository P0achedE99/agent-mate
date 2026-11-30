package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.MessageTraceDto
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.double
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 运行轨迹 DTO 的解码：按调试模式真实样例（一次带工具调用的生成 → 2 轮）
 * 解出 context / rounds / tool_calls / totals；服务端后续新增的未知字段按
 * ignoreUnknownKeys 的口径忽略。Json 配置与 NetworkModule 一致。
 */
class MessageTraceDecodeTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    /** 真实样例：2 轮；第 1 轮调 get_current_time，第 2 轮 stop；带后续版本的未知字段 */
    private val sample = """
        {
          "message_id": "m-1",
          "conversation_id": "c-1",
          "created_at": "2026-11-29T11:43:04+08:00",
          "brand_new_top": {"x": 1},
          "trace": {
            "context": {
              "system_prompt_segments": [
                {"name": "智能体人设", "chars": 120},
                {"name": "记忆", "chars": 88}
              ],
              "memories": [{"id": "mem-1", "type": "preference", "preview": "偏好简洁回复"}],
              "knowledge_chunks": [{
                "knowledge_base_id": "kb-1", "document_id": "doc-1", "chunk_id": "chunk-1",
                "score": 0.83, "preview": "分块内容预览"
              }],
              "skills": [{"id": null, "name": "周报技能"}],
              "history": {"replayed_messages": 12, "estimated_tokens": 900,
                           "trimmed_messages": 2, "summary_used": false},
              "system_prompt": "最终系统提示词全文",
              "events": [{"name": "context_trimmed", "detail": "历史超出预算，裁掉 2 条"}],
              "brand_new_context": 1
            },
            "rounds": [
              {
                "round": 1, "model": "gpt-test", "input_tokens": 1800, "output_tokens": 42,
                "cost": null, "duration_ms": 2100, "finish_reason": "tool_calls",
                "brand_new_round": true,
                "tool_calls": [{
                  "call_id": "call-1", "tool_name": "get_current_time",
                  "arguments": {"timezone": "Asia/Shanghai"},
                  "success": true, "skipped": false,
                  "result": "当前时间：2026-11-29T11:43:00+08:00",
                  "result_truncated": false, "duration_ms": 35,
                  "brand_new_tool": "x"
                }]
              },
              {
                "round": 2, "model": "gpt-test", "input_tokens": 1759, "output_tokens": 27,
                "cost": null, "duration_ms": 1900, "finish_reason": "stop"
              }
            ],
            "totals": {
              "rounds": 2, "max_rounds": 8, "input_tokens": 3559, "output_tokens": 69,
              "cost": null, "duration_ms": 4017, "final_status": "completed",
              "error": null, "brand_new_totals": 1
            }
          }
        }
    """.trimIndent()

    @Test
    fun `解码真实样例的顶层与上下文快照`() {
        val trace = json.decodeFromString(MessageTraceDto.serializer(), sample)

        assertEquals("m-1", trace.messageId)
        assertEquals("c-1", trace.conversationId)
        assertEquals("2026-11-29T11:43:04+08:00", trace.createdAt)

        val context = trace.trace.context
        assertEquals(2, context.systemPromptSegments.size)
        assertEquals("智能体人设", context.systemPromptSegments[0].name)
        assertEquals(120, context.systemPromptSegments[0].chars)
        assertEquals("记忆", context.systemPromptSegments[1].name)
        assertEquals(88, context.systemPromptSegments[1].chars)

        assertEquals(1, context.memories.size)
        assertEquals("preference", context.memories[0].type)
        assertEquals("偏好简洁回复", context.memories[0].preview)

        assertEquals(1, context.knowledgeChunks.size)
        assertEquals(0.83, context.knowledgeChunks[0].score!!, 1e-9)
        assertEquals("chunk-1", context.knowledgeChunks[0].chunkId)

        assertEquals(1, context.skills.size)
        assertNull(context.skills[0].id)
        assertEquals("周报技能", context.skills[0].name)

        assertEquals(12, context.history.replayedMessages)
        assertEquals(900L, context.history.estimatedTokens)
        assertEquals(2, context.history.trimmedMessages)
        assertFalse(context.history.summaryUsed)

        assertEquals("最终系统提示词全文", context.systemPrompt)
        assertEquals(1, context.events.size)
        assertEquals("context_trimmed", context.events[0].name)
        assertEquals("历史超出预算，裁掉 2 条", context.events[0].detail)
    }

    @Test
    fun `解码逐轮与工具调用`() {
        val trace = json.decodeFromString(MessageTraceDto.serializer(), sample)

        val rounds = trace.trace.rounds
        assertEquals(2, rounds.size)

        // 第 1 轮：finish_reason = tool_calls，带一次 get_current_time 调用
        val first = rounds[0]
        assertEquals(1, first.round)
        assertEquals("gpt-test", first.model)
        assertEquals(1800L, first.inputTokens)
        assertEquals(42L, first.outputTokens)
        assertNull(first.cost)
        assertEquals(2100L, first.durationMs)
        assertEquals("tool_calls", first.finishReason)
        assertEquals(1, first.toolCalls.size)
        val call = first.toolCalls[0]
        assertEquals("call-1", call.callId)
        assertEquals("get_current_time", call.toolName)
        assertEquals("Asia/Shanghai", call.arguments.jsonObject["timezone"]!!.jsonPrimitive.content)
        assertTrue(call.success)
        assertFalse(call.skipped)
        assertFalse(call.resultTruncated)
        assertEquals(35L, call.durationMs)
        assertEquals("当前时间：2026-11-29T11:43:00+08:00", call.result)

        // 第 2 轮：stop，无工具调用
        val second = rounds[1]
        assertEquals(2, second.round)
        assertEquals("stop", second.finishReason)
        assertTrue(second.toolCalls.isEmpty())
    }

    @Test
    fun `解码汇总`() {
        val trace = json.decodeFromString(MessageTraceDto.serializer(), sample)

        val totals = trace.trace.totals
        assertEquals(2, totals.rounds)
        assertEquals(8, totals.maxRounds)
        assertEquals(3559L, totals.inputTokens)
        assertEquals(69L, totals.outputTokens)
        assertNull(totals.cost)
        assertEquals(4017L, totals.durationMs)
        assertEquals("completed", totals.finalStatus)
        assertNull(totals.error)
    }

    @Test
    fun `failed 汇总带失败原因与跳过的工具调用`() {
        val payload = """
        {
          "message_id": "m-2", "conversation_id": "c-1",
          "created_at": "2026-11-29T12:00:00+08:00",
          "trace": {
            "context": {
              "system_prompt_segments": [], "memories": [], "knowledge_chunks": [],
              "skills": [], "history": {"replayed_messages": 0, "estimated_tokens": 0,
                                         "trimmed_messages": 0, "summary_used": false},
              "system_prompt": "", "events": []
            },
            "rounds": [{
              "round": 1, "model": "gpt-test", "input_tokens": 10, "output_tokens": 0,
              "cost": null, "duration_ms": 5, "finish_reason": "error",
              "tool_calls": [{
                "call_id": "call-9", "tool_name": "web_search", "arguments": {},
                "success": false, "skipped": true,
                "result": "运行被停止，本次调用被跳过", "result_truncated": false,
                "duration_ms": 0
              }]
            }],
            "totals": {
              "rounds": 1, "max_rounds": 8, "input_tokens": 10, "output_tokens": 0,
              "cost": null, "duration_ms": 5, "final_status": "failed",
              "error": "上游模型连接失败"
            }
          }
        }
        """.trimIndent()

        val trace = json.decodeFromString(MessageTraceDto.serializer(), payload)

        assertEquals("failed", trace.trace.totals.finalStatus)
        assertEquals("上游模型连接失败", trace.trace.totals.error)
        val call = trace.trace.rounds.single().toolCalls.single()
        assertTrue(call.skipped)
        assertFalse(call.success)
        assertEquals(0L, call.durationMs)
    }

    @Test
    fun `响应包解包后 data 是轨迹`() {
        // 统一响应包形状：code=0 + data（解码走同一套 DTO）
        val envelopeText = """{"code":0,"message":"ok","data":$sample}"""
        val body = json.parseToJsonElement(envelopeText).jsonObject
        assertEquals(0, body["code"]!!.jsonPrimitive.int)
        val trace = json.decodeFromJsonElement(
            MessageTraceDto.serializer(),
            body["data"]!!,
        )
        assertEquals(2, trace.trace.rounds.size)
        assertEquals(4017L, trace.trace.totals.durationMs)
    }
}
