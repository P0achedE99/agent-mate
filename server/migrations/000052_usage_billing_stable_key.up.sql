-- 000052_usage_billing_stable_key: 远端消耗日志账本改用稳定键去重。
-- 000041 引入的账本用远端 /api/log/token 返回的 id 做 (base_hash,
-- remote_log_id) 唯一键，实测该 id 不是稳定标识，而是「按时间倒序的行号」：
-- 最新一条永远是 1，每来一条新日志所有行号整体平移。于是新日志的 1 号与
-- 账本里旧日志的 1 号撞键，对账把它当成「已处理过的那条」去读旧行，把旧
-- 金额匹配到新调用上（联调实证：一次 22500 quota（¥0.045）的生图被记成
-- 早前 1312500 quota（¥2.625）的视频费用），真正的新费用永远入不了账。
-- 代码侧同步改为稳定键：upstream_request_id 优先，其次 request_id，都没有
-- 时用计费要素 created_at|model_name|quota|prompt_tokens|completion_tokens|
-- token_name|type 的 SHA-256；同批 upstream_request_id 相同但内容不同的
-- 拆条日志加 "#序号" 区分，全部保留。remote_log_id 从此存稳定键（最长
-- 128 字符），远端原始 id 只作展示不再参与任何去重。

-- remote_log_id 在 000041 就是 TEXT（无长度上限），128 字符的稳定键装得下，
-- 无需改类型；这里把列注释更新成稳定键的语义。
COMMENT ON COLUMN usage_billing_entries.remote_log_id IS
    '远端消耗日志的稳定键（最长 128 字符）：upstream_request_id 优先，其次 request_id，都没有时为计费要素的 SHA-256（sha: 前缀），同批同键的拆条日志加 #序号；远端返回的原始 id 是按时间倒序的行号（会平移），只作展示不参与去重；与 base_hash 联合唯一';

-- 旧键语义下写出的数据全部作废：账本里的 remote_log_id 是会平移的行号、
-- 内容可能张冠李戴；渠道的游标与探测结论也都来自错配逻辑的轮次（这些
-- 表开发环境里只有联调当天的测试数据）。清掉重来，下一轮对账按稳定键
-- 重新拉取、重新落账、重新探测。
TRUNCATE TABLE usage_billing_entries;
DELETE FROM usage_billing_providers;

-- 已按旧逻辑回填过的金额全部回退：cost_source = 'billed' 的行回到
-- unknown、金额清零、明细置空，让对账用稳定键重新对一遍（reported 是
-- 调用方自报的，与远端账本无关，不动）。
UPDATE usage_logs
SET cost = 0,
    cost_source = 'unknown',
    billing_detail = NULL
WHERE cost_source = 'billed';
