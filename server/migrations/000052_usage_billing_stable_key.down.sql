-- 000052 的回滚：能逆向的只有列注释（恢复 000041 的原文）。其余动作不可
-- 逆，逐条说明：
--   * remote_log_id 列类型在 000041 与 000052 都是 TEXT，不存在「长度收回」：
--     000052 没有改类型，只更新了注释（稳定键最长 128 字符装得进 TEXT）；
--   * 被 TRUNCATE / DELETE 清掉的 usage_billing_entries 与
--     usage_billing_providers 无法复原（数据被清掉重来），回滚后由下一轮
--     对账重新拉取与探测；
--   * 被回退成 unknown 的 usage_logs 已计费金额无法复原——旧值来自行号
--     错配逻辑（张冠李戴的金额），本来就不该保留。
COMMENT ON COLUMN usage_billing_entries.remote_log_id IS
    '远端日志 ID（原样存文本）；与 base_hash 联合唯一';
