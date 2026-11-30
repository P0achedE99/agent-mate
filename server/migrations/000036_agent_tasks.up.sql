-- 000036_agent_tasks: 子 agent 任务的表（agent_tasks、agent_task_steps），
-- 并给 messages 加 task_id 列（把派发消息与汇报消息挂到任务上）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id / conversation_id / agent_id / dispatch_message_id /
-- report_message_id 只是引用列，不建跨模块外键，模块之间只通过 service
-- 接口协作。
-- 业务码号段 141xx（契约注释与 internal/module/agenttask/model.go）。

-- agent_tasks：子 agent 任务。来源两种：用户直接下达目标（本迁移配套的
-- 接口）与主 agent 经「派发任务」工具派发（后续里程碑接入，共用本表）。
-- 任务入队后由 Worker 经会话模块的无头运行入口执行，结果、用量与耗时
-- 由执行侧回填。constraints / usage / plan 是 JSONB 对象，形状由应用层
-- 校验；result 截到 64 KiB。
CREATE TABLE agent_tasks (
    id                  UUID         PRIMARY KEY,                   -- 任务 ID（uuid v7，应用层生成）
    user_id             UUID         NOT NULL,                      -- 所属用户（users.id）
    conversation_id     UUID,                                       -- 关联会话（conversations.id，不建外键）；完成后向它汇报，未指定为 NULL
    agent_id            UUID         NOT NULL,                      -- 执行用的智能体（agents.id，不建外键），必须是本人的自建智能体且 allow_subagent = true
    goal                TEXT         NOT NULL,                      -- 目标，1-4000 字
    context             TEXT,                                       -- 背景（可选），最长 4000 字
    constraints         JSONB,                                      -- 执行约束对象（JSONB）：max_rounds / time_limit_minutes / cost_limit，键缺省取服务端默认
    status              VARCHAR(16)  NOT NULL DEFAULT 'queued',     -- 状态，见 CHECK
    pause_reason        VARCHAR(16),                                -- 暂停原因，见 CHECK；仅在 paused（或已请求暂停）时有值
    user_guidance       TEXT,                                       -- 用户指示（暂停 / 恢复时追加，多条用换行分隔），执行侧随目标一并带给子 agent
    plan                JSONB,                                      -- 子 agent 的执行计划（JSONB，后续里程碑接入）；未生成为 NULL
    rounds_used         INTEGER      NOT NULL DEFAULT 0,            -- 已使用的工具调用轮数（执行侧回填）
    usage               JSONB,                                      -- 用量汇总对象（JSONB）：input_tokens / output_tokens / cost；未回填为 NULL
    cost_amount         BIGINT,                                     -- 按用量汇总的费用（单位「分」，口径与用量模块一致）；无法计费或未回填为 NULL
    result              TEXT,                                       -- 执行结果（子 agent 的最终回答，截到 64 KiB）；未完成为 NULL
    error_message       TEXT,                                       -- 失败 / 取消的中文原因；成功为 NULL
    report_status       VARCHAR(16)  NOT NULL DEFAULT 'pending',    -- 汇报状态，见 CHECK
    dispatch_message_id UUID,                                       -- 派发任务的消息（messages.id，不建外键）；用户直接下达为 NULL
    report_message_id   UUID,                                       -- 汇报消息（messages.id，不建外键）；未汇报为 NULL
    started_at          TIMESTAMPTZ,                                -- 开始执行时间；排队中为 NULL
    finished_at         TIMESTAMPTZ,                                -- 执行结束时间；未结束为 NULL
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),         -- 创建时间
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()          -- 更新时间
);

-- 任务列表按用户 + 创建时间倒序翻页；按会话与状态过滤
CREATE INDEX idx_agent_tasks_user_created ON agent_tasks (user_id, created_at DESC);
CREATE INDEX idx_agent_tasks_conversation ON agent_tasks (conversation_id);
CREATE INDEX idx_agent_tasks_status ON agent_tasks (status);

