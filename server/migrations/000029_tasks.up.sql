-- 000029_tasks: 待办与准时提醒模块的表（tasks）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 引用列不建外键，模块之间只通过 service 接口协作。

-- tasks 待办任务：自然语言或手动创建的一条待办，可带到期时间、提醒时间
-- 与重复规则。提醒先落库（规划书 3.5），由 Worker 周期任务按 remind_at
-- 领取投递；投递失败按退避重试，delivery_status 记录投递进展。
CREATE TABLE tasks (
    id                  UUID         PRIMARY KEY,
    user_id             UUID         NOT NULL,              -- 所属用户（users.id）
    title               VARCHAR(200) NOT NULL,              -- 标题，1-200 字
    notes               TEXT         NOT NULL DEFAULT '',   -- 备注，不超过 2000 字
    due_at              TIMESTAMPTZ,                        -- 到期时间，可空：没有到期时间
    remind_at           TIMESTAMPTZ,                        -- 提醒时间，可空：null 表示不提醒
    repeat_rule         JSONB,                              -- 重复规则（RepeatRule），见 jsonb 类型约束
    status              VARCHAR(16)  NOT NULL DEFAULT 'pending', -- pending/done/cancelled
    delivery_status     VARCHAR(16)  NOT NULL DEFAULT 'none',    -- none/scheduled/sent/failed
    delivery_attempts   SMALLINT     NOT NULL DEFAULT 0,    -- 已尝试投递的次数（退避与上限依据）
    next_attempt_at     TIMESTAMPTZ,                        -- 失败后下次允许重试的时间；超过重试上限后为 NULL
    delivery_claimed_at TIMESTAMPTZ,                        -- 投递任务领取时间；超过 5 分钟未结束由同一任务释放
    delivered_count     INTEGER      NOT NULL DEFAULT 0,    -- 已成功提醒的次数
    last_delivered_at   TIMESTAMPTZ,                        -- 最近一次成功提醒的时间
    source              VARCHAR(16)  NOT NULL DEFAULT 'manual', -- manual/agent/automation/system
    completed_at        TIMESTAMPTZ,                        -- 完成时间，未完成为 NULL
    created_at          TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ  NOT NULL DEFAULT now()
);

-- 用户的任务列表：按状态过滤、按提醒时间排序走这个复合索引
CREATE INDEX idx_tasks_user_status_remind ON tasks (user_id, status, remind_at);

-- 投递任务的扫描路径：只覆盖待投递的行（scheduled 到期、failed 退避到期）
CREATE INDEX idx_tasks_pending_delivery ON tasks (remind_at)
    WHERE status = 'pending' AND delivery_status IN ('scheduled', 'failed');

-- 领取超时释放的扫描路径
CREATE INDEX idx_tasks_delivery_claimed ON tasks (delivery_claimed_at);

-- 状态与来源只允许契约里的取值；重复规则必须是 JSON 对象
ALTER TABLE tasks ADD CONSTRAINT ck_tasks_status
    CHECK (status IN ('pending', 'done', 'cancelled'));
ALTER TABLE tasks ADD CONSTRAINT ck_tasks_delivery_status
    CHECK (delivery_status IN ('none', 'scheduled', 'sent', 'failed'));
ALTER TABLE tasks ADD CONSTRAINT ck_tasks_source
    CHECK (source IN ('manual', 'agent', 'automation', 'system'));
ALTER TABLE tasks ADD CONSTRAINT ck_tasks_repeat_rule_json
    CHECK (repeat_rule IS NULL OR jsonb_typeof(repeat_rule) = 'object');

COMMENT ON TABLE tasks IS '待办任务：待办清单与准时提醒的数据行，提醒由 Worker 按到期时间投递';
COMMENT ON COLUMN tasks.id IS '应用层生成的 UUID v7（internal/pkg/idgen 的 NewID）';
COMMENT ON COLUMN tasks.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN tasks.title IS '标题，1-200 字';
COMMENT ON COLUMN tasks.notes IS '备注，不超过 2000 字；提醒通知的正文';
COMMENT ON COLUMN tasks.due_at IS '到期时间；可空表示没有到期时间';
COMMENT ON COLUMN tasks.remind_at IS '提醒时间；NULL 表示不提醒。重复任务每次投递成功后由应用层按 repeat_rule 推进';
COMMENT ON COLUMN tasks.repeat_rule IS '重复规则，JSON 对象：freq（daily/weekly/monthly/yearly）、interval（1-12）、until 与 count 至多一个；NULL 表示不重复';
COMMENT ON COLUMN tasks.status IS '任务状态：pending 进行中、done 已完成、cancelled 已取消';
COMMENT ON COLUMN tasks.delivery_status IS '投递状态：none 无提醒时间、scheduled 待投递、sent 本次已投递（重复任务会被置回 scheduled）、failed 投递失败';
COMMENT ON COLUMN tasks.delivery_attempts IS '当前一轮的投递尝试次数；投递成功或用户改期后归零';
COMMENT ON COLUMN tasks.next_attempt_at IS '投递失败后下次允许重试的时间；NULL 表示不在自动重试（超过上限或无失败）';
COMMENT ON COLUMN tasks.delivery_claimed_at IS '投递任务领取时间，多实例互斥依据；领取超过 5 分钟未结束由周期任务释放';
COMMENT ON COLUMN tasks.delivered_count IS '已成功提醒的次数，重复任务的 count 上限按它判断';
COMMENT ON COLUMN tasks.last_delivered_at IS '最近一次成功提醒的时间';
COMMENT ON COLUMN tasks.source IS '任务来源：manual 手动、agent 对话智能体代建、automation 自动化、system 系统';
COMMENT ON COLUMN tasks.completed_at IS '完成时间；状态为 done 时有值';
