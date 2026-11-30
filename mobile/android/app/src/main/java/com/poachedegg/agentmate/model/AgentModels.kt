package com.poachedegg.agentmate.model

import android.util.Log

/**
 * 智能体的模型配置；providerId 为空表示使用该用户默认对话渠道（仅内置智能体）。
 */
data class AgentModelConfig(
    val providerId: String,
    val modelId: String,
    val temperature: Double,
    val topP: Double,
    val maxOutputTokens: Int,
)

/**
 * 记忆范围（契约 MemoryScope）：global 共享全局记忆池（内置智能体固定），
 * isolated 只用自己的独立池（抽取只写、召回只读）。
 */
enum class MemoryScope(val wire: String) {
    GLOBAL("global"),
    ISOLATED("isolated");

    companion object {
        /** 全局是缺省值，未知取值兜底为 global，不猜独立池 */
        fun fromWire(wire: String?): MemoryScope =
            entries.firstOrNull { it.wire == wire } ?: GLOBAL
    }
}

/**
 * 回复语气（契约 ReplyTone）：auto 按消息里的状态自适应、其余固定语气、
 * custom 按 tone_custom 的描述回复。注意「跟随我的设置」不在枚举里——
 * 智能体侧用 null 表示三态中的「跟随用户偏好」，用户偏好侧用 AUTO 兜底。
 */
enum class ReplyTone(val wire: String) {
    AUTO("auto"),
    WARM("warm"),
    PROFESSIONAL("professional"),
    CONCISE("concise"),
    PLAYFUL("playful"),
    GENTLE("gentle"),
    CUSTOM("custom");

    companion object {
        private const val TAG = "ReplyTone"

        /**
         * 契约 wire 值转枚举：null / 空串返回 null，由调用方按上下文给默认
         * （用户偏好缺省自适应、智能体缺省跟随）；未知取值（服务端后续新增、
         * 老版本 App 不认识）同样返回 null 并记一条警告，不猜语义。
         */
        fun fromWire(wire: String?): ReplyTone? {
            if (wire.isNullOrEmpty()) return null
            val hit = entries.firstOrNull { it.wire == wire }
            if (hit == null) {
                Log.w(TAG, "未知的回复语气取值，按默认处理")
            }
            return hit
        }
    }
}

/** 智能体 */
data class Agent(
    val id: String,
    val name: String,
    val description: String,
    val avatarFileId: String? = null,
    /** 头像的预签名临时展示地址（约 10 分钟有效），过期重新拉取详情即可刷新 */
    val avatarUrl: String? = null,
    /**
     * 主题色（契约 theme_color，形如 #fdd450）：服务端设置头像时从图片提取，
     * 清头像时置空，不允许手动设置。保留原始字符串，合法性由界面侧
     * [com.poachedegg.agentmate.ui.theme.ColorMath.parseHex] 判定——非法格式
     * 按无主题色处理，不在数据层猜语义。
     */
    val themeColor: String? = null,
    /** 系统提示词里声明的变量名（服务端解析回显，只读） */
    val variables: List<String> = emptyList(),
    val systemPrompt: String,
    val modelConfig: AgentModelConfig,
    val greeting: String,
    val suggestedQuestions: List<String>,
    /** 工具引用：内置裸名、custom:<工具ID>、mcp:<服务器ID>:<工具名> */
    val enabledTools: List<String>,
    /** 挂载的知识库 ID（只含自己的或 shared 的，由服务端过滤） */
    val knowledgeBaseIds: List<String> = emptyList(),
    /** 该智能体的会话是否召回与抽取记忆 */
    val memoryEnabled: Boolean = true,
    /** 记忆范围：全局共享池或独立池 */
    val memoryScope: MemoryScope = MemoryScope.GLOBAL,
    /** 回复语气：null = 跟随用户的「对话偏好」（内置智能体恒为 null） */
    val tone: ReplyTone? = null,
    /** tone 为 CUSTOM 时的语气描述（≤ 100 字），其余恒为空串 */
    val toneCustom: String = "",
    /** 是否允许派发子 agent（本期后端只保存，不派发） */
    val allowSubagent: Boolean = false,
    val isBuiltin: Boolean,
)

/**
 * 智能体可启用的内置工具名，与后端契约一致；自定义与 MCP 工具以引用串
 * （[CUSTOM_TOOL_PREFIX] / [MCP_TOOL_PREFIX] 前缀）表示，不进这个枚举。
 */
enum class AgentTool(val wire: String) {
    WEB_SEARCH("web_search"),
    FETCH_URL("fetch_url"),
    GET_CURRENT_TIME("get_current_time"),
    CALCULATOR("calculator"),
    GET_WEATHER("get_weather"),
    KNOWLEDGE_SEARCH("knowledge_search"),
    IMAGE_GENERATION("image_generation"),
    TODO_MANAGE("todo_manage"),
    EXPENSE_MANAGE("expense_manage"),
}

/** 自定义工具引用前缀：custom:<工具ID> */
const val CUSTOM_TOOL_PREFIX = "custom:"

/** MCP 工具引用前缀：mcp:<服务器ID>:<工具名> */
const val MCP_TOOL_PREFIX = "mcp:"

/** 新建智能体不默认勾选的内置工具：按张计费与写操作类（动用户数据），与网页端一致 */
private val NOT_DEFAULT_TOOLS: Set<AgentTool> = setOf(
    AgentTool.IMAGE_GENERATION,
    AgentTool.TODO_MANAGE,
    AgentTool.EXPENSE_MANAGE,
)

/** 新建智能体默认勾选的内置工具（wire 名）：保持原有六项 */
val DEFAULT_ENABLED_TOOL_WIRES: Set<String> =
    AgentTool.entries.filter { it !in NOT_DEFAULT_TOOLS }.map { it.wire }.toSet()

/** 新建/编辑智能体的表单值 */
data class AgentForm(
    val name: String,
    val description: String,
    /**
     * 头像文件 ID（以 avatar 用途上传后获得）；[clearAvatar] 为 true 时忽略此值。
     */
    val avatarFileId: String? = null,
    /** true 表示清除头像（更新请求显式携带 avatar_file_id=null） */
    val clearAvatar: Boolean = false,
    val systemPrompt: String,
    val modelConfig: AgentModelConfig?,
    val greeting: String,
    /** 每行一个推荐问题 */
    val suggestedQuestions: List<String>,
    /** 工具引用列表（内置裸名 / custom:<工具ID> / mcp:<服务器ID>:<工具名>） */
    val enabledTools: List<String>,
    /** 挂载的知识库 ID（整体替换语义，空数组表示清空） */
    val knowledgeBaseIds: List<String> = emptyList(),
    /** 该智能体的会话是否召回与抽取记忆 */
    val memoryEnabled: Boolean = true,
    /** 记忆范围：全局共享池或独立池，随保存提交 */
    val memoryScope: MemoryScope = MemoryScope.GLOBAL,
    /** 回复语气：null = 跟随用户的「对话偏好」，随保存提交 */
    val tone: ReplyTone? = null,
    /** tone 为 CUSTOM 时的语气描述（≤ 100 字），其余随保存提交为空串 */
    val toneCustom: String = "",
    /** 是否允许派发子 agent（本期只保存） */
    val allowSubagent: Boolean = false,
)