ALTER TABLE agent_tasks ADD CONSTRAINT ck_agent_tasks_status
    CHECK (status IN ('queued', 'running', 'paused', 'completed', 'failed', 'cancelled', 'timeout'));
ALTER TABLE agent_tasks ADD CONSTRAINT ck_agent_tasks_pause_reason
    CHECK (pause_reason IS NULL OR pause_reason IN ('user', 'confirm', 'limit', 'error'));
ALTER TABLE agent_tasks ADD CONSTRAINT ck_agent_tasks_report_status
    CHECK (report_status IN ('pending', 'reported', 'skipped'));

-- agent_task_steps：子 agent 任务的执行步骤（任务卡片实时展示的数据源；
-- 实时写入由后续里程碑接入，当前只在收尾时写一条结果总览）。type /
-- status 由应用层写入前校验，CHECK 兜底。
CREATE TABLE agent_task_steps (
    id             UUID         PRIMARY KEY,                  -- 步骤 ID（uuid v7，应用层生成）
    task_id        UUID         NOT NULL,                     -- 所属任务（agent_tasks.id，不建外键）
    seq            INTEGER      NOT NULL,                     -- 步骤序号，从 1 开始；同任务内唯一
    type           VARCHAR(16)  NOT NULL,                     -- 类型，见 CHECK
    title          TEXT         NOT NULL DEFAULT '',          -- 步骤标题
    input_summary  TEXT,                                      -- 输入摘要（截断后的目标、参数或提示）
    output_summary TEXT,                                      -- 输出摘要（截断后的结果或工具返回）
    status         VARCHAR(16)  NOT NULL,                     -- 状态，见 CHECK
    duration_ms    BIGINT,                                    -- 步骤耗时毫秒；未结束为 NULL
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT now()        -- 步骤创建时间
);

-- 同一任务内步骤序号唯一（重复投递 / 重试写总览时天然幂等）；
-- (task_id, seq) 唯一索引兼作按任务取步骤的查询索引（task_id 为前缀）
CREATE UNIQUE INDEX idx_agent_task_steps_task_seq ON agent_task_steps (task_id, seq);

ALTER TABLE agent_task_steps ADD CONSTRAINT ck_agent_task_steps_type
    CHECK (type IN ('think', 'tool', 'message'));
ALTER TABLE agent_task_steps ADD CONSTRAINT ck_agent_task_steps_status
    CHECK (status IN ('running', 'done', 'failed', 'skipped'));

-- messages.task_id：把派发消息与汇报消息挂到任务上（后续里程碑接入；
-- 用户直接下达的任务为 NULL）。不建外键（跨模块）。
ALTER TABLE messages ADD COLUMN task_id UUID;
CREATE INDEX idx_messages_task_id ON messages (task_id);

