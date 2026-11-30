-- 000064_worker_failures: Worker 运行时的失败落表（周期任务失败 / 队列消费重试耗尽）。
-- 之前这两类失败只进日志，管理员运行监控里只能看到死信计数；落表后经 opsmon
-- 的 FailureReporter 进入「最近失败」分区。同一 (kind, name, error_hash) 的
-- 重复失败合并为一行累加 count：周期任务与毒消息会按间隔反复失败，逐条落表
-- 会把监控页刷满同因记录；error_hash 是错误摘要的稳定哈希（应用层写入时
-- 计算），error_message 保留第一次的原文。这是 Worker 进程运行时自身的能力，
-- 不属于任何业务模块，因此没有跨模块外键；过期行由 Worker 的 workerfail.prune
-- 周期任务按保留期清理。
CREATE TABLE worker_failures (
    id                UUID        PRIMARY KEY,          -- 行 ID，应用层经 internal/pkg/idgen 生成 UUID v7，数据库不生成
    kind              TEXT        NOT NULL,             -- 失败类别：job=周期任务 / consumer=队列消费重试耗尽
    name              TEXT        NOT NULL,             -- 任务名（kind=job）或队列名（kind=consumer）
    error_hash        TEXT        NOT NULL,             -- 错误摘要的稳定哈希（sha256 前 32 个十六进制字符），同键合并
    error_message     TEXT        NOT NULL,             -- 首次出现的错误原文（按 rune 截 500 字符），合并时不覆盖
    count             INTEGER     NOT NULL DEFAULT 1,   -- 累计出现次数，同键每落表一次加一
    first_occurred_at TIMESTAMPTZ NOT NULL,             -- 首次出现时间
    last_occurred_at  TIMESTAMPTZ NOT NULL,             -- 最近一次出现时间，监控按它倒序取数、保留期按它清理
    CONSTRAINT ck_worker_failures_kind CHECK (kind IN ('job', 'consumer')),
    CONSTRAINT uq_worker_failures_dedupe UNIQUE (kind, name, error_hash)
);

-- 运行监控「最近失败」按 last_occurred_at 倒序取时间窗口内的记录，清理任务
-- 也按它定位过期行；主键之外的唯一访问路径只有这一条。
CREATE INDEX idx_worker_failures_last_occurred ON worker_failures (last_occurred_at DESC);

COMMENT ON TABLE worker_failures IS 'Worker 运行时失败：周期任务失败与队列消费重试耗尽的去重落表，供管理员运行监控「最近失败」取数';
COMMENT ON COLUMN worker_failures.id IS '行 ID（UUID v7，应用层生成）；无跨模块外键';
COMMENT ON COLUMN worker_failures.kind IS '失败类别：job=周期任务返回错误 / consumer=队列消费重试耗尽转投死信';
COMMENT ON COLUMN worker_failures.name IS '任务名（kind=job）或队列名（kind=consumer），与 kind 一起构成归属维度';
COMMENT ON COLUMN worker_failures.error_hash IS '错误摘要的稳定哈希（sha256 前 32 个十六进制字符，应用层计算）；与 kind、name 联合唯一，重复失败按它合并';
COMMENT ON COLUMN worker_failures.error_message IS '首次出现的错误原文（应用层按 rune 截 500 字符）；合并计数时不覆盖，保留第一次的原文';
COMMENT ON COLUMN worker_failures.count IS '累计出现次数：首次插入为 1，同键每落表一次加一';
COMMENT ON COLUMN worker_failures.first_occurred_at IS '该失败首次出现的时刻（UTC）';
COMMENT ON COLUMN worker_failures.last_occurred_at IS '该失败最近一次出现的时刻（UTC）；监控按它倒序取数，清理按它判断过期';
