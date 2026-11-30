-- 000065_providers_speech_voice 的回滚：删除渠道级默认音色列。
-- CHECK 约束随列删除，但显式 DROP 一遍让幂等重跑更稳。

ALTER TABLE providers DROP CONSTRAINT IF EXISTS ck_providers_speech_voice;
ALTER TABLE providers DROP COLUMN IF EXISTS speech_voice;
