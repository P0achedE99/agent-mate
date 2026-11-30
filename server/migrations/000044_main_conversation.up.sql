-- 000044_main_conversation: 主对话与主动消息（规划书 T1 准时提醒的第一棒）。
--   - conversations.is_main：每个用户至多一个长期主对话（部分唯一索引兜底，
--     并发创建时冲突方重读即可）；
--   - messages.origin / card / dedupe_key：主动消息（提醒、自动化、子 agent
--     汇报、系统插入）与普通对话消息区分来源；card 是给客户端渲染的操作
--     卡片（如提醒的完成 / 推迟按钮）；dedupe_key 支撑「同一轮重试只插一条」
--     的幂等投递；
--   - tasks.source_conversation_id：待办在哪个会话里创建，提醒到点回到该
--     会话（会话没了落到主对话）；
--   - automations.conversation_id / deliver_to_conversation：自动化结果回到
--     对话的预留列，本迁移只建不用（第二棒接线），先落 schema 避免下次
--     再动 automations 表。

ALTER TABLE conversations ADD COLUMN is_main BOOLEAN NOT NULL DEFAULT FALSE;

-- 每人至多一个主对话：部分唯一索引，并发「取或建」由冲突方重读兜底
CREATE UNIQUE INDEX idx_conversations_user_main ON conversations (user_id) WHERE is_main;

ALTER TABLE messages
    ADD COLUMN origin     TEXT NOT NULL DEFAULT 'chat', -- 消息来源，见检查约束
    ADD COLUMN card       JSONB,                        -- 操作卡片，可空，见列注释
    ADD COLUMN dedupe_key TEXT;                         -- 幂等键，可空，见列注释

-- 来源只允许五个取值：chat 普通对话、reminder 到期提醒、automation 自动化
-- 结果、task_report 子 agent 汇报、system 系统插入
ALTER TABLE messages ADD CONSTRAINT ck_messages_origin
    CHECK (origin IN ('chat', 'reminder', 'automation', 'task_report', 'system'));

-- 同一会话内幂等键唯一：同一轮重试（同 dedupe_key）只插一条，重复投递直接
-- 复用首次落库的消息
CREATE UNIQUE INDEX idx_messages_conversation_dedupe ON messages (conversation_id, dedupe_key)
    WHERE dedupe_key IS NOT NULL;

ALTER TABLE tasks ADD COLUMN source_conversation_id UUID;

-- 提醒投递按任务找落点会话：每个任务至多一个来源会话，索引即可
CREATE INDEX idx_tasks_source_conversation ON tasks (source_conversation_id);

ALTER TABLE automations
    ADD COLUMN conversation_id            UUID, -- 结果回到的会话（第二棒接线，现仅占位）
    ADD COLUMN deliver_to_conversation BOOLEAN NOT NULL DEFAULT FALSE; -- 是否把结果送回会话

-- 只覆盖打开「回对话」的少量行
CREATE INDEX idx_automations_deliver_conversation ON automations (deliver_to_conversation)
    WHERE deliver_to_conversation;

COMMENT ON COLUMN conversations.is_main IS '是否用户的主对话：长期存在的默认会话，每人至多一个（部分唯一索引），不能删除、归档、改名或移入文件夹；列表恒排第一';
COMMENT ON COLUMN messages.origin IS '消息来源：chat 普通对话、reminder 到期提醒（系统插入的助手消息）、automation 自动化结果、task_report 子 agent 汇报、system 系统插入；普通对话消息为 chat';
COMMENT ON COLUMN messages.card IS '操作卡片（JSONB 对象），客户端据此渲染按钮等交互元素；目前定义了 type=reminder 的提醒卡片（task_id、due_at、repeat、missed、actions）；普通消息为 NULL';
COMMENT ON COLUMN messages.dedupe_key IS '主动消息的幂等键：同一会话内唯一（部分唯一索引），同一轮重试或重复触发只落一条消息；普通对话消息为 NULL';
COMMENT ON COLUMN tasks.source_conversation_id IS '创建该待办的会话 ID（conversations.id，不建外键）；提醒到点优先回到该会话，会话已删除或归档时落到用户的主对话；手动创建为 NULL';
COMMENT ON COLUMN automations.conversation_id IS '自动化结果要送回的会话 ID（conversations.id，不建外键）；预留列，第二棒（自动化结果回到对话）接线，本迁移只建不用';
COMMENT ON COLUMN automations.deliver_to_conversation IS '是否把运行结果作为主动消息送回会话；预留列，第二棒接线，本迁移只建不用';
