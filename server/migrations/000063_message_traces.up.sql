-- 000063_message_traces: 助手消息的运行轨迹（调试模式开启时逐条落库）。
-- 每条助手消息至多一条轨迹（PRIMARY KEY 即 message_id）：一次生成对应一条
-- 新建的助手消息（重新生成也是新消息），不存在一条消息多次生成的覆写场景。
-- messages / message_traces 同属 chat 模块，允许同模块内外键；删消息、删
-- 分支、清空会话时轨迹随消息级联删除，注销清理另有按 user_id 的显式删除
--（应用层兜底，不依赖级联）。trace 的 JSON 结构对应契约 MessageTracePayload：
-- context（上下文组装快照）/ rounds（逐轮模型调用与工具调用）/ totals（汇总）。
CREATE TABLE message_traces (
    message_id      UUID        PRIMARY KEY,          -- 所属助手消息（messages.id），同模块外键级联删除
    conversation_id UUID        NOT NULL,             -- 冗余归属列（conversations.id），见列注释
    user_id         UUID        NOT NULL,             -- 冗余归属列（users.id），注销清理按它删除
    trace           JSONB       NOT NULL,             -- 运行轨迹本体（JSONB 对象），见列注释
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now() -- 创建时间
);

-- 注销清理按 user_id 显式删除（accountdata 的清理器），走这个索引；
-- 平台读取走主键，不需要额外索引。
CREATE INDEX idx_message_traces_user ON message_traces (user_id);

ALTER TABLE message_traces ADD CONSTRAINT fk_message_traces_message
    FOREIGN KEY (message_id) REFERENCES messages (id) ON DELETE CASCADE;

COMMENT ON TABLE message_traces IS '运行轨迹：调试模式开启时的单次生成快照（上下文组装、逐轮模型与工具调用、汇总）；一条助手消息至多一条，随消息删除';
COMMENT ON COLUMN message_traces.message_id IS '所属助手消息 ID（messages.id），同模块外键 ON DELETE CASCADE；主键即消息 ID';
COMMENT ON COLUMN message_traces.conversation_id IS '所属会话 ID（conversations.id）。冗余存一份，与 messages.user_id 同一口径：按用户清理不必连消息表';
COMMENT ON COLUMN message_traces.user_id IS '所属用户 ID（users.id）。注销清理按它显式删除（不依赖级联）';
COMMENT ON COLUMN message_traces.trace IS '运行轨迹本体（JSONB 对象），对应契约 MessageTracePayload：context（系统提示词分段长度、注入的记忆/知识库/技能包、历史回放统计、最终系统提示词全文、诊断事件）、rounds（逐轮模型调用：token、耗时、结束原因与工具调用全文）、totals（轮数、token、耗时、最终状态）';
