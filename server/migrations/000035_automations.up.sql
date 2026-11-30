-- 000035_automations: 自动化模块的表（automations、automation_runs）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id / agent_id / conversation_id 只是引用列，
-- 不建跨模块外键，模块之间只通过 service 接口协作。
-- 业务码号段 138xx（契约注释与 internal/module/automation/model.go）。

-- automations：用户定义的自动化（定时或 Webhook 触发一个智能体并执行动作）。
-- 列与契约 Automation schema 对应。触发器是 JSONB 对象：
--   {"type":"schedule","cron":"<5 段：分 时 日 月 周>"}（时区固定 UTC+8）或
--   {"type":"webhook"}。
-- next_run_at 只对 schedule 触发器有意义：创建或修改表达式时由应用层
-- 用 automation.NextRunAfter 算出；每次触发后由 Worker 调度器推进。
-- webhook_token_hash 是入站触发令牌的 SHA-256 十六进制：明文只在创建与
-- 轮换的响应里出现一次，任何接口、日志都不回显明文或哈希。
CREATE TABLE automations (
    id                 UUID         PRIMARY KEY,             -- 自动化 ID（uuid v7，应用层生成）
    user_id            UUID         NOT NULL,                -- 所属用户（users.id）
    name               VARCHAR(64)  NOT NULL,                -- 名称，同一用户内唯一
    description        TEXT         NOT NULL DEFAULT '',     -- 描述
    enabled            BOOLEAN      NOT NULL DEFAULT TRUE,   -- 是否启用；停用的不触发，next_run_at 保留计算值
    agent_id           UUID         NOT NULL,                -- 运行时使用的智能体（agents.id，不建外键）
    prompt             TEXT         NOT NULL,                -- 运行提示词，最长 8000 字符
    "trigger"          JSONB        NOT NULL,                -- 触发器对象：schedule（含 cron）或 webhook
    actions            JSONB        NOT NULL DEFAULT '[]'::jsonb, -- 动作数组（0-5 个，按顺序执行）；webhook 动作的 secret 只存密文与掩码
    webhook_token_hash TEXT,                                 -- 入站触发令牌的 SHA-256 十六进制；非 webhook 触发器为 NULL
    next_run_at        TIMESTAMPTZ,                          -- 下次定时运行时间（UTC+8 计算）；webhook 触发器为 NULL
    last_run_at        TIMESTAMPTZ,                          -- 最近一次运行开始时间；从未运行为 NULL（由执行方回填）
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 同一用户的自动化名唯一；调度器扫描到期的定时任务走 (enabled, next_run_at)；
-- 入站触发按令牌哈希查自动化，唯一索引兼作查询索引
CREATE UNIQUE INDEX idx_automations_user_name ON automations (user_id, name);
CREATE INDEX idx_automations_user_id ON automations (user_id);
CREATE INDEX idx_automations_enabled_next_run ON automations (enabled, next_run_at);
CREATE UNIQUE INDEX idx_automations_token_hash ON automations (webhook_token_hash);

-- trigger 必须是对象且 type 只允许两种；schedule 必须带 cron；
-- actions 必须是 JSON 数组（元素形状由应用层校验）
ALTER TABLE automations ADD CONSTRAINT ck_automations_trigger_type
    CHECK (jsonb_typeof("trigger") = 'object'
           AND "trigger"->>'type' IN ('schedule', 'webhook'));
ALTER TABLE automations ADD CONSTRAINT ck_automations_trigger_cron
    CHECK ("trigger"->>'type' <> 'schedule' OR "trigger"->>'cron' IS NOT NULL);
ALTER TABLE automations ADD CONSTRAINT ck_automations_actions_array
    CHECK (jsonb_typeof(actions) = 'array');

-- automation_runs：自动化运行记录。每次触发（定时/入站 Webhook/手动）先建
-- 一条 status=queued 的记录并入队，执行方（Worker 消费者，后续里程碑）
-- 领取后推进状态。output 截到 64 KiB。
CREATE TABLE automation_runs (
    id              UUID         PRIMARY KEY,             -- 运行记录 ID（uuid v7，应用层生成）
    automation_id   UUID         NOT NULL,                -- 所属自动化（automations.id，不建外键）
    user_id         UUID         NOT NULL,                -- 冗余所属用户（automations.user_id），按用户查询与清理用
    status          VARCHAR(16)  NOT NULL DEFAULT 'queued', -- 运行状态，见 CHECK
    trigger_type    VARCHAR(16)  NOT NULL,                -- 触发来源：schedule / webhook / manual
    started_at      TIMESTAMPTZ,                          -- 开始执行时间；排队中为 NULL
    finished_at     TIMESTAMPTZ,                          -- 执行结束时间；未结束为 NULL
    duration_ms     BIGINT,                                -- 耗时毫秒；未结束为 NULL
    output          TEXT,                                  -- 智能体运行输出（截到 64 KiB）；未运行为 NULL
    error_message   TEXT,                                  -- 失败的中文原因；成功为 NULL
    usage           JSONB,                                 -- 本次运行的 token 用量（执行方回填）；未回填为 NULL
    conversation_id UUID,                                  -- 运行产生的会话（执行方回填，conversations.id，不建外键）
    action_results  JSONB,                                 -- 动作执行结果数组（执行方回填）；未回填为 NULL
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()     -- 入队时间；运行记录列表按它倒序
);

-- 运行记录列表按自动化 + 入队时间倒序翻页；按用户查全部运行走 user_id
CREATE INDEX idx_automation_runs_automation_created ON automation_runs (automation_id, created_at DESC);
CREATE INDEX idx_automation_runs_user_id ON automation_runs (user_id);

ALTER TABLE automation_runs ADD CONSTRAINT ck_automation_runs_status
    CHECK (status IN ('queued', 'running', 'success', 'failed', 'timeout', 'skipped'));
ALTER TABLE automation_runs ADD CONSTRAINT ck_automation_runs_trigger_type
    CHECK (trigger_type IN ('schedule', 'webhook', 'manual'));

COMMENT ON TABLE automations IS '自动化：定时（cron，UTC+8）或入站 Webhook 触发一个智能体运行并按顺序执行动作';
COMMENT ON COLUMN automations.id IS '自动化 ID（uuid v7，应用层生成）';
COMMENT ON COLUMN automations.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN automations.name IS '名称，同一用户内唯一，1-64 字符';
COMMENT ON COLUMN automations.description IS '描述，最长 1024 字符';
COMMENT ON COLUMN automations.enabled IS '是否启用；停用后不触发，next_run_at 保留计算值，重新启用时若已过期由开关逻辑重算';
COMMENT ON COLUMN automations.agent_id IS '运行时使用的智能体 ID（agents.id），必须属于本人或内置；不建外键';
COMMENT ON COLUMN automations.prompt IS '运行提示词，1-8000 字符';
COMMENT ON COLUMN automations."trigger" IS '触发器对象（JSONB）：{"type":"schedule","cron":"分 时 日 月 周"}（UTC+8）或 {"type":"webhook"}';
COMMENT ON COLUMN automations.actions IS '动作数组（JSONB，0-5 个）：notify（站内通知）/ create_todo（创建待办，title_template 可用 {{output}}）/ webhook（POST 到外部地址，url http(s)，secret 只存密文与掩码）';
COMMENT ON COLUMN automations.webhook_token_hash IS '入站触发令牌的 SHA-256 十六进制（令牌 32 字节随机数 base64url，明文只在创建与轮换响应出现一次）；非 webhook 触发器为 NULL';
COMMENT ON COLUMN automations.next_run_at IS '下次定时运行时间（按 UTC+8 计算）；创建/修改表达式/重新启用（已过期）时重算，每次触发后由调度器推进；webhook 触发器为 NULL';
COMMENT ON COLUMN automations.last_run_at IS '最近一次运行开始时间；从未运行为 NULL';
COMMENT ON COLUMN automations.created_at IS '创建时间';
COMMENT ON COLUMN automations.updated_at IS '更新时间';

COMMENT ON TABLE automation_runs IS '自动化运行记录：触发即建 queued 记录入队，执行方回填状态、输出、用量与动作结果';
COMMENT ON COLUMN automation_runs.id IS '运行记录 ID（uuid v7，应用层生成）';
COMMENT ON COLUMN automation_runs.automation_id IS '所属自动化 ID（automations.id）；删除自动化时级联删除';
COMMENT ON COLUMN automation_runs.user_id IS '所属用户 ID（冗余 automations.user_id，便于按用户查询）';
COMMENT ON COLUMN automation_runs.status IS '状态：queued（已入队）/ running（执行中）/ success / failed / timeout / skipped（停用、错过窗口等原因未执行）';
COMMENT ON COLUMN automation_runs.trigger_type IS '触发来源：schedule（定时）/ webhook（入站触发）/ manual（手动运行）';
COMMENT ON COLUMN automation_runs.started_at IS '开始执行时间；排队中为 NULL';
COMMENT ON COLUMN automation_runs.finished_at IS '执行结束时间；未结束为 NULL';
COMMENT ON COLUMN automation_runs.duration_ms IS '执行耗时毫秒；未结束为 NULL';
COMMENT ON COLUMN automation_runs.output IS '智能体运行输出，截到 64 KiB；未运行为 NULL';
COMMENT ON COLUMN automation_runs.error_message IS '失败的中文原因（不含密钥值）；成功为 NULL';
COMMENT ON COLUMN automation_runs.usage IS '本次运行的 token 用量（JSONB，执行方回填）；未回填为 NULL';
COMMENT ON COLUMN automation_runs.conversation_id IS '运行产生的会话 ID（执行方回填，conversations.id，不建外键）；无会话为 NULL';
COMMENT ON COLUMN automation_runs.action_results IS '动作执行结果数组（JSONB，执行方回填）；未回填为 NULL';
COMMENT ON COLUMN automation_runs.created_at IS '入队时间；运行记录列表按它倒序';
