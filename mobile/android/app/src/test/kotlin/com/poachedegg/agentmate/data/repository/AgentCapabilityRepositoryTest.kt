package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.KnowledgeBaseApi
import com.poachedegg.agentmate.data.remote.McpServerApi
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.remote.ToolApi
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Test

/**
 * 能力清单仓库测试（智能体编辑页的勾选来源）：自定义工具 / MCP / 知识库
 * 三个列表的分页取全、按契约解码、知识库固定 scope=all。
 */
class AgentCapabilityRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: AgentCapabilityRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        val base = server.url("/api/v1/").toString()
        repository = AgentCapabilityRepositoryImpl(
            toolApi = TestRetrofit.retrofit(base).create(ToolApi::class.java),
            mcpServerApi = TestRetrofit.retrofit(base).create(McpServerApi::class.java),
            knowledgeBaseApi = TestRetrofit.retrofit(base).create(KnowledgeBaseApi::class.java),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    @Test
    fun `自定义工具跨页取全并解码显示名`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{"list":[
                        {"id":"tool-1","name":"fx_rate","display_name":"汇率查询","description":"查实时汇率",
                         "kind":"http","definition":{},"has_api_key":false,"sensitive":false,
                         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
                    ],"total":2,"page":1,"page_size":1}}""",
                )
                .build(),
        )
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{"list":[
                        {"id":"tool-2","name":"weather","display_name":"天气查询","description":"",
                         "kind":"http","definition":{},"has_api_key":false,"sensitive":false,
                         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
                    ],"total":2,"page":2,"page_size":1}}""",
                )
                .build(),
        )

        val tools = repository.listCustomTools().getOrThrow()

        assertEquals(2, tools.size)
        assertEquals("汇率查询", tools[0].displayName)
        assertEquals("tool-1", tools[0].id)
        assertEquals("", tools[1].description)
        // 第二页请求确实发出（page=2，page_size 与首页一致）
        server.takeRequest()
        val second = server.takeRequest()
        assertEquals("page=2&page_size=100", second.target!!.substringAfter("?", ""))
    }

    @Test
    fun `MCP服务器按契约解码已发现的工具`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{"list":[
                        {"id":"srv-1","name":"搜索服务器","description":"","transport":"streamable-http",
                         "url":"https://mcp.example.com","has_auth_header":false,"auth_header_masked":null,
                         "sensitive":false,
                         "tools":[{"name":"search","description":"网页搜索","input_schema":{}},
                                  {"name":"fetch","description":null,"input_schema":{}}],
                         "status":"ok","last_error":null,"discovered_at":"2026-01-01T00:00:00Z",
                         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
                    ],"total":1,"page":1,"page_size":100}}""",
                )
                .build(),
        )

        val servers = repository.listMcpServers().getOrThrow()

        assertEquals(1, servers.size)
        assertEquals("srv-1", servers[0].id)
        assertEquals(listOf("search", "fetch"), servers[0].tools.map { it.name })
        assertEquals("网页搜索", servers[0].tools[0].description)
        assertEquals(null, servers[0].tools[1].description)
    }

    @Test
    fun `知识库列表固定按scope等于all请求`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"ok","data":{"list":[
                        {"id":"kb-1","name":"产品文档","description":"","visibility":"shared",
                         "embedding":{},"chunking":{},"rerank":true,"is_owner":true,
                         "document_count":0,"chunk_count":0,
                         "document_status_counts":{"pending":0,"processing":0,"ready":0,"failed":0},
                         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
                    ],"total":1,"page":1,"page_size":100}}""",
                )
                .build(),
        )

        val bases = repository.listKnowledgeBases().getOrThrow()

        assertEquals(1, bases.size)
        assertEquals("kb-1", bases[0].id)
        assertEquals("产品文档", bases[0].name)
        // 挂载规则（自己的 + shared）由服务端按 scope=all 过滤，客户端不自行判断
        val query = server.takeRequest().target!!.substringAfter("?", "").jsonObjectSafe()
        assertEquals("all", query["scope"])
    }

    /** 查询串拆成键值映射（仅本测试用） */
    private fun String.jsonObjectSafe(): Map<String, String> =
        split("&").mapNotNull { pair ->
            val idx = pair.indexOf('=')
            if (idx <= 0) null else pair.substring(0, idx) to pair.substring(idx + 1)
        }.toMap()
}
