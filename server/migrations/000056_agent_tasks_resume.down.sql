-- 000056 的 down：按 up 的逆序拆除（先恢复 000044 的 origin 约束与列注释，
-- 再恢复 report_status 取值，最后拆形状约束与五列）。续跑上下文（无头会话
-- 引用、待确认调用）无处安放，随列删除；等待确认的任务没有确认凭据，一并
-- 退回 failed（与僵尸清理同一文案口径），避免留下永远无法续跑的
-- paused(confirm) 任务。汇报重投超限落下的 failed 终态随取值收回不再存在
-- ——这些任务按无需汇报收口（消息反复发不出的任务没有汇报意义）。
UPDATE agent_tasks SET status = 'failed', error_message = COALESCE(error_message, '执行中断')
WHERE pause_reason = 'confirm';

ALTER TABLE agent_tasks DROP CONSTRAINT ck_agent_tasks_pending_confirm;

-- 恢复 000044 的原 origin 约束与列注释（task 取值的消息随约束收回删除）
DELETE FROM messages WHERE origin = 'task';
ALTER TABLE messages DROP CONSTRAINT ck_messages_origin;
ALTER TABLE messages
    ADD CONSTRAINT ck_messages_origin
    CHECK (origin IN ('chat', 'reminder', 'automation', 'task_report', 'system'));
COMMENT ON COLUMN messages.origin IS '消息来源：chat 普通对话、reminder 到期提醒（系统插入的助手消息）、automation 自动化结果、task_report 子 agent 汇报、system 系统插入；普通对话消息为 chat';

-- 汇报状态恢复 000036 的三值口径：failed 终态的任务按无需汇报收口
-- （pending 会让周期任务反复空转，skipped 表示不再重试）
UPDATE agent_tasks SET report_status = 'skipped' WHERE report_status = 'failed';
ALTER TABLE agent_tasks DROP CONSTRAINT ck_agent_tasks_report_status;
ALTER TABLE agent_tasks
    ADD CONSTRAINT ck_agent_tasks_report_status
    CHECK (report_status IN ('pending', 'reported', 'skipped'));

ALTER TABLE agent_tasks
    DROP COLUMN report_attempts,
    DROP COLUMN pause_requested,
    DROP COLUMN pending_confirm,
    DROP COLUMN resume_conversation_id,
    DROP COLUMN runtime_ms;
