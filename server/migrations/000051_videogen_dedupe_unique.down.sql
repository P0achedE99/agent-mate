-- 000051 回滚：按 up 的逆序拆除四处改动（生视频去重退回普通索引）。

DROP INDEX IF EXISTS idx_notifications_user_type_merge;
ALTER TABLE notifications DROP COLUMN merge_key;

ALTER TABLE usage_billing_entries
    DROP COLUMN completion_tokens,
    DROP COLUMN prompt_tokens,
    DROP COLUMN key_hash;

ALTER TABLE usage_billing_providers
    DROP COLUMN key_hash,
    DROP COLUMN last_probed_at;

DROP INDEX IF EXISTS uq_video_jobs_dedup_active;
CREATE INDEX idx_video_jobs_dedup ON video_jobs (user_id, prompt);
