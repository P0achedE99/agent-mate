-- 000031_attachment_texts 的回滚：整表删除（缓存表，可随时重建再提取）。
-- 先删约束再删表，与 up 顺序相反。

ALTER TABLE attachment_texts DROP CONSTRAINT IF EXISTS ck_attachment_texts_summary_status;

DROP TABLE IF EXISTS attachment_texts;
