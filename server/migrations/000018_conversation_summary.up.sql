-- 000018_conversation_summary: 长对话滚动摘要（规划书 M2A B8）。
-- 对话变长后，较早历史由 Worker 异步压缩成一份滚动摘要；组装上下文时用
-- 「摘要 + 最近若干轮原文」代替全部历史。四列各司其职：
--   summary_text：摘要正文，随对话滚动更新，空串表示尚无摘要；
--   summary_upto_message_id：摘要覆盖到分支链上的哪条消息（messages.id）。
--     组装上下文时只有当前父链经过覆盖点才使用摘要（用户从更早消息分叉
--     出新分支时链不经过覆盖点，此时不用摘要、按原预算裁剪）；
--   summary_claimed_at：在途摘要任务的领取时间。多实例领取互斥靠「带
--     此列 IS NULL 条件的更新语句看影响行数」实现，卡住判定也按它；
--   summary_msg_count：摘要落库时覆盖点在链上的序号（被摘要覆盖的消息
--     条数）。冗余计数让会话列表不必为每个会话回溯消息骨架；用户从更早
--     消息分叉后展示可能暂时滞后，到下一次摘要落库自动纠正。
-- 000007 预留的 rolling_summary 列自建表以来没有任何读写（全库检索只有
-- 表模型的一个字段映射，功能从未上线），删除并由上述四列取代。

ALTER TABLE conversations
    ADD COLUMN summary_text TEXT NOT NULL DEFAULT '',
    ADD COLUMN summary_upto_message_id UUID,
    ADD COLUMN summary_claimed_at TIMESTAMPTZ,
    ADD COLUMN summary_msg_count INTEGER NOT NULL DEFAULT 0;

ALTER TABLE conversations DROP COLUMN rolling_summary;

COMMENT ON COLUMN conversations.summary_text IS
    '长对话滚动摘要：较早历史由后台压缩成一段归纳存这里，随对话滚动更新；空串表示尚无摘要';
COMMENT ON COLUMN conversations.summary_upto_message_id IS
    '摘要覆盖到的消息 ID（messages.id）；组装上下文时只有当前父链经过它才使用摘要，NULL 表示从未摘要过';
COMMENT ON COLUMN conversations.summary_claimed_at IS
    '当前在途摘要任务的领取时间；NULL 表示无在途任务，卡住判定按它判断';
COMMENT ON COLUMN conversations.summary_msg_count IS
    '被摘要覆盖的消息条数（摘要落库时按覆盖点在链上的序号写入）；冗余计数供状态展示直接读取，会话接口不必回溯消息骨架';
