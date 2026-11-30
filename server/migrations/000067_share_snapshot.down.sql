-- 000067_share_snapshot 的回滚：删除快照列。已固化的分享内容随列消失，
-- 公开读取退回「现读会话与消息」的旧行为（消息里已脱敏的历史快照不可恢复）。

ALTER TABLE conversation_shares DROP COLUMN IF EXISTS snapshot_at;
ALTER TABLE conversation_shares DROP COLUMN IF EXISTS snapshot;
