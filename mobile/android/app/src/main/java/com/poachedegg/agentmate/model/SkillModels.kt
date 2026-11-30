package com.poachedegg.agentmate.model

/**
 * 技能包领域模型与表单纯逻辑（不依赖 Android，JVM 单测直接覆盖）。
 * 限制与后端契约一致：名称 ≤60、正文 ≤20000、描述 ≤200、触发词 ≤20 个且每个
 * ≤30 字、单智能体挂载上限 20 个、导入的 .md 文件本体 ≤2 MB；触发词下限
 * 与服务端同口径——含中日韩字符的至少 2 个字，纯英文/数字的至少 3 个字母
 * 或数字（按 Unicode 字母与数字计，标点与 emoji 不计）。
 */

const val SKILL_NAME_MAX = 60
const val SKILL_CONTENT_MAX = 20000
const val SKILL_DESCRIPTION_MAX = 200
const val SKILL_TRIGGER_MAX_COUNT = 20
const val SKILL_TRIGGER_MAX_LENGTH = 30
/** 单个智能体挂载的技能包上限（与后端一致） */
const val SKILL_MOUNT_MAX = 20
/** 导入 .md 文件的大小上限（读取前先查尺寸，超限不读内容） */
const val SKILL_FILE_MAX_BYTES = 2L * 1024 * 1024

/** 一份技能包 */
data class Skill(
    val id: String,
    val name: String,
    val description: String,
    val content: String,
    val triggers: List<String>,
    val enabled: Boolean,
    /** false 表示创建时元数据走了回退（描述取正文首段、触发词为空），界面应提示补全 */
    val metadataGenerated: Boolean,
    val createdAt: String,
    val updatedAt: String,
)

/** 技能包表单的校验错误：逐字段布尔位，界面用资源文案渲染 */
data class SkillFormErrors(
    val nameRequired: Boolean = false,
    val nameTooLong: Boolean = false,
    val contentRequired: Boolean = false,
    val contentTooLong: Boolean = false,
    val descriptionTooLong: Boolean = false,
    /** 触发词个数超上限 */
    val triggerCountTooMany: Boolean = false,
    /** 单个触发词超长 */
    val triggerTooLong: Boolean = false,
    /** 触发词低于下限（含中文 ≥2 字、纯字母数字 ≥3） */
    val triggerTooShort: Boolean = false,
) {
    val hasError: Boolean get() = nameRequired || nameTooLong || contentRequired ||
        contentTooLong || descriptionTooLong ||
        triggerCountTooMany || triggerTooLong || triggerTooShort
}

/** 技能包表单的纯逻辑：触发词拆分、校验、挂载清单构造、导入文件类型判断 */
object SkillFormLogic {

    /** UTF-8 BOM：部分 Windows 编辑器写出的 .md 带这个前缀，导入时剥掉 */
    const val UTF8_BOM = "\uFEFF"

    /**
     * 触发词输入解析：逗号（半/全角）、顿号、分号（半/全角）与换行都是分隔符，
     * 逐段去首尾空白、丢弃空段。手工按字符切分而不是正则：正则字面量在安卓
     * ICU 引擎上有兼容性坑（见 RegexPortabilityTest 的说明）。
     */
    fun parseTriggers(raw: String): List<String> {
        val separators = ",，、;；\n\r"
        val parts = mutableListOf<String>()
        val current = StringBuilder()
        for (ch in raw) {
            if (ch in separators) {
                val part = current.toString().trim()
                if (part.isNotEmpty()) parts += part
                current.clear()
            } else {
                current.append(ch)
            }
        }
        val last = current.toString().trim()
        if (last.isNotEmpty()) parts += last
        return parts
    }

