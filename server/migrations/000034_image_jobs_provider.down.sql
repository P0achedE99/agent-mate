-- 000034 的回滚：删除渠道列，与 up 顺序相反。

ALTER TABLE image_jobs
    DROP COLUMN IF EXISTS provider_id;