COMMENT ON TABLE agent_tasks IS '子 agent 任务：用户直接下达或主 agent 派发一个目标，Worker 异步执行并回填结果、用量与耗时';
COMMENT ON COLUMN agent_tasks.id IS '任务 ID（uuid v7，应用层生成）';
COMMENT ON COLUMN agent_tasks.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN agent_tasks.conversation_id IS '关联会话 ID（conversations.id，不建外键）；任务完成后向它汇报，未指定为 NULL';
COMMENT ON COLUMN agent_tasks.agent_id IS '执行用的智能体 ID（agents.id，不建外键）；必须是本人的自建智能体且 allow_subagent = true';
COMMENT ON COLUMN agent_tasks.goal IS '目标，1-4000 字';
COMMENT ON COLUMN agent_tasks.context IS '背景（可选），最长 4000 字；随目标一并进入子 agent 的提示词';
COMMENT ON COLUMN agent_tasks.constraints IS '执行约束（JSONB）：{"max_rounds":轮数上限,"time_limit_minutes":时长上限（分钟）,"cost_limit":费用上限（分）}，键可缺省取服务端默认';
COMMENT ON COLUMN agent_tasks.status IS '状态：queued（排队）/ running（执行中）/ paused（已暂停，见 pause_reason）/ completed / failed / cancelled / timeout（超过时长上限被截断）';
COMMENT ON COLUMN agent_tasks.pause_reason IS '暂停原因：user（用户暂停）/ confirm（等待敏感操作确认）/ limit（超出轮数或费用上限）/ error（出错待处理）；仅在 paused（或已请求暂停）时有值';
COMMENT ON COLUMN agent_tasks.user_guidance IS '用户指示（暂停 / 恢复时经接口追加，多条用换行分隔）；执行侧随目标一并带给子 agent';
COMMENT ON COLUMN agent_tasks.plan IS '子 agent 的执行计划（JSONB，后续里程碑接入）；未生成为 NULL';
COMMENT ON COLUMN agent_tasks.rounds_used IS '已使用的工具调用轮数（执行侧回填）';
COMMENT ON COLUMN agent_tasks.usage IS '用量汇总（JSONB）：{"input_tokens":n,"output_tokens":n,"cost":"元"}；未回填为 NULL';
COMMENT ON COLUMN agent_tasks.cost_amount IS '按用量汇总的费用（单位「分」，口径与用量模块一致）；无法计费或未回填为 NULL';
COMMENT ON COLUMN agent_tasks.result IS '执行结果（子 agent 的最终回答，截到 64 KiB）；未完成为 NULL';
COMMENT ON COLUMN agent_tasks.error_message IS '失败 / 取消的中文原因（不含密钥值）；成功为 NULL';
COMMENT ON COLUMN agent_tasks.report_status IS '汇报状态：pending（待汇报，有会话可汇报）/ reported（已汇报）/ skipped（无需汇报：没有关联会话，或会话已删除）';
COMMENT ON COLUMN agent_tasks.dispatch_message_id IS '派发任务的消息 ID（messages.id，不建外键）；用户直接下达为 NULL';
COMMENT ON COLUMN agent_tasks.report_message_id IS '汇报消息 ID（messages.id，不建外键）；未汇报为 NULL';
COMMENT ON COLUMN agent_tasks.started_at IS '开始执行时间；排队中为 NULL';
COMMENT ON COLUMN agent_tasks.finished_at IS '执行结束时间；未结束为 NULL';
COMMENT ON COLUMN agent_tasks.created_at IS '创建时间；列表按它倒序';
COMMENT ON COLUMN agent_tasks.updated_at IS '更新时间';

COMMENT ON TABLE agent_task_steps IS '子 agent 任务的执行步骤：任务卡片实时展示的数据源（实时写入由后续里程碑接入）';
COMMENT ON COLUMN agent_task_steps.id IS '步骤 ID（uuid v7，应用层生成）';
COMMENT ON COLUMN agent_task_steps.task_id IS '所属任务 ID（agent_tasks.id，不建外键）';
COMMENT ON COLUMN agent_task_steps.seq IS '步骤序号，从 1 开始；同一任务内唯一';
COMMENT ON COLUMN agent_task_steps.type IS '步骤类型：think（推理）/ tool（工具调用）/ message（消息与结果总览）';
COMMENT ON COLUMN agent_task_steps.title IS '步骤标题';
COMMENT ON COLUMN agent_task_steps.input_summary IS '输入摘要（截断后的目标、参数或提示）';
COMMENT ON COLUMN agent_task_steps.output_summary IS '输出摘要（截断后的结果或工具返回）';
COMMENT ON COLUMN agent_task_steps.status IS '步骤状态：running（执行中）/ done（成功完成）/ failed（失败）/ skipped（跳过）';
COMMENT ON COLUMN agent_task_steps.duration_ms IS '步骤耗时毫秒；未结束为 NULL';
COMMENT ON COLUMN agent_task_steps.created_at IS '步骤创建时间';

COMMENT ON COLUMN messages.task_id IS '关联的子 agent 任务 ID（agent_tasks.id，不建外键）；派发与汇报消息挂载用，普通消息为 NULL';