    /** 表单校验：名称与正文必填且限长；描述限长；触发词限长限个且逐条查下限 */
    fun validate(
        name: String,
        content: String,
        description: String,
        triggers: List<String>,
    ): SkillFormErrors {
        val trimmedName = name.trim()
        val trimmedContent = content.trim()
        val trimmedDescription = description.trim()
        return SkillFormErrors(
            nameRequired = trimmedName.isEmpty(),
            nameTooLong = trimmedName.length > SKILL_NAME_MAX,
            contentRequired = trimmedContent.isEmpty(),
            contentTooLong = trimmedContent.length > SKILL_CONTENT_MAX,
            descriptionTooLong = trimmedDescription.length > SKILL_DESCRIPTION_MAX,
            triggerCountTooMany = triggers.size > SKILL_TRIGGER_MAX_COUNT,
            triggerTooLong = triggers.any { it.length > SKILL_TRIGGER_MAX_LENGTH },
            triggerTooShort = triggers.any { !isValidTriggerWord(it) },
        )
    }

    /**
     * 构造挂载清单请求体：按界面勾选顺序去重（保留首次出现）、剔除停用的技能包
     * （后端按 15103 拒绝挂已停用的）、截到挂载上限 20 个。
     */
    fun buildMountList(selectedIds: List<String>, disabledIds: Set<String>): List<String> {
        val seen = mutableSetOf<String>()
        val ordered = mutableListOf<String>()
        for (id in selectedIds) {
            if (id in disabledIds || id in seen) continue
            seen += id
            ordered += id
            if (ordered.size >= SKILL_MOUNT_MAX) break
        }
        return ordered
    }

    /**
     * 导入文件类型判断：接受 .md 文件名（大小写不敏感）或 Markdown/纯文本 MIME。
     * 与系统文件选择器的过滤互补：部分提供方对 .md 不标 text/markdown，按扩展名兜底。
     * 必须在打开流之前调用——类型不接受就不读内容。
     */
    fun isAcceptableMarkdownFile(fileName: String?, mimeType: String?): Boolean {
        if (mimeType == "text/markdown" || mimeType == "text/plain") return true
        if (fileName != null) {
            val lower = fileName.lowercase()
            if (lower.endsWith(".md") || lower.endsWith(".markdown") || lower.endsWith(".txt")) {
                return true
            }
        }
        return false
    }

    /** 导入正文整理：剥掉 UTF-8 BOM（Windows 编辑器常见前缀） */
    fun stripBom(text: String): String =
        if (text.startsWith(UTF8_BOM)) text.removeRange(0, UTF8_BOM.length) else text

    /**
     * 单个触发词下限（与后端 validTriggerWord 同口径）：空白不行；含中日韩字符的
     * 至少 2 个字（「我」这种单字几乎每轮都命中）；纯英文/数字的至少 3 个字母或
     * 数字——按 Unicode 字母与数字计数（全角拉丁、西里尔、希腊都算），emoji 与
     * 标点不计。「ai」这类短词会命中 email、said 里的子串所以拒绝。
     */
    fun isValidTriggerWord(word: String): Boolean {
        if (word.isEmpty()) return false
        if (hasCjkWord(word)) return word.length >= 2
        var letters = 0
        for (ch in word) {
            if (ch.isLetterOrDigit()) letters++
        }
        return letters >= 3
    }

    /** 是否含中日韩字符（汉字、假名、谚文），范围与后端 hasCJKWord 一致 */
    private fun hasCjkWord(word: String): Boolean {
        for (ch in word) {
            val r = ch.code
            when {
                r in 0x2E80..0x2EFF -> return true // 部首扩展
                r in 0x3000..0x30FF -> return true // 标点、平假名、片假名
                r in 0x3130..0x318F -> return true // 谚文兼容字母
                r in 0x3400..0x4DBF -> return true // 汉字扩展 A
                r in 0x4E00..0x9FFF -> return true // 汉字
                r in 0xAC00..0xD7AF -> return true // 谚文音节
                r in 0xF900..0xFAFF -> return true // 汉字兼容
            }
        }
        return false
    }
}
