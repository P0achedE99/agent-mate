-- 000025_usage_logs_model: usage_logs 增加模型维度（规划书 J1 按模型统计）。
-- 向量、重排序、生图、生视频等用量的模型在调用时已知，记进 model 后
-- 用量汇总才能按模型聚合；语音识别、搜索、抓取、OCR 这类调用没有
-- 「模型」概念，统一记空串（与 NOT NULL DEFAULT '' 兜底一致，旧记录
-- 与旧调用方不传 model 时自然落空串，行为不变）。

ALTER TABLE usage_logs
    ADD COLUMN model VARCHAR(128) NOT NULL DEFAULT '';

COMMENT ON COLUMN usage_logs.model IS
    '产生这次用量的模型 ID；语音识别、搜索这类没有模型的调用记为空串';
