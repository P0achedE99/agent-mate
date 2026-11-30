-- 000030_finance: 轻量记账模块的表（expenses 流水、budgets 预算，规划书 M3 P1–P4）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id 不建外键，模块之间只通过 service 接口协作。
-- 金额一律整数「分」（规划书第 6 章），不经浮点；月份按 UTC+8 归属。

-- CHECK 约束里不允许子查询，元素级的 jsonb 数组校验包成 IMMUTABLE 函数
-- 供约束调用。两个函数只被 000030 的约束使用，down 迁移随表一起删除。
CREATE FUNCTION finance_is_number_array(v JSONB) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT v = '[]'::jsonb OR (
        jsonb_typeof(v) = 'array' AND NOT EXISTS (
            SELECT 1 FROM jsonb_array_elements(v) el
            WHERE jsonb_typeof(el) IS DISTINCT FROM 'number'
        )
    );
$$;

CREATE FUNCTION finance_is_alerted_array(v JSONB) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT v = '[]'::jsonb OR (
        jsonb_typeof(v) = 'array' AND NOT EXISTS (
            SELECT 1 FROM jsonb_array_elements(v) el
            WHERE NOT (
                jsonb_typeof(el) = 'object'
                AND el ? 'period'
                AND jsonb_typeof(el -> 'period') = 'string'
                AND el ? 'threshold'
                AND jsonb_typeof(el -> 'threshold') = 'number'
            )
        )
    );
$$;

-- expenses 流水：一笔支出或收入。列与契约 fragments/finance.yaml 的
-- Expense schema 对应；分类是固定清单（契约里逐项列出），方向与分类的
-- 匹配由应用层校验，数据库只约束方向取值本身。
CREATE TABLE expenses (
    id           UUID         PRIMARY KEY,
    user_id      UUID         NOT NULL,                -- 所属用户（users.id）
    amount_minor BIGINT       NOT NULL,                -- 金额，整数分，见检查约束
    currency     CHAR(3)      NOT NULL DEFAULT 'CNY',  -- 币种，首期固定人民币
    direction    VARCHAR(8)   NOT NULL,                -- expense 支出 / income 收入，见检查约束
    category     VARCHAR(32)  NOT NULL,                -- 固定分类清单，见契约 fragments/finance.yaml
    occurred_at  TIMESTAMPTZ  NOT NULL,                -- 发生时间（带时区）
    note         VARCHAR(500) NOT NULL DEFAULT '',     -- 备注，最长 500 字
    source       VARCHAR(16)  NOT NULL DEFAULT 'manual', -- manual/agent/voice/automation，见检查约束
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT now(),
    CONSTRAINT ck_expenses_amount CHECK (amount_minor > 0),
    CONSTRAINT ck_expenses_direction CHECK (direction IN ('expense', 'income')),
    CONSTRAINT ck_expenses_source CHECK (source IN ('manual', 'agent', 'voice', 'automation'))
);

-- 流水列表按 (user_id, occurred_at DESC) 分页；分类统计走 (user_id, category, occurred_at)
CREATE INDEX idx_expenses_user_occurred ON expenses (user_id, occurred_at DESC);
CREATE INDEX idx_expenses_user_category_occurred ON expenses (user_id, category, occurred_at);

COMMENT ON TABLE expenses IS '流水：一笔支出或收入（规划书 P2）';
COMMENT ON COLUMN expenses.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN expenses.amount_minor IS '金额，整数「分」，>0，上限 100 亿分（应用层校验）';
COMMENT ON COLUMN expenses.currency IS '币种，ISO 4217，首期固定 CNY';
COMMENT ON COLUMN expenses.direction IS '收支方向：expense 支出、income 收入';
COMMENT ON COLUMN expenses.category IS '固定分类清单的键，支出与收入各有清单，见契约 fragments/finance.yaml';
COMMENT ON COLUMN expenses.occurred_at IS '发生时间（带时区）；一句话记账由模型解析，缺省落当前时间';
COMMENT ON COLUMN expenses.note IS '备注，最长 500 字';
COMMENT ON COLUMN expenses.source IS '来源：manual 手动、agent 智能体代记、voice 语音、automation 自动化';

-- budgets 预算：每月一个总预算（category 为 NULL）或分类预算（规划书 P4）。
-- alerted 存「周期键 + 档位」的已告警记录，新周期开始时应用层只看当前周期键，
-- 档位自动视为清零，不需要定时清数据。
CREATE TABLE budgets (
    id               UUID        PRIMARY KEY,
    user_id          UUID        NOT NULL,               -- 所属用户（users.id）
    period           VARCHAR(8)  NOT NULL,               -- 周期，首期只有 month，见检查约束
    category         VARCHAR(32),                        -- 预算范围：NULL 表示总预算
    limit_minor      BIGINT      NOT NULL,               -- 额度，整数分，见检查约束
    alert_thresholds JSONB       NOT NULL,               -- 提醒档位（占比数组），如 [0.8]，见检查约束
    enabled          BOOLEAN     NOT NULL DEFAULT TRUE,  -- 停用后不参与预算检查
    alerted          JSONB       NOT NULL DEFAULT '[]'::jsonb, -- 已告警记录 [{"period":"2026-11","threshold":0.8}]，见检查约束
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT ck_budgets_period CHECK (period = 'month'),
    CONSTRAINT ck_budgets_limit CHECK (limit_minor > 0),
    CONSTRAINT ck_budgets_alert_thresholds CHECK (finance_is_number_array(alert_thresholds)),
    CONSTRAINT ck_budgets_alerted CHECK (finance_is_alerted_array(alerted))
);

-- 同一用户同一周期同一范围只能有一个预算；NULLS NOT DISTINCT（PG 15+）
-- 让总预算（category 为 NULL）也参与唯一性，两个总预算被拦下。
ALTER TABLE budgets ADD CONSTRAINT uq_budgets_user_period_category
    UNIQUE NULLS NOT DISTINCT (user_id, period, category);

COMMENT ON TABLE budgets IS '预算：每月一个总预算或分类预算，超档提醒（规划书 P4）';
COMMENT ON COLUMN budgets.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN budgets.period IS '预算周期，首期只有 month；月份按 UTC+8 归属';
COMMENT ON COLUMN budgets.category IS '预算范围：NULL 表示总预算，给了就必须是支出分类（应用层校验）';
COMMENT ON COLUMN budgets.limit_minor IS '额度，整数「分」，>0';
COMMENT ON COLUMN budgets.alert_thresholds IS '提醒档位：0.5–1 的比例数组，升序不重复，最多 3 个，默认 [0.8]（应用层校验）';
COMMENT ON COLUMN budgets.enabled IS '停用开关，停用后不参与预算检查';
COMMENT ON COLUMN budgets.alerted IS '已告警记录，元素形如 {"period":"2026-11","threshold":0.8}；按周期键判断，新周期自动视为清零';
