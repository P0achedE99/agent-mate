-- 000059_agents_tone: 回复语气（S2 情绪语气自适应）的智能体侧存储。
-- agents 增加两列：
--   tone         NULL 表示「跟随用户偏好」（内置智能体恒为 NULL）；非空时必须在
--                枚举内：auto 自适应 / warm 温暖亲切 / professional 专业严谨 /
--                concise 简洁直接 / playful 轻松幽默 / gentle 温柔耐心 /
--                custom 自定义（按 tone_custom 描述）。
--   tone_custom  tone = custom 时的自定义语气描述（≤ 100 字；应用层保证
--                非 custom 时恒为空串）。
-- 用户级语气偏好存 users.preferences（JSONB），本迁移不动它。
-- 不建跨模块外键，模块间只通过 service 接口协作。

ALTER TABLE agents ADD COLUMN tone TEXT;
ALTER TABLE agents ADD COLUMN tone_custom TEXT NOT NULL DEFAULT '';

ALTER TABLE agents ADD CONSTRAINT ck_agents_tone
    CHECK (tone IS NULL OR tone IN
        ('auto', 'warm', 'professional', 'concise', 'playful', 'gentle', 'custom'));
ALTER TABLE agents ADD CONSTRAINT ck_agents_tone_custom_len
    CHECK (char_length(tone_custom) <= 100);

COMMENT ON COLUMN agents.tone IS '回复语气：NULL 跟随用户偏好；auto 自适应；warm/professional/concise/playful/gentle 固定语气；custom 按 tone_custom 描述';
COMMENT ON COLUMN agents.tone_custom IS 'tone = custom 时的自定义语气描述（不超过 100 字；非 custom 恒为空串）';
