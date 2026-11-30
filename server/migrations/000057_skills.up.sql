-- 000057_skills: 技能包模块的表（skills 与 agent_skills）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 指向 users、agent_id 指向 agents、skill_id 指向
-- skills，但按仓库规约一律不建跨模块外键，归属与存在性由服务层校验
-- （删除智能体 / 技能包时的挂载清理由服务层完成，允许悬挂是中间态）。

-- skills 技能包：用户用 Markdown 写成的一份说明（如某设备的配置步骤、
-- 某流程的操作手册、某项目的背景），挂到智能体上后，对话问题与触发词
-- 相关时供模型按需读取，不相关时不占用上下文。
CREATE TABLE skills (
    id                 UUID PRIMARY KEY,
    user_id            UUID NOT NULL,                      -- 所属用户（users.id）
    name               VARCHAR(60) NOT NULL,               -- 名称，去首尾空白后 1-60 字符
    description        VARCHAR(200) NOT NULL DEFAULT '',   -- 一句话描述，≤200 字符；创建时缺失则由对话模型生成，失败回退取正文首段
    content            TEXT NOT NULL,                      -- Markdown 正文，1-20000 字符
    triggers           TEXT[] NOT NULL DEFAULT '{}',       -- 触发词数组，去重后最多 20 个、每个 1-30 字符；命中时本轮直接注入正文
    enabled            BOOLEAN NOT NULL DEFAULT TRUE,      -- 停用后不参与触发词匹配、索引注入，也不能新挂载
    metadata_generated BOOLEAN NOT NULL DEFAULT TRUE,      -- 创建时描述与触发词是否齐全或自动生成成功；false 表示走了「首段回退」，提示用户自行补全
    created_at         TIMESTAMPTZ NOT NULL,
    updated_at         TIMESTAMPTZ NOT NULL
);

-- 列表主维度：按用户过滤后 updated_at 倒序（键序 user_id + updated_at DESC）
CREATE INDEX idx_skills_user_updated ON skills (user_id, updated_at DESC);

-- 同一用户下技能包名称唯一（大小写不敏感）：对话运行时按名称读取正文
-- （触发词命中与 skill_read 都按名找），重名会让「按名读取」产生歧义，
-- 直接在库里拒绝。表达式唯一索引由服务层把 23505 映射成 422「已有同名技能包」。
CREATE UNIQUE INDEX uq_skills_user_name ON skills (user_id, LOWER(name));

-- agent_skills 挂载关联：智能体与技能包的多对多关系。(agent_id, skill_id)
-- 唯一由主键保证。只允许给自建智能体挂载（内置智能体不落库、全用户共享，
-- 若允许会跨用户互见挂载清单）。挂载顺序（PUT 请求体里 skill_ids 的下标）
-- 由 position 保存：索引注入与多条命中注入都按它排序，模型看到的顺序与
-- 用户在界面上排的顺序一致。
CREATE TABLE agent_skills (
    agent_id   UUID NOT NULL,   -- 智能体 ID（agents.id），只允许自建智能体
    skill_id   UUID NOT NULL,   -- 技能包 ID（skills.id）
    position   INT  NOT NULL,   -- 挂载顺序（PUT 请求体里的下标，0 起）
    mounted_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (agent_id, skill_id)
);

-- 删除技能包时反查挂载、按技能包统计引用用
CREATE INDEX idx_agent_skills_skill ON agent_skills (skill_id);

COMMENT ON TABLE skills IS '技能包：用户用 Markdown 写成的说明，挂到智能体上供对话按需读取（触发词命中注入正文，否则只给索引）';
COMMENT ON COLUMN skills.id IS '技能包 ID（uuid v7，应用层生成）';
COMMENT ON COLUMN skills.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN skills.name IS '名称，去首尾空白后 1-60 字符；同一用户下唯一（大小写不敏感）；对话运行时按它读取正文';
COMMENT ON COLUMN skills.description IS '一句话描述，≤200 字符；进入系统提示词的紧凑索引行';
COMMENT ON COLUMN skills.content IS 'Markdown 正文，1-20000 字符；触发词命中或模型调用 skill_read 时注入';
COMMENT ON COLUMN skills.triggers IS '触发词数组（text[]）：用户消息命中任一触发词即整份注入正文——含中文的词按大小写不敏感子串匹配，纯英文/数字的词按词边界匹配（中日韩文字视为边界）；下限：含中文至少 2 个字、纯英文/数字至少 3 个字母或数字（Unicode 口径）；去重后最多 20 个、每个 1-30 字符';
COMMENT ON COLUMN skills.enabled IS '是否启用：停用后不参与匹配与索引，也不能新挂载；已挂载的保持挂载记录但被查询过滤';
COMMENT ON COLUMN skills.metadata_generated IS '创建时描述与触发词是否齐全或自动生成成功；false 表示生成失败走了「描述取正文首段、触发词为空」的回退，客户端据此提示用户补全';
COMMENT ON COLUMN skills.created_at IS '创建时间';
COMMENT ON COLUMN skills.updated_at IS '最近一次更新时间；列表按它倒序';
COMMENT ON TABLE agent_skills IS '技能包挂载关联：智能体与技能包多对多；删除智能体或技能包时由服务层清理对应行';
COMMENT ON COLUMN agent_skills.agent_id IS '智能体 ID（agents.id）；只允许自建智能体，内置智能体全用户共享、不落库以免跨用户互见';
COMMENT ON COLUMN agent_skills.skill_id IS '技能包 ID（skills.id）；(agent_id, skill_id) 唯一';
COMMENT ON COLUMN agent_skills.position IS '挂载顺序（PUT 请求体里 skill_ids 的下标，0 起）；索引与命中注入按它排序';
COMMENT ON COLUMN agent_skills.mounted_at IS '最近一次整体替换的落库时间';
