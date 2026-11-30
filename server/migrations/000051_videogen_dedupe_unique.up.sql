-- 000051_videogen_dedupe_unique: 代码审查修复（生视频并发去重 + 对账复探
-- 与共享 Key 匹配 + 通知合并发送）。四个改动合一对迁移，up/down 成对。

-- 1) 生视频 60 秒去重从「先查后插」升级成部分唯一索引兜底：并发提交同一
--    提示词只有一条能落库，撞唯一索引的读出已有任务按去重返回。
--    原普通索引先删，只对在途状态的去重建唯一索引（终态行允许同提示词重提）。
DROP INDEX idx_video_jobs_dedup;
CREATE UNIQUE INDEX uq_video_jobs_dedup_active
    ON video_jobs (user_id, prompt)
    WHERE status IN ('queued', 'submitted', 'running');

COMMENT ON INDEX uq_video_jobs_dedup_active IS
    '同一用户同一提示词的在途生视频任务唯一：并发重复提交由唯一索引兜底，只有一条能落库';

-- 2) 渠道对账游标：探测复用时间与拉取时间分开。活跃渠道每轮拉取成功都会
--    刷新 last_synced_at，按它判断复探会让活跃渠道永不复探（用户改了渠道
--    地址后还沿用旧站的换算参数算钱）；key_hash 记录每轮拉取所用密钥的
--    哈希，两个渠道共用一把 Key 时对账候选按「同根地址且同 Key」圈定。
ALTER TABLE usage_billing_providers
    ADD COLUMN last_probed_at TIMESTAMPTZ,
    ADD COLUMN key_hash TEXT NOT NULL DEFAULT '';

COMMENT ON COLUMN usage_billing_providers.last_probed_at IS '最近一次探测 /api/status 的时间；复探只看它（24 小时一轮），拉取成功不刷新';
COMMENT ON COLUMN usage_billing_providers.key_hash IS '本轮拉取所用渠道密钥的 SHA-256 哈希（不是密文也不是明文）；还没有探测/拉取过为空串';

-- 3) 远端日志账本：上一轮没对上的账本行下一轮要重跑匹配——chat/
--    embedding/rerank 需要逐项核对 token 数（宁可不对也不能错配），得把
--    远端 token 数存下来；key_hash 让「重跑匹配」也只在同根地址同 Key 的
--    范围里取候选。
ALTER TABLE usage_billing_entries
    ADD COLUMN key_hash           TEXT NOT NULL DEFAULT '',
    ADD COLUMN prompt_tokens      BIGINT,
    ADD COLUMN completion_tokens  BIGINT;

COMMENT ON COLUMN usage_billing_entries.key_hash IS '拉到这条远端日志所用密钥的 SHA-256 哈希；重跑匹配时按它圈定同 Key 的候选';
COMMENT ON COLUMN usage_billing_entries.prompt_tokens IS '远端日志的输入 token 数；远端未给为 NULL';
COMMENT ON COLUMN usage_billing_entries.completion_tokens IS '远端日志的输出 token 数；远端未给为 NULL';

-- 4) 通知合并发送：同一用户、同一类型、同一 merge_key 下已有未读且未处理
--    的通知时更新那一条而不是新插，高频自动化不再刷爆收件箱。
ALTER TABLE notifications
    ADD COLUMN merge_key TEXT NOT NULL DEFAULT '';

COMMENT ON COLUMN notifications.merge_key IS
    '合并发送键：同用户同类型同键下已有未读且未处理的通知时更新那一条；不合并为空串';

-- 合并查找的主查询路径：只扫未读未处理的行
CREATE INDEX idx_notifications_user_type_merge
    ON notifications (user_id, type, merge_key)
    WHERE read_at IS NULL AND resolved_at IS NULL;
