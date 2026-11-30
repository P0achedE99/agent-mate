-- 000007_chat: 会话与消息模块的表（conversations、messages、message_feedback）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id/agent_id/conversation_id/message_id 等引用列
-- 不建外键，模块之间只通过 service 接口协作。

-- conversations 会话：用户与某个智能体的一次持续对话。列与契约
-- Conversation schema 对应；契约里的 agent（AgentBrief）由 agent_id
-- 关联 agents 计算得出，不落库。rolling_summary 为滚动摘要，历史
-- 超出上下文窗口时由应用层滚动压缩后存这里。
CREATE TABLE conversations (
    id              UUID        PRIMARY KEY,
    user_id         UUID        NOT NULL,             -- 所属用户（users.id）
    agent_id        UUID        NOT NULL,             -- 会话绑定的智能体（agents.id）
    title           TEXT        NOT NULL DEFAULT '',  -- 标题，首次对话后由后台异步自动命名
    pinned          BOOLEAN     NOT NULL DEFAULT FALSE,
    archived        BOOLEAN     NOT NULL DEFAULT FALSE,
    rolling_summary TEXT        NOT NULL DEFAULT '',  -- 滚动摘要，见列注释
    last_message_at TIMESTAMPTZ,                      -- 最近一条消息的时间，尚无消息时为 NULL
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 会话列表：按用户过滤归档、按最近消息倒序排；置顶筛选单独走第二个索引
CREATE INDEX idx_conversations_user_archived_last_message ON conversations (user_id, archived, last_message_at DESC);
CREATE INDEX idx_conversations_user_pinned ON conversations (user_id, pinned);

COMMENT ON TABLE conversations IS '会话：用户与某个智能体的一次持续对话';
COMMENT ON COLUMN conversations.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN conversations.agent_id IS '会话绑定的智能体 ID（agents.id）';
COMMENT ON COLUMN conversations.title IS '标题；新建时可省略，首次对话后由后台异步自动命名';
COMMENT ON COLUMN conversations.rolling_summary IS '滚动摘要：历史消息超出上下文窗口时，被挤出的内容压缩成一段摘要存这里，随对话滚动更新';
COMMENT ON COLUMN conversations.last_message_at IS '最近一条消息的时间，尚无消息时为 NULL，会话列表排序用';

-- messages 消息：会话内的用户/助手消息。列与契约 Message schema 对应。
-- id 由应用层生成 uuid v7，时间有序；消息列表的游标分页按
-- (conversation_id, id) 排序依赖这一点。
CREATE TABLE messages (
    id                UUID        PRIMARY KEY,          -- 应用层生成的 uuid v7，时间有序，见上方说明
    conversation_id   UUID        NOT NULL,             -- 所属会话（conversations.id）
    user_id           UUID        NOT NULL,             -- 冗余归属列，见列注释
    parent_message_id UUID,                             -- 父消息 ID（messages.id），普通消息为 NULL
    role              TEXT        NOT NULL,             -- user/assistant，见检查约束
    content           TEXT        NOT NULL DEFAULT '',  -- 正文（Markdown）
    reasoning_content TEXT        NOT NULL DEFAULT '',  -- 推理过程，仅支持推理字段的模型返回
    tool_calls        JSONB       NOT NULL DEFAULT '[]'::jsonb, -- 工具调用记录，见列注释
    citations         JSONB       NOT NULL DEFAULT '[]'::jsonb, -- 引用来源，见列注释
    attachments       JSONB       NOT NULL DEFAULT '[]'::jsonb, -- 附件，见列注释
    status            TEXT        NOT NULL DEFAULT 'completed', -- generating/completed/stopped/failed，见检查约束
    model             TEXT,                             -- 生成该消息的模型 ID，用户消息为 NULL
    usage             JSONB,                            -- 用量，见列注释；未完成生成时为 NULL
    finish_reason     TEXT        NOT NULL DEFAULT '',  -- 助手消息的结束原因（stop/length/tool_limit/cancelled），用户消息与生成中为空串
    error_message     TEXT,                             -- 失败原因，status 为 failed 时有值
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now() -- 创建时间
);

-- 游标分页按 id 定位、按时间兜底排序，分别走这两个复合索引
CREATE INDEX idx_messages_conversation_id ON messages (conversation_id, id);
CREATE INDEX idx_messages_conversation_created ON messages (conversation_id, created_at);

-- 角色与状态只允许契约 MessageRole、MessageStatus 里的取值
ALTER TABLE messages ADD CONSTRAINT ck_messages_role CHECK (role IN ('user', 'assistant'));
ALTER TABLE messages ADD CONSTRAINT ck_messages_status
    CHECK (status IN ('generating', 'completed', 'stopped', 'failed'));

COMMENT ON TABLE messages IS '消息：会话内的用户/助手消息，含推理过程、工具调用、引用与附件';
COMMENT ON COLUMN messages.id IS '应用层生成的 UUID v7（internal/pkg/idgen 的 NewID），时间有序；消息列表的游标分页按 (conversation_id, id) 取"上一页"依赖单调性';
COMMENT ON COLUMN messages.user_id IS '所属用户 ID（users.id）。与 conversation_id 冗余存一份，做归属校验与按用户统计时不必连会话表';
COMMENT ON COLUMN messages.parent_message_id IS '父消息 ID（messages.id）；编辑后重发或消息分支时指向被回复的消息，普通消息为 NULL';
COMMENT ON COLUMN messages.reasoning_content IS '推理过程；仅支持推理字段的模型返回，其余为空串';
COMMENT ON COLUMN messages.tool_calls IS '工具调用记录（JSONB 对象数组），每项对应契约 ToolCallRecord：call_id、tool_name、arguments、success、result_summary';
COMMENT ON COLUMN messages.citations IS '引用来源（JSONB 对象数组），每项对应契约 Citation：title、url、snippet、page_number、document_id、chunk_id';
COMMENT ON COLUMN messages.attachments IS '附件（JSONB 对象数组），每项对应契约 Attachment：file_id、file_name、mime_type、size_bytes';
COMMENT ON COLUMN messages.model IS '生成该消息的模型 ID，用户消息为 NULL';
COMMENT ON COLUMN messages.usage IS '该消息的用量（JSONB 对象），对应契约 MessageUsage：input_tokens、output_tokens、cost；未完成生成时为 NULL';
COMMENT ON COLUMN messages.finish_reason IS '助手消息的结束原因：stop 正常结束、length 达到输出上限、tool_limit 达到工具轮数上限、cancelled 用户停止；用户消息与生成中的助手消息为空串';
COMMENT ON COLUMN messages.error_message IS '失败原因，status 为 failed 时有值';
COMMENT ON COLUMN messages.status IS '消息状态：generating 生成中、completed 已完成、stopped 已停止、failed 失败';

-- message_feedback 消息反馈：一条助手消息至多一条反馈（message_id 主键）。
-- 契约 MessageFeedbackRequest 只有 rating（like/dislike/none），none 表示
-- 撤销反馈（删行），故表里只存 like 与 dislike，无评论字段。
CREATE TABLE message_feedback (
    message_id UUID        PRIMARY KEY,               -- 被反馈的消息（messages.id）
    user_id    UUID        NOT NULL,                  -- 反馈人（users.id）
    rating     TEXT        NOT NULL,                  -- like/dislike，见检查约束
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 评分只允许点赞或点踩；撤销反馈由应用层删行表达
ALTER TABLE message_feedback ADD CONSTRAINT ck_message_feedback_rating
    CHECK (rating IN ('like', 'dislike'));

COMMENT ON TABLE message_feedback IS '消息反馈：用户对助手消息的点赞/点踩，一条消息至多一条';
COMMENT ON COLUMN message_feedback.message_id IS '被反馈的消息 ID（messages.id），主键，保证一条消息至多一条反馈';
COMMENT ON COLUMN message_feedback.user_id IS '反馈人用户 ID（users.id）';
COMMENT ON COLUMN message_feedback.rating IS '反馈：like 点赞、dislike 点踩；契约 rating=none 的撤销反馈由删行表达，不落库';
