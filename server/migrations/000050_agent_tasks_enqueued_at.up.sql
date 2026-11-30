-- 000050_agent_tasks_enqueued_at: 子 agent 任务的补投节流与中断计数。
-- 1. last_enqueued_at：最近一次把任务消息发布到队列的时刻（创建入队与
--    恢复补投 / 周期补投成功后都更新）。补投周期任务用它节流：只补投
--    「距上次入队超过退避间隔」的滞留 queued 任务，退避逐次加长
--    （2 → 5 → 15 分钟封顶），不再每 30 秒全量重发。
-- 2. interrupted_count：任务因服务重启被中断的累计次数。执行侧把被中断
--    的任务放回 queued 重新排队，累计 3 次后置 failed（多次被服务重启
--    中断），避免无限重试。
-- 两列都由应用层维护；不建外键（仓库规约）。

ALTER TABLE agent_tasks
    ADD COLUMN last_enqueued_at TIMESTAMPTZ,
    ADD COLUMN interrupted_count INTEGER NOT NULL DEFAULT 0;

-- 补投候选扫描：滞留 queued 且「上次入队时间（缺省取创建时间）」可按
-- 表达式索引过滤；部分索引只覆盖 queued，体积极小。
CREATE INDEX idx_agent_tasks_queued_requeue ON agent_tasks
    (COALESCE(last_enqueued_at, created_at))
    WHERE status = 'queued';

COMMENT ON COLUMN agent_tasks.last_enqueued_at IS
    '最近一次把任务消息发布到队列的时刻（创建入队 / 恢复补投 / 周期补投成功后更新）；NULL 表示消息已投出但时刻未记录（迁移前的旧数据，按创建时间计）';
COMMENT ON COLUMN agent_tasks.interrupted_count IS
    '任务因服务重启被中断的累计次数：中断后放回 queued 重新排队，累计 3 次后置 failed（多次被服务重启中断）';
