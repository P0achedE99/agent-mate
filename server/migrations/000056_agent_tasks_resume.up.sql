-- 000056 子 agent 任务的运行中暂停与断点续跑（规划书 3.9 / T4–T6 第二棒）：
-- 消费侧每轮循环顶部检查「请求暂停」标记并收尾成 paused，恢复时从无头会话
-- 断点续跑，需要保存无头会话 ID；敏感操作「暂停并询问」要把待确认的调用
-- （call_id、工具名、原参数、摘要）存起来等用户批准 / 驳回；运行中暂停在
-- 轮间生效，状态仍是 running 时置标记，所以单独一列而不是复用 pause_reason。
-- 这些是执行侧的续跑上下文，不是查询字段，与 plan（计划）语义不同，故建
-- 独立列而非塞进 plan jsonb。runtime_ms 是跨暂停 / 恢复累计的实际运行时长
-- （每次收口把本轮运行时长累加进去），时长上限按它判定——started_at 每次
-- 认领都会重置，单看它会低估已消耗的时限。report_attempts 记汇报重投次数
-- （有退避与上限，超限落 failed 终态），所以放宽 report_status 的 CHECK。
ALTER TABLE agent_tasks
    ADD COLUMN resume_conversation_id uuid,
    ADD COLUMN pending_confirm jsonb,
    ADD COLUMN pause_requested boolean NOT NULL DEFAULT false,
    ADD COLUMN runtime_ms bigint NOT NULL DEFAULT 0,
    ADD COLUMN report_attempts int NOT NULL DEFAULT 0;

COMMENT ON COLUMN agent_tasks.resume_conversation_id IS '断点续跑的无头会话 ID（首次认领后由执行侧回填；恢复时在此会话上追加用户指示继续跑，已完成步骤保留）';
COMMENT ON COLUMN agent_tasks.pending_confirm IS '敏感工具调用的确认状态（JSON 对象：conversation_id、call_id、tool_name、args（原始参数 JSON）、args_digest（参数规范化摘要，校验凭证与暂停时那次调用一致）、summary、approved、requested_at；approved=false 等待确认，批准后置 true 作为一次性放行凭证，续跑开始时由服务端按原参数执行并清除；驳回 / 超时清除）';
COMMENT ON COLUMN agent_tasks.pause_requested IS '运行中请求暂停的标记：置位后任务状态仍是 running，执行侧在下一轮开始前收尾成 paused（pause_reason=user）';
COMMENT ON COLUMN agent_tasks.runtime_ms IS '跨暂停 / 恢复累计的实际运行时长毫秒（每次收口或中断重排把本轮运行时长累加）；时长上限按时限减去它的剩余量执行';
COMMENT ON COLUMN agent_tasks.report_attempts IS '终态汇报的重投尝试次数（首投与每次重投各计一次；按次数退避，超过上限置 report_status=failed 停止重试）';

-- 待确认调用里必须有会话与调用 ID（恢复侧按它接线），摘要与原参数可选
ALTER TABLE agent_tasks
    ADD CONSTRAINT ck_agent_tasks_pending_confirm
    CHECK (pending_confirm IS NULL OR (
        jsonb_typeof(pending_confirm) = 'object'
        AND pending_confirm ? 'conversation_id'
        AND pending_confirm ? 'call_id'
        AND pending_confirm ? 'tool_name'
    ));

-- 汇报重投超限后的 failed 是终态（不再重试），放宽 000036 的取值
ALTER TABLE agent_tasks DROP CONSTRAINT ck_agent_tasks_report_status;
ALTER TABLE agent_tasks
    ADD CONSTRAINT ck_agent_tasks_report_status
    CHECK (report_status IN ('pending', 'reported', 'skipped', 'failed'));

-- 子 agent 的确认询问与完成汇报以 origin=task 的助手消息落在发起对话
-- （契约 Message.origin 新增 task）；000044 的 CHECK 没有这个取值，先清掉
-- 旧值再放宽（旧值只有契约里已有的五种），列注释同步补 task 取值。
ALTER TABLE messages DROP CONSTRAINT ck_messages_origin;
ALTER TABLE messages
    ADD CONSTRAINT ck_messages_origin
    CHECK (origin IN ('chat', 'reminder', 'automation', 'task', 'task_report', 'system'));

COMMENT ON COLUMN messages.origin IS '消息来源：chat 普通对话、reminder 到期提醒（系统插入的助手消息）、automation 自动化结果、task 子 agent 任务事件（敏感确认询问与完成汇报）、task_report 子 agent 汇报（000056 前的兼容取值，新消息不再使用）、system 系统插入；普通对话消息为 chat';
