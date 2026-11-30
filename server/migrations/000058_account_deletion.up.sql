-- 000058 数据自主权（账号注销）：users 加 deleted_at 软删除标记，注销后
-- 登录、刷新令牌与全部受保护接口立即拒绝（账号行要等后台清理跑完才硬删，
-- 期间靠这个标记挡住一切请求）；account_purges 记录每个注销账号的后台
-- 清理进度（Worker 消费 agentmate.account.purge 队列，按固定顺序调用各
-- 模块的 PurgeUserData，第一遍后进入 settling 等在途工作收尾，再跑终局
-- 复查，全部成功后硬删用户行并删除进度行）。
ALTER TABLE users
    ADD COLUMN deleted_at timestamptz;

COMMENT ON COLUMN users.deleted_at IS '注销时刻（UTC）；非空表示账号已注销，登录 / 刷新令牌 / 受保护接口一律拒绝，等待后台清理完成后整行硬删';

CREATE TABLE account_purges (
    user_id         UUID PRIMARY KEY,                     -- 被注销的用户；不建跨模块外键（users 行最终会被硬删）
    state           TEXT        NOT NULL,                 -- queued / running / settling / done / failed（见下方 CHECK）
    attempts        INT         NOT NULL DEFAULT 0,       -- 已执行的清理尝试次数（含失败）
    run_started_at  timestamptz,                          -- 第一次进入 running 的时刻（settling 的 11 分钟等待以此为锚点）
    last_error      TEXT,                                 -- 最近一次失败的中文原因（模块名 + 脱敏根因，不含密码令牌）
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT ck_account_purges_state
        CHECK (state IN ('queued', 'running', 'settling', 'done', 'failed'))
);

COMMENT ON TABLE account_purges IS '账号注销的后台清理进度：服务端注销时写入 queued 并投递队列，Worker 首次尝试置 running（记 run_started_at）并累加 attempts，第一遍清理只清业务数据与邀请码引用、设备行（用户行保留，仍被 15201 拦截），成功进入 settling 等在途工作收尾，到点后跑终局复查（清迟到写入）、单独硬删用户行、置 done 并删除进度行；失败记 failed 与 last_error 后按队列重试 / 死信口径处理';

COMMENT ON COLUMN account_purges.state IS '清理状态：queued 已受理待清理（等 2 分钟收尾窗口）/ running 清理进行中（用户行保留）/ settling 第一遍清理完成，等待在途工作收尾（自 run_started_at 起 11 分钟）/ done 全部清理完成（终局复查与用户行硬删都已执行，进度行随即删除）/ failed 最近一次尝试失败（按队列重试，超限进死信队列）';
COMMENT ON COLUMN account_purges.attempts IS '清理尝试次数（首投计 1，每次重试再加 1）';
COMMENT ON COLUMN account_purges.run_started_at IS '第一次进入 running 的时刻（UTC）；settling 状态的第二遍清理以它为锚点等满 11 分钟';
COMMENT ON COLUMN account_purges.last_error IS '最近一次失败的原因摘要（模块名 + 脱敏后的根因，中文，不含密码 / 令牌 / 密钥值）';

-- 扫描补投用：注销清理兜底周期任务按 state（queued/failed/settling/滞留 running）
-- 且按 attempts 指数退避后仍未推进的行重新投递
CREATE INDEX idx_account_purges_state ON account_purges (state, updated_at);
