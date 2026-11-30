-- 000041_usage_billing: 实际消耗对账（规划书「实际消耗对账」）。
-- 中转站（new-api 一类）渠道有逐次消耗日志接口，Worker 周期拉取后与本地
-- usage_logs 逐条对上，把真实金额回填进 cost；usage_logs 只加「费用来源」
-- 与「对账明细」两列。游标与远端日志两张表都在 usagex（usage_logs 的
-- 所有者）名下经窄方法读写，对账模块（usagebill）不直接拼 SQL。
-- provider_id / usage_log_id 是引用列但不建外键——迁移里禁止跨模块外键，
-- 模块之间只通过 service 接口协作。

-- 费用来源：unknown 未知（默认，待对账）、billed 渠道实际扣费（对账回填）、
-- reported 调用方自己算好的（当前没有这样的调用方，字段先就位）。
ALTER TABLE usage_logs
    ADD COLUMN cost_source TEXT NOT NULL DEFAULT 'unknown';

-- 对账明细：quota、分组、计费模式、渠道单价、远端日志 ID、币种等；
-- 未对账为 NULL。不含任何密钥。
ALTER TABLE usage_logs
    ADD COLUMN billing_detail JSONB;

COMMENT ON COLUMN usage_logs.cost_source IS
    '费用来源：unknown 未知（待对账或渠道不支持）、billed 渠道实际扣费、reported 调用方自报';
COMMENT ON COLUMN usage_logs.billing_detail IS
    '对账明细（JSON）：quota、分组、计费模式、渠道单价、远端日志 ID、币种；未对账为 NULL';

-- 对账的候选查询按渠道 + 模型 + 时间窗取未计价记录
CREATE INDEX idx_usage_logs_provider_model_created
    ON usage_logs (provider_id, model, created_at);

-- 渠道对账游标：一个渠道一行。base_hash 是根地址（去掉 /v数字 后）的
-- 哈希去重键——两个渠道共用一把 Key 与同一个中转站时，靠它 + 远端日志
-- 唯一键保证同一条远端消耗日志只被消费一次。
CREATE TABLE usage_billing_providers (
    provider_id    UUID           PRIMARY KEY,
    base_hash      TEXT           NOT NULL,
    supported      BOOLEAN        NOT NULL,
    quota_per_unit NUMERIC(20, 4),
    currency       TEXT           NOT NULL DEFAULT '',
    rate           NUMERIC(14, 6),
    cursor         BIGINT,                              -- 已拉到的远端秒级时间；NULL 表示还没拉过
    last_synced_at TIMESTAMPTZ,                         -- 最近一次成功探测/拉取的时间
    last_error     TEXT,                                -- 最近一次失败的原因（中文，不含密钥）；成功后清空
    updated_at     TIMESTAMPTZ    NOT NULL DEFAULT now()
);

COMMENT ON TABLE usage_billing_providers IS '渠道对账游标：每个渠道的探测结论、汇率参数与拉取进度';
COMMENT ON COLUMN usage_billing_providers.base_hash IS '渠道根地址（去掉结尾 /v数字 段）的哈希，跨渠道去重键';
COMMENT ON COLUMN usage_billing_providers.supported IS '渠道是否支持消耗日志接口（探测结论）；false 时本轮对账跳过';
COMMENT ON COLUMN usage_billing_providers.quota_per_unit IS '每单位货币的 quota 数（远端 /api/status 探测值）；未探测为 NULL';
COMMENT ON COLUMN usage_billing_providers.currency IS '币种（如 CNY，取远端 quota_display_type）；未知为空串';
COMMENT ON COLUMN usage_billing_providers.rate IS '金额换算系数（远端 price，缺省取 usd_exchange_rate，再缺省 1）；未探测为 NULL';
COMMENT ON COLUMN usage_billing_providers.cursor IS '已拉取到的远端日志秒级时间（含 60 秒重叠窗）；NULL 表示还没拉过';
COMMENT ON COLUMN usage_billing_providers.last_synced_at IS '最近一次成功探测或拉取的时间；24 小时内探测过就不再重复探测';
COMMENT ON COLUMN usage_billing_providers.last_error IS '最近一次探测/拉取失败原因的中文说明，不含密钥与凭证；成功后清空';

-- 远端消耗日志的落地与去重账本：(base_hash, remote_log_id) 唯一——同一条
-- 远端日志只被消费一次；匹配不上的留着（usage_log_id 为空），不丢弃。
CREATE TABLE usage_billing_entries (
    id            UUID           PRIMARY KEY,
    base_hash     TEXT           NOT NULL,
    remote_log_id TEXT           NOT NULL,
    provider_id   UUID,                                -- 拉到这条日志的渠道；NULL 表示来源渠道已删除
    usage_log_id  UUID,                                -- 对上的本地用量记录；没对上为 NULL
    model         TEXT           NOT NULL DEFAULT '',  -- 远端记录的模型名（原样保存）
    quota         NUMERIC(20, 4) NOT NULL DEFAULT 0,   -- 远端扣减的 quota 数
    cost          NUMERIC(14, 6) NOT NULL DEFAULT 0,   -- 换算后的金额（元）；免费分组 quota=0 也是 0 元
    billed_at     TIMESTAMPTZ    NOT NULL,             -- 远端记录时间（created_at 秒级时间戳换算）
    detail        JSONB,                               -- 远端明细（分组、计费模式、渠道单价等），可空
    created_at    TIMESTAMPTZ    NOT NULL DEFAULT now(),
    CONSTRAINT uq_usage_billing_entries_remote UNIQUE (base_hash, remote_log_id)
);

CREATE INDEX idx_usage_billing_entries_usage_log ON usage_billing_entries (usage_log_id);

COMMENT ON TABLE usage_billing_entries IS '远端消耗日志账本：拉到的逐次扣费记录与本地用量的匹配结果';
COMMENT ON COLUMN usage_billing_entries.remote_log_id IS '远端日志 ID（原样存文本）；与 base_hash 联合唯一';
COMMENT ON COLUMN usage_billing_entries.usage_log_id IS '匹配到的本地用量记录（usage_logs.id）；没对上为 NULL';
COMMENT ON COLUMN usage_billing_entries.cost IS '换算后的金额（元）；远端 quota=0（免费分组）也是已计费 0 元';
COMMENT ON COLUMN usage_billing_entries.billed_at IS '远端扣费时间（日志 created_at 秒级时间戳换算）';
